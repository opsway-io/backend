package push

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func sub(endpoint string) Subscription {
	var s Subscription
	s.Endpoint = endpoint
	s.Keys.P256dh = "p256dh"
	s.Keys.Auth = "auth"
	return s
}

func TestServiceIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	pg, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("opsway"),
		postgres.WithUsername("user"),
		postgres.WithPassword("password"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second)),
	)
	require.NoError(t, err)
	defer func() { _ = pg.Terminate(ctx) }()
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := gorm.Open(gormpostgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&entities.PushSubscription{}))

	priv, pub, err := GenerateVAPIDKeys()
	require.NoError(t, err)
	svc := NewService(db, Config{VAPIDPublicKey: pub, VAPIDPrivateKey: priv, Subject: "mailto:t@example.com"}, logrus.NewEntry(logrus.New())).(*ServiceImpl)

	// Validation: only https endpoints with keys.
	assert.ErrorIs(t, svc.Subscribe(ctx, 1, sub("http://push.example.com/a"), ""), ErrInvalidSubscription)
	bad := sub("https://push.example.com/a")
	bad.Keys.Auth = ""
	assert.ErrorIs(t, svc.Subscribe(ctx, 1, bad, ""), ErrInvalidSubscription)

	require.NoError(t, svc.Subscribe(ctx, 1, sub("https://push.example.com/alive"), "Firefox"))
	require.NoError(t, svc.Subscribe(ctx, 1, sub("https://push.example.com/gone"), "Chrome"))
	require.NoError(t, svc.Subscribe(ctx, 2, sub("https://push.example.com/other"), ""))
	// Re-subscribing an endpoint moves it to the latest user instead of duplicating.
	require.NoError(t, svc.Subscribe(ctx, 3, sub("https://push.example.com/other"), ""))
	var count int64
	db.Model(&entities.PushSubscription{}).Where("endpoint = ?", "https://push.example.com/other").Count(&count)
	assert.EqualValues(t, 1, count)

	var sentTo []string
	svc.send = func(payload []byte, s *webpush.Subscription, opts *webpush.Options) (*http.Response, error) {
		assert.Contains(t, string(payload), `"title":"DB down"`)
		assert.Equal(t, pub, opts.VAPIDPublicKey)
		sentTo = append(sentTo, s.Endpoint)
		status := http.StatusCreated
		if strings.HasSuffix(s.Endpoint, "/gone") {
			status = http.StatusGone
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
	}

	n := svc.SendToUsers(ctx, []uint{1}, Message{Title: "DB down", URL: "https://monitoring.opsway.eu/incidents/1"})
	assert.Equal(t, 1, n)
	assert.ElementsMatch(t, []string{"https://push.example.com/alive", "https://push.example.com/gone"}, sentTo)

	// The 410 subscription was pruned; user 2 no longer owns "other".
	var remaining []entities.PushSubscription
	require.NoError(t, db.Order("endpoint").Find(&remaining).Error)
	require.Len(t, remaining, 2)
	assert.Equal(t, "https://push.example.com/alive", remaining[0].Endpoint)
	assert.Equal(t, uint(3), remaining[1].UserID)

	require.NoError(t, svc.Unsubscribe(ctx, 1, "https://push.example.com/alive"))
	sentTo = nil
	assert.Equal(t, 0, svc.SendToUsers(ctx, []uint{1, 2}, Message{Title: "DB down"}))
	assert.Empty(t, sentTo)

	// Without VAPID keys nothing is sent.
	off := NewService(db, Config{}, logrus.NewEntry(logrus.New())).(*ServiceImpl)
	off.send = svc.send
	assert.Equal(t, 0, off.SendToUsers(ctx, []uint{3}, Message{Title: "DB down"}))
}
