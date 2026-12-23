package mfa

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var (
	ErrNotEnrolled    = errors.New("mfa: not enrolled")
	ErrAlreadyEnabled = errors.New("mfa: already enabled")
	ErrInvalidCode    = errors.New("mfa: invalid code")
	ErrChallenge      = errors.New("mfa: challenge expired or invalid")
)

const (
	issuer             = "Opsway"
	recoveryCodeCount  = 10
	challengeTTL       = 5 * time.Minute
	challengeMaxTries  = 5
	challengeKeyPrefix = "mfa:challenge:"
)

type Setup struct {
	Secret     string `json:"secret"`
	OTPAuthURL string `json:"otpauthUrl"`
}

type Service interface {
	IsEnabled(ctx context.Context, userID uint) (bool, error)
	// BeginSetup creates (or replaces) a pending enrolment and returns the
	// secret to show the user. 2FA stays off until Enable succeeds.
	BeginSetup(ctx context.Context, user *entities.User) (*Setup, error)
	// Enable turns 2FA on after the user proves the authenticator works, and
	// returns one-time recovery codes that are never shown again.
	Enable(ctx context.Context, userID uint, code string) ([]string, error)
	Disable(ctx context.Context, userID uint, code string) error
	// Verify accepts a current TOTP code (each time step once) or an unused
	// recovery code, which is consumed.
	Verify(ctx context.Context, userID uint, code string) error

	// NewChallenge stores a short-lived login challenge for userID.
	NewChallenge(ctx context.Context, userID uint) (string, error)
	// CompleteChallenge verifies code for the challenge's user and deletes the
	// challenge on success or after too many attempts.
	CompleteChallenge(ctx context.Context, token, code string) (uint, error)
}

type ServiceImpl struct {
	db     *gorm.DB
	redis  *redis.Client
	sealer *sealer
	now    func() time.Time
}

func NewService(db *gorm.DB, rdb *redis.Client, serverSecret string) (Service, error) {
	s, err := newSealer(serverSecret)
	if err != nil {
		return nil, err
	}
	return &ServiceImpl{db: db, redis: rdb, sealer: s, now: time.Now}, nil
}

func (s *ServiceImpl) load(ctx context.Context, userID uint) (*entities.UserMFA, error) {
	var m entities.UserMFA
	err := s.db.WithContext(ctx).Where("user_id = ?", userID).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotEnrolled
	}
	return &m, err
}

func (s *ServiceImpl) IsEnabled(ctx context.Context, userID uint) (bool, error) {
	m, err := s.load(ctx, userID)
	if errors.Is(err, ErrNotEnrolled) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return m.Enabled, nil
}

func (s *ServiceImpl) BeginSetup(ctx context.Context, user *entities.User) (*Setup, error) {
	existing, err := s.load(ctx, user.ID)
	if err != nil && !errors.Is(err, ErrNotEnrolled) {
		return nil, err
	}
	if existing != nil && existing.Enabled {
		return nil, ErrAlreadyEnabled
	}
	secret, err := NewSecret()
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealer.seal(secret)
	if err != nil {
		return nil, err
	}
	m := entities.UserMFA{UserID: user.ID, SecretEncrypted: sealed}
	if existing != nil {
		m.ID = existing.ID
		m.CreatedAt = existing.CreatedAt
	}
	if err := s.db.WithContext(ctx).Save(&m).Error; err != nil {
		return nil, err
	}
	return &Setup{Secret: secret, OTPAuthURL: OTPAuthURL(issuer, user.Email, secret)}, nil
}

func (s *ServiceImpl) checkTOTP(m *entities.UserMFA, code string) (int64, bool, error) {
	secret, err := s.sealer.open(m.SecretEncrypted)
	if err != nil {
		return 0, false, fmt.Errorf("mfa: decrypt secret: %w", err)
	}
	step, ok := Validate(secret, code, s.now())
	if !ok || step <= m.LastUsedStep {
		return 0, false, nil
	}
	return step, true, nil
}

func (s *ServiceImpl) Enable(ctx context.Context, userID uint, code string) ([]string, error) {
	m, err := s.load(ctx, userID)
	if err != nil {
		return nil, err
	}
	if m.Enabled {
		return nil, ErrAlreadyEnabled
	}
	step, ok, err := s.checkTOTP(m, code)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidCode
	}
	codes, hashes, err := newRecoveryCodes(recoveryCodeCount)
	if err != nil {
		return nil, err
	}
	now := s.now()
	m.Enabled = true
	m.EnabledAt = &now
	m.RecoveryHashes = hashes
	m.LastUsedStep = step
	if err := s.db.WithContext(ctx).Save(m).Error; err != nil {
		return nil, err
	}
	return codes, nil
}

func (s *ServiceImpl) Disable(ctx context.Context, userID uint, code string) error {
	if err := s.Verify(ctx, userID, code); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&entities.UserMFA{}).Error
}

func (s *ServiceImpl) Verify(ctx context.Context, userID uint, code string) error {
	m, err := s.load(ctx, userID)
	if err != nil {
		return err
	}
	if !m.Enabled {
		return ErrNotEnrolled
	}
	step, ok, err := s.checkTOTP(m, code)
	if err != nil {
		return err
	}
	if ok {
		res := s.db.WithContext(ctx).Model(&entities.UserMFA{}).
			Where("id = ? AND last_used_step < ?", m.ID, step).
			Update("last_used_step", step)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrInvalidCode // the same step was used concurrently
		}
		return nil
	}
	rc := normalizeRecoveryCode(code)
	for i, h := range m.RecoveryHashes {
		if bcrypt.CompareHashAndPassword([]byte(h), []byte(rc)) == nil {
			m.RecoveryHashes = append(m.RecoveryHashes[:i:i], m.RecoveryHashes[i+1:]...)
			return s.db.WithContext(ctx).Model(m).Select("RecoveryHashes").Updates(m).Error
		}
	}
	return ErrInvalidCode
}

func (s *ServiceImpl) NewChallenge(ctx context.Context, userID uint) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	key := challengeKeyPrefix + token
	if err := s.redis.HSet(ctx, key, "user", userID, "tries", 0).Err(); err != nil {
		return "", err
	}
	if err := s.redis.Expire(ctx, key, challengeTTL).Err(); err != nil {
		return "", err
	}
	return token, nil
}

func (s *ServiceImpl) CompleteChallenge(ctx context.Context, token, code string) (uint, error) {
	key := challengeKeyPrefix + token
	raw, err := s.redis.HGet(ctx, key, "user").Result()
	if err != nil {
		return 0, ErrChallenge
	}
	userID64, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, ErrChallenge
	}
	tries, err := s.redis.HIncrBy(ctx, key, "tries", 1).Result()
	if err != nil {
		return 0, err
	}
	if tries > challengeMaxTries {
		s.redis.Del(ctx, key)
		return 0, ErrChallenge
	}
	if err := s.Verify(ctx, uint(userID64), code); err != nil {
		return 0, err
	}
	s.redis.Del(ctx, key)
	return uint(userID64), nil
}
