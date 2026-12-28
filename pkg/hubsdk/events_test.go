package hubsdk

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newRedis(t *testing.T) *redis.Client {
	t.Helper()
	mr := miniredis.RunT(t)
	return redis.NewClient(&redis.Options{Addr: mr.Addr()})
}

func TestPublishEventValidatesAndFillsDefaults(t *testing.T) {
	rdb := newRedis(t)
	ctx := context.Background()
	assert.Error(t, PublishEvent(ctx, rdb, Event{Type: EventChangeDeployed}), "teamId required")
	assert.Error(t, PublishEvent(ctx, nil, Event{Type: EventChangeDeployed, TeamID: 1}))

	require.NoError(t, PublishEvent(ctx, rdb, Event{Type: EventChangeDeployed, TeamID: 1, Subject: "deploy:9"}))
	msgs, err := rdb.XRange(ctx, EventStreamName, "-", "+").Result()
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Contains(t, msgs[0].Values[eventPayloadFieldID], `"version":1`)
	assert.Equal(t, EventChangeDeployed, msgs[0].Values["type"])
}

func TestSubscribeEventsFiltersAndAcks(t *testing.T) {
	rdb := newRedis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var got []Event
	SubscribeEvents(ctx, rdb, "product-incidents", "c1", func(_ context.Context, ev Event) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, ev)
		return nil
	}, "monitoring.incident.")

	require.NoError(t, PublishEvent(ctx, rdb, Event{Type: EventMonitoringIncidentOpened, TeamID: 4, Subject: "monitor:1"}))
	require.NoError(t, PublishEvent(ctx, rdb, Event{Type: EventChangeDeployed, TeamID: 4}))
	require.NoError(t, PublishEvent(ctx, rdb, Event{Type: EventMonitoringIncidentResolved, TeamID: 4, Subject: "monitor:1"}))

	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == 2
	}, 5*time.Second, 20*time.Millisecond)
	assert.Equal(t, EventMonitoringIncidentOpened, got[0].Type)
	assert.Equal(t, EventMonitoringIncidentResolved, got[1].Type)

	require.Eventually(t, func() bool {
		p, err := rdb.XPending(ctx, EventStreamName, "product-incidents").Result()
		return err == nil && p.Count == 0
	}, 5*time.Second, 20*time.Millisecond, "handled and filtered events are acked")
}

func TestFailedEventsStayPending(t *testing.T) {
	rdb := newRedis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := make(chan struct{}, 10)
	SubscribeEvents(ctx, rdb, "product-agents", "c1", func(context.Context, Event) error {
		calls <- struct{}{}
		return errors.New("downstream unavailable")
	})
	require.NoError(t, PublishEvent(ctx, rdb, Event{Type: EventIncidentDeclared, TeamID: 2}))
	select {
	case <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("handler not called")
	}
	p, err := rdb.XPending(ctx, EventStreamName, "product-agents").Result()
	require.NoError(t, err)
	assert.EqualValues(t, 1, p.Count)
}
