// Package push sends Web Push notifications (VAPID) to users' browsers.
package push

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Config struct {
	VAPIDPublicKey  string `mapstructure:"vapid_public_key"`
	VAPIDPrivateKey string `mapstructure:"vapid_private_key"`
	// Subject is a mailto: or https: contact for push services.
	Subject string `mapstructure:"subject" default:"mailto:support@opsway.eu"`
}

func (c Config) Enabled() bool {
	return strings.TrimSpace(c.VAPIDPublicKey) != "" && strings.TrimSpace(c.VAPIDPrivateKey) != ""
}

var ErrInvalidSubscription = errors.New("push: invalid subscription")

// Message is what the service worker shows.
type Message struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	URL   string `json:"url,omitempty"`
	Tag   string `json:"tag,omitempty"`
}

type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

type Service interface {
	PublicKey() string
	Subscribe(ctx context.Context, userID uint, sub Subscription, userAgent string) error
	Unsubscribe(ctx context.Context, userID uint, endpoint string) error
	// SendToUsers delivers msg to every subscription of userIDs and returns
	// how many deliveries succeeded. Subscriptions the push service reports
	// as gone are deleted.
	SendToUsers(ctx context.Context, userIDs []uint, msg Message) int
}

type ServiceImpl struct {
	db     *gorm.DB
	cfg    Config
	logger *logrus.Entry
	send   func(payload []byte, sub *webpush.Subscription, opts *webpush.Options) (*http.Response, error)
}

func NewService(db *gorm.DB, cfg Config, logger *logrus.Entry) Service {
	return &ServiceImpl{db: db, cfg: cfg, logger: logger, send: webpush.SendNotification}
}

func (s *ServiceImpl) PublicKey() string {
	return s.cfg.VAPIDPublicKey
}

func validEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && len(raw) <= 2048
}

func (s *ServiceImpl) Subscribe(ctx context.Context, userID uint, sub Subscription, userAgent string) error {
	if !validEndpoint(sub.Endpoint) || sub.Keys.P256dh == "" || sub.Keys.Auth == "" {
		return ErrInvalidSubscription
	}
	if len(userAgent) > 512 {
		userAgent = userAgent[:512]
	}
	row := entities.PushSubscription{
		UserID:    userID,
		Endpoint:  sub.Endpoint,
		P256dh:    sub.Keys.P256dh,
		Auth:      sub.Keys.Auth,
		UserAgent: userAgent,
	}
	// A browser endpoint belongs to whoever subscribed it last.
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "endpoint"}},
		DoUpdates: clause.AssignmentColumns([]string{"user_id", "p256dh", "auth", "user_agent", "updated_at"}),
	}).Create(&row).Error
}

func (s *ServiceImpl) Unsubscribe(ctx context.Context, userID uint, endpoint string) error {
	return s.db.WithContext(ctx).Where("user_id = ? AND endpoint = ?", userID, endpoint).Delete(&entities.PushSubscription{}).Error
}

func (s *ServiceImpl) SendToUsers(ctx context.Context, userIDs []uint, msg Message) int {
	if !s.cfg.Enabled() || len(userIDs) == 0 {
		return 0
	}
	var subs []entities.PushSubscription
	if err := s.db.WithContext(ctx).Where("user_id IN ?", userIDs).Find(&subs).Error; err != nil {
		s.logger.WithError(err).Warn("failed to load push subscriptions")
		return 0
	}
	payload, _ := json.Marshal(msg)
	sent := 0
	for _, sub := range subs {
		res, err := s.send(payload, &webpush.Subscription{
			Endpoint: sub.Endpoint,
			Keys:     webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth},
		}, &webpush.Options{
			Subscriber:      s.cfg.Subject,
			VAPIDPublicKey:  s.cfg.VAPIDPublicKey,
			VAPIDPrivateKey: s.cfg.VAPIDPrivateKey,
			TTL:             3600,
			Urgency:         webpush.UrgencyHigh,
		})
		if err != nil {
			s.logger.WithError(err).WithField("user_id", sub.UserID).Warn("web push failed")
			continue
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		switch {
		case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
			s.db.WithContext(ctx).Delete(&entities.PushSubscription{}, sub.ID)
		case res.StatusCode >= 200 && res.StatusCode < 300:
			sent++
		default:
			s.logger.WithField("status", res.StatusCode).WithField("user_id", sub.UserID).Warn("web push rejected")
		}
	}
	return sent
}

// GenerateVAPIDKeys returns a new (private, public) key pair.
func GenerateVAPIDKeys() (string, string, error) {
	return webpush.GenerateVAPIDKeys()
}
