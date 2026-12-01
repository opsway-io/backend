package hubsdk

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const LifecycleStreamName = "hub.lifecycle"

type LifecycleHandlers struct {
	OnTeamDeleted        func(ctx context.Context, teamID uint, tenant string) error
	OnUserDeleted        func(ctx context.Context, userID uint) error
	OnEntitlementChanged func(ctx context.Context, evt LifecycleEvent) error
	OnAPIKeyRevoked      func(ctx context.Context, evt LifecycleEvent) error
}

// SubscribeLifecycle starts a background Redis Streams consumer group for a product service.
// It automatically invalidates Hub SDK quota & API key caches and invokes product cleanup hooks.
func (c *Client) SubscribeLifecycle(ctx context.Context, rdb *redis.Client, productGroup string, consumerName string, handlers LifecycleHandlers) {
	if rdb == nil || strings.TrimSpace(productGroup) == "" {
		return
	}
	if strings.TrimSpace(consumerName) == "" {
		consumerName = productGroup + "-1"
	}
	group := "product-" + strings.TrimSpace(productGroup)
	_ = rdb.XGroupCreateMkStream(ctx, LifecycleStreamName, group, "$").Err()

	go func() {
		for {
			if ctx.Err() != nil {
				return
			}
			streams, err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
				Group:    group,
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
					rawPayload, _ := msg.Values["payload"].(string)
					var evt LifecycleEvent
					if jsonErr := json.Unmarshal([]byte(rawPayload), &evt); jsonErr == nil {
						c.handleLifecycleEvent(ctx, evt, handlers)
					}
					_ = rdb.XAck(ctx, LifecycleStreamName, group, msg.ID).Err()
				}
			}
		}
	}()
}

func (c *Client) handleLifecycleEvent(ctx context.Context, evt LifecycleEvent, handlers LifecycleHandlers) {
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
		if handlers.OnAPIKeyRevoked != nil {
			_ = handlers.OnAPIKeyRevoked(ctx, evt)
		}
	case "hub.team.deleted":
		if tenant != "" {
			c.InvalidateTenant(tenant)
		}
		if handlers.OnTeamDeleted != nil && evt.TeamID > 0 {
			_ = handlers.OnTeamDeleted(ctx, evt.TeamID, tenant)
		}
	case "hub.user.deleted":
		if handlers.OnUserDeleted != nil && evt.UserID > 0 {
			_ = handlers.OnUserDeleted(ctx, evt.UserID)
		}
	}
}
