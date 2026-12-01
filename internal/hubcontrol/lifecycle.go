package hubcontrol

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
)

const (
	LifecycleStreamName = "hub.lifecycle"

	EventTeamDeleted        = "hub.team.deleted"
	EventUserDeleted        = "hub.user.deleted"
	EventEntitlementChanged = "hub.entitlement.changed"
	EventAPIKeyRevoked      = "hub.apikey.revoked"
)

type LifecycleEvent struct {
	Type      string                 `json:"type"`
	TeamID    uint                   `json:"teamId,omitempty"`
	Tenant    string                 `json:"tenant,omitempty"`
	UserID    uint                   `json:"userId,omitempty"`
	Product   string                 `json:"product,omitempty"`
	KeyPrefix string                 `json:"keyPrefix,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	Timestamp time.Time              `json:"timestamp"`
}

type LifecyclePublisher interface {
	Publish(ctx context.Context, evt LifecycleEvent) error
	PublishTeamDeleted(ctx context.Context, teamID uint) error
	PublishUserDeleted(ctx context.Context, userID uint) error
	PublishEntitlementChanged(ctx context.Context, teamID uint, product string, tier string, enabled bool) error
	PublishAPIKeyRevoked(ctx context.Context, teamID uint, keyPrefix string) error
}

type redisLifecyclePublisher struct {
	redis  *redis.Client
	logger *logrus.Entry
}

func NewLifecyclePublisher(redisClient *redis.Client, logger *logrus.Entry) LifecyclePublisher {
	return &redisLifecyclePublisher{
		redis:  redisClient,
		logger: logger,
	}
}

func (p *redisLifecyclePublisher) Publish(ctx context.Context, evt LifecycleEvent) error {
	if p == nil || p.redis == nil {
		return nil
	}
	if evt.Timestamp.IsZero() {
		evt.Timestamp = time.Now().UTC()
	}
	if evt.TeamID > 0 && evt.Tenant == "" {
		evt.Tenant = fmt.Sprintf("team_%d", evt.TeamID)
	}
	payload, err := json.Marshal(evt)
	if err != nil {
		return err
	}
	err = p.redis.XAdd(ctx, &redis.XAddArgs{
		Stream: LifecycleStreamName,
		MaxLen: 10000,
		Approx: true,
		Values: map[string]interface{}{
			"type":    evt.Type,
			"payload": string(payload),
		},
	}).Err()
	if err != nil && p.logger != nil {
		p.logger.WithError(err).WithField("event_type", evt.Type).Warn("failed to publish hub lifecycle event")
	}
	return err
}

func (p *redisLifecyclePublisher) PublishTeamDeleted(ctx context.Context, teamID uint) error {
	return p.Publish(ctx, LifecycleEvent{
		Type:   EventTeamDeleted,
		TeamID: teamID,
	})
}

func (p *redisLifecyclePublisher) PublishUserDeleted(ctx context.Context, userID uint) error {
	return p.Publish(ctx, LifecycleEvent{
		Type:   EventUserDeleted,
		UserID: userID,
	})
}

func (p *redisLifecyclePublisher) PublishEntitlementChanged(ctx context.Context, teamID uint, product string, tier string, enabled bool) error {
	return p.Publish(ctx, LifecycleEvent{
		Type:    EventEntitlementChanged,
		TeamID:  teamID,
		Product: product,
		Metadata: map[string]interface{}{
			"tier":    tier,
			"enabled": enabled,
		},
	})
}

func (p *redisLifecyclePublisher) PublishAPIKeyRevoked(ctx context.Context, teamID uint, keyPrefix string) error {
	return p.Publish(ctx, LifecycleEvent{
		Type:      EventAPIKeyRevoked,
		TeamID:    teamID,
		KeyPrefix: keyPrefix,
	})
}
