package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/entities"
)

var (
	ErrKeyExpired   = errors.New("api key has expired")
	ErrInvalidScope = errors.New("invalid api key scope")
)

type Service interface {
	Create(ctx context.Context, teamID uint, name string) (plaintextKey string, err error)
	CreateWithOptions(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time) (plaintextKey string, err error)
	GetByTeamID(ctx context.Context, teamID uint) (*[]entities.APIKey, error)
	GetByPlaintext(ctx context.Context, plaintextKey string) (*entities.APIKey, error)
	Delete(ctx context.Context, teamID, keyID uint) error
}

type ServiceImpl struct {
	repository Repository
}

func NewService(repository Repository) Service {
	return &ServiceImpl{
		repository: repository,
	}
}

func normalizeScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{"all"}, nil
	}
	allowed := map[string]bool{
		"all":    true,
		"ingest": true,
		"read":   true,
		"mcp":    true,
		"admin":  true,
	}
	out := make([]string, 0, len(scopes))
	seen := make(map[string]bool)
	for _, raw := range scopes {
		s := strings.ToLower(strings.TrimSpace(raw))
		if !allowed[s] {
			return nil, fmt.Errorf("%w: %q", ErrInvalidScope, raw)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

func (s *ServiceImpl) Create(ctx context.Context, teamID uint, name string) (string, error) {
	return s.CreateWithOptions(ctx, teamID, name, nil, nil)
}

func (s *ServiceImpl) CreateWithOptions(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time) (string, error) {
	normalizedScopes, err := normalizeScopes(scopes)
	if err != nil {
		return "", err
	}

	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	plaintextKey := "opsway_" + hex.EncodeToString(b)

	hash := sha256.Sum256([]byte(plaintextKey))
	keyHash := hex.EncodeToString(hash[:])

	prefix := plaintextKey
	if len(prefix) > 13 {
		prefix = prefix[:13] + "…"
	}

	apiKey := &entities.APIKey{
		TeamID:    teamID,
		Name:      name,
		Prefix:    prefix,
		KeyHash:   keyHash,
		Scopes:    normalizedScopes,
		ExpiresAt: expiresAt,
	}

	if err := s.repository.Create(ctx, apiKey); err != nil {
		return "", err
	}

	return plaintextKey, nil
}

func (s *ServiceImpl) GetByTeamID(ctx context.Context, teamID uint) (*[]entities.APIKey, error) {
	return s.repository.GetByTeamID(ctx, teamID)
}

func (s *ServiceImpl) GetByPlaintext(ctx context.Context, plaintextKey string) (*entities.APIKey, error) {
	hash := sha256.Sum256([]byte(plaintextKey))
	keyHash := hex.EncodeToString(hash[:])

	key, err := s.repository.GetByHash(ctx, keyHash)
	if err != nil {
		return nil, err
	}
	if key.ExpiresAt != nil && time.Now().UTC().After(*key.ExpiresAt) {
		return nil, ErrKeyExpired
	}
	now := time.Now().UTC()
	_ = s.repository.TouchLastUsed(ctx, key.ID, now)
	return key, nil
}

func (s *ServiceImpl) Delete(ctx context.Context, teamID, keyID uint) error {
	return s.repository.Delete(ctx, teamID, keyID)
}
