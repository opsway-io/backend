package hubsdk

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	LifecycleStreamName    = "hub.lifecycle"
	lifecyclePELMinIdle    = 2 * time.Minute
	lifecyclePELInterval   = 1 * time.Minute
	lifecycleMaxDeliveries = int64(5)
)

type LifecycleHandlers struct {
	OnTeamDeleted        func(ctx context.Context, teamID uint, tenant string) error
	OnUserDeleted        func(ctx context.Context, userID uint) error
	OnEntitlementChanged func(ctx context.Context, evt LifecycleEvent) error
	OnAPIKeyRevoked      func(ctx context.Context, evt LifecycleEvent) error
}

// SubscribeLifecycle starts:
//  1. A durable shared Redis Streams consumer group ("product-<productGroup>") for destructive
//     once-per-product hooks (hub.team.deleted, hub.user.deleted), only ACKing on success,
//     plus a periodic XAUTOCLAIM PEL recovery loop so crashed handlers retry cleanly up to a max delivery cap.
//  2. A per-instance tailer (XREAD) for local in-memory cache invalidation
//     (hub.entitlement.changed, hub.apikey.revoked, hub.team.deleted) so EVERY replica
//     immediately evicts its cache on multi-replica deployments.
func (c *Client) SubscribeLifecycle(ctx context.Context, rdb *redis.Client, productGroup string, consumerName string, handlers LifecycleHandlers) {
	if rdb == nil || strings.TrimSpace(productGroup) == "" {
		return
	}
	if strings.TrimSpace(consumerName) == "" {
		consumerName = productGroup + "-1"
	}
	sharedGroup := "product-" + strings.TrimSpace(productGroup)
	_ = rdb.XGroupCreateMkStream(ctx, LifecycleStreamName, sharedGroup, "$").Err()

	// Durable shared consumer for destructive lifecycle actions (team/user deletion).
	go func() {
		// Reclaim any idle pending messages from crashed peers on startup.
		c.reclaimPendingLifecycle(ctx, rdb, sharedGroup, consumerName, lifecyclePELMinIdle, lifecycleMaxDeliveries, handlers)
		lastReclaim := time.Now()

		for {
			if ctx.Err() != nil {
				return
			}
			if time.Since(lastReclaim) >= lifecyclePELInterval {
				c.reclaimPendingLifecycle(ctx, rdb, sharedGroup, consumerName, lifecyclePELMinIdle, lifecycleMaxDeliveries, handlers)
				lastReclaim = time.Now()
			}

			streams, err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
				Group:    sharedGroup,
				Consumer: consumerName,
				Streams:  []string{LifecycleStreamName, ">"},
				Count:    20,
				Block:    5 * time.Second,
			}).Result()
			if err != nil {
				if err != redis.Nil && ctx.Err() == nil {
					time.Sleep(2 * time.Second)
				}
				continue
			}

			for _, st := range streams {
				for _, msg := range st.Messages {
					c.processDurableMessage(ctx, rdb, sharedGroup, msg, handlers)
				}
			}
		}
	}()

	// Per-replica tailer for in-memory cache invalidation so all replicas stay consistent.
	go func() {
		lastID := "$"
		for {
			if ctx.Err() != nil {
				return
			}
			streams, err := rdb.XRead(ctx, &redis.XReadArgs{
				Streams: []string{LifecycleStreamName, lastID},
				Count:   50,
				Block:   5 * time.Second,
			}).Result()
			if err != nil {
				if err != redis.Nil && ctx.Err() == nil {
					time.Sleep(2 * time.Second)
				}
				continue
			}
			for _, st := range streams {
				for _, msg := range st.Messages {
					lastID = msg.ID
					rawPayload, _ := msg.Values["payload"].(string)
					var evt LifecycleEvent
					if jsonErr := json.Unmarshal([]byte(rawPayload), &evt); jsonErr == nil {
						c.handleCacheInvalidation(ctx, evt, handlers)
					}
				}
			}
		}
	}()
}

func (c *Client) processDurableMessage(ctx context.Context, rdb *redis.Client, sharedGroup string, msg redis.XMessage, handlers LifecycleHandlers) {
	rawPayload, _ := msg.Values["payload"].(string)
	var evt LifecycleEvent
	if jsonErr := json.Unmarshal([]byte(rawPayload), &evt); jsonErr != nil {
		// Malformed payload cannot be retried meaningfully.
		_ = rdb.XAck(ctx, LifecycleStreamName, sharedGroup, msg.ID).Err()
		return
	}
	if err := c.handleDurableEvent(ctx, evt, handlers); err == nil {
		_ = rdb.XAck(ctx, LifecycleStreamName, sharedGroup, msg.ID).Err()
	}
}

// reclaimPendingLifecycle runs XAUTOCLAIM to recover messages idle in the PEL longer than minIdle,
// enforcing a maxDeliveries cap so poison messages do not loop indefinitely.
func (c *Client) reclaimPendingLifecycle(
	ctx context.Context,
	rdb *redis.Client,
	sharedGroup string,
	consumerName string,
	minIdle time.Duration,
	maxDeliveries int64,
	handlers LifecycleHandlers,
) {
	if rdb == nil || ctx.Err() != nil {
		return
	}
	start := "0-0"
	for iterations := 0; iterations < 20; iterations++ {
		if ctx.Err() != nil {
			return
		}
		msgs, nextStart, err := rdb.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream:   LifecycleStreamName,
			Group:    sharedGroup,
			Consumer: consumerName,
			MinIdle:  minIdle,
			Start:    start,
			Count:    20,
		}).Result()
		if err != nil {
			return
		}
		for _, msg := range msgs {
			if maxDeliveries > 0 {
				if pending, pErr := rdb.XPendingExt(ctx, &redis.XPendingExtArgs{
					Stream: LifecycleStreamName,
					Group:  sharedGroup,
					Start:  msg.ID,
					End:    msg.ID,
					Count:  1,
				}).Result(); pErr == nil && len(pending) > 0 && pending[0].RetryCount > maxDeliveries {
					// Exceeded max delivery cap — ACK poison entry so PEL does not stall.
					_ = rdb.XAck(ctx, LifecycleStreamName, sharedGroup, msg.ID).Err()
					continue
				}
			}
			c.processDurableMessage(ctx, rdb, sharedGroup, msg, handlers)
		}
		if nextStart == "0-0" || nextStart == "" || len(msgs) == 0 {
			return
		}
		start = nextStart
	}
}

func (c *Client) handleCacheInvalidation(ctx context.Context, evt LifecycleEvent, handlers LifecycleHandlers) {
	tenant := evt.Tenant
	if tenant == "" && evt.TeamID > 0 {
		tenant = fmt.Sprintf("team_%d", evt.TeamID)
	}
	switch evt.Type {
	case "hub.entitlement.changed":
		if tenant != "" {
			c.InvalidateTenant(tenant)
		}
		if handlers.OnEntitlementChanged != nil {
			_ = handlers.OnEntitlementChanged(ctx, evt)
		}
	case "hub.apikey.revoked":
		c.InvalidateAPIKeyPrefix(evt.KeyPrefix)
		if tenant != "" && evt.KeyPrefix == "" {
			c.InvalidateTenant(tenant)
		}
		if handlers.OnAPIKeyRevoked != nil {
			_ = handlers.OnAPIKeyRevoked(ctx, evt)
		}
	case "hub.team.deleted":
		if tenant != "" {
			c.InvalidateTenant(tenant)
		}
	}
}

func (c *Client) handleDurableEvent(ctx context.Context, evt LifecycleEvent, handlers LifecycleHandlers) error {
	tenant := evt.Tenant
	if tenant == "" && evt.TeamID > 0 {
		tenant = fmt.Sprintf("team_%d", evt.TeamID)
	}
	switch evt.Type {
	case "hub.team.deleted":
		if handlers.OnTeamDeleted != nil && evt.TeamID > 0 {
			return handlers.OnTeamDeleted(ctx, evt.TeamID, tenant)
		}
	case "hub.user.deleted":
		if handlers.OnUserDeleted != nil && evt.UserID > 0 {
			return handlers.OnUserDeleted(ctx, evt.UserID)
		}
	}
	return nil
}
