package hubsdk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// EventStreamName is the Redis stream products use to tell each other what
// happened. Hub's control-plane messages stay on hub.lifecycle.
const EventStreamName = "opsway.events"

// Event types are "<product>.<resource>.<verb>". Each is versioned through
// Event.Version; add a field rather than changing a meaning.
const (
	EventMonitoringIncidentOpened   = "monitoring.incident.opened"
	EventMonitoringIncidentResolved = "monitoring.incident.resolved"
	EventIncidentDeclared           = "incidents.incident.declared"
	EventIncidentResolved           = "incidents.incident.resolved"
	EventChangeDeployed             = "changes.change.deployed"
	EventInvestigationCompleted     = "agents.investigation.completed"
	EventAppCrashRegression         = "traces.app.crash_regression"
	EventAppCrashSpike              = "traces.app.crash_spike"
)

const (
	eventStreamMaxLen   = 100_000
	eventPELMinIdle     = 2 * time.Minute
	eventMaxDeliveries  = int64(5)
	eventReadBlock      = 5 * time.Second
	eventReclaimEvery   = time.Minute
	eventPayloadFieldID = "event"
)

// Event is the envelope every product publishes on opsway.events.
type Event struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Version int    `json:"version"`
	// Product is the canonical slug of the producer.
	Product string `json:"product"`
	TeamID  uint   `json:"teamId"`
	// Subject is a stable reference to the resource, e.g. "monitor:12",
	// so consumers can correlate open/resolve pairs.
	Subject     string         `json:"subject"`
	Title       string         `json:"title"`
	Summary     string         `json:"summary,omitempty"`
	Severity    string         `json:"severity,omitempty"`
	ServiceName string         `json:"serviceName,omitempty"`
	URL         string         `json:"url,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
	OccurredAt  time.Time      `json:"occurredAt"`
}

func newEventID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// PublishEvent appends ev to opsway.events. ID, Version and OccurredAt are
// filled in when empty.
func PublishEvent(ctx context.Context, rdb *redis.Client, ev Event) error {
	if rdb == nil {
		return errors.New("hubsdk: no redis client for events")
	}
	if ev.Type == "" || ev.TeamID == 0 {
		return errors.New("hubsdk: event type and teamId are required")
	}
	if ev.ID == "" {
		ev.ID = newEventID()
	}
	if ev.Version == 0 {
		ev.Version = 1
	}
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = time.Now().UTC()
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return rdb.XAdd(ctx, &redis.XAddArgs{
		Stream: EventStreamName,
		MaxLen: eventStreamMaxLen,
		Approx: true,
		Values: map[string]any{eventPayloadFieldID: string(raw), "type": ev.Type},
	}).Err()
}

// EventHandler handles one event. Returning an error leaves the message
// pending so it is retried (up to 5 deliveries).
type EventHandler func(ctx context.Context, ev Event) error

// SubscribeEvents consumes opsway.events with a durable consumer group
// (one per subscribing product) and calls handler for events whose type has
// one of the given prefixes (all events when none are given). It returns
// immediately; consumption stops when ctx is cancelled.
func SubscribeEvents(ctx context.Context, rdb *redis.Client, group, consumer string, handler EventHandler, typePrefixes ...string) {
	if rdb == nil || group == "" || handler == nil {
		return
	}
	if consumer == "" {
		consumer = group + "-1"
	}
	_ = rdb.XGroupCreateMkStream(ctx, EventStreamName, group, "$").Err()
	go func() {
		lastReclaim := time.Time{}
		for ctx.Err() == nil {
			if time.Since(lastReclaim) >= eventReclaimEvery {
				reclaimEvents(ctx, rdb, group, consumer, handler, typePrefixes)
				lastReclaim = time.Now()
			}
			streams, err := rdb.XReadGroup(ctx, &redis.XReadGroupArgs{
				Group:    group,
				Consumer: consumer,
				Streams:  []string{EventStreamName, ">"},
				Count:    50,
				Block:    eventReadBlock,
			}).Result()
			if err != nil {
				if errors.Is(err, redis.Nil) || ctx.Err() != nil {
					continue
				}
				if strings.Contains(err.Error(), "NOGROUP") {
					_ = rdb.XGroupCreateMkStream(ctx, EventStreamName, group, "$").Err()
				}
				time.Sleep(time.Second)
				continue
			}
			for _, s := range streams {
				for _, msg := range s.Messages {
					deliverEvent(ctx, rdb, group, msg, handler, typePrefixes)
				}
			}
		}
	}()
}

func wantsEvent(eventType string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	for _, p := range prefixes {
		if strings.HasPrefix(eventType, p) {
			return true
		}
	}
	return false
}

// deliverEvent acks malformed and filtered messages immediately and acks
// handled ones only on success.
func deliverEvent(ctx context.Context, rdb *redis.Client, group string, msg redis.XMessage, handler EventHandler, prefixes []string) {
	raw, _ := msg.Values[eventPayloadFieldID].(string)
	var ev Event
	if err := json.Unmarshal([]byte(raw), &ev); err != nil || !wantsEvent(ev.Type, prefixes) {
		_ = rdb.XAck(ctx, EventStreamName, group, msg.ID).Err()
		return
	}
	if err := handler(ctx, ev); err != nil {
		return
	}
	_ = rdb.XAck(ctx, EventStreamName, group, msg.ID).Err()
}

func reclaimEvents(ctx context.Context, rdb *redis.Client, group, consumer string, handler EventHandler, prefixes []string) {
	pending, err := rdb.XPendingExt(ctx, &redis.XPendingExtArgs{
		Stream: EventStreamName, Group: group, Start: "-", End: "+", Count: 100, Idle: eventPELMinIdle,
	}).Result()
	if err != nil {
		return
	}
	for _, p := range pending {
		if p.RetryCount >= eventMaxDeliveries {
			// Give up on poison messages so they do not block the group.
			_ = rdb.XAck(ctx, EventStreamName, group, p.ID).Err()
			continue
		}
		msgs, err := rdb.XClaim(ctx, &redis.XClaimArgs{
			Stream: EventStreamName, Group: group, Consumer: consumer, MinIdle: eventPELMinIdle, Messages: []string{p.ID},
		}).Result()
		if err != nil {
			continue
		}
		for _, msg := range msgs {
			deliverEvent(ctx, rdb, group, msg, handler, prefixes)
		}
	}
}
