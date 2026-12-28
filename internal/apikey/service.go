package apikey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/entities"
)

var (
	ErrKeyExpired    = errors.New("api key has expired")
	ErrInvalidScope  = errors.New("invalid api key scope")
	ErrInvalidOrigin = errors.New("invalid allowed origin")
)

type Service interface {
	Create(ctx context.Context, teamID uint, name string) (plaintextKey string, err error)
	CreateWithOptions(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time) (plaintextKey string, err error)
	CreateWithMetadata(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time, appID string, allowedOrigins []string) (plaintextKey string, err error)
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
		"all":           true,
		"ingest":        true,
		"client_ingest": true,
		"read":          true,
		"mcp":           true,
		"admin":         true,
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
	// Publishable client keys must never carry server/read/admin scopes.
	if seen["client_ingest"] && len(out) > 1 {
		return nil, fmt.Errorf("%w: client_ingest cannot be combined with other scopes", ErrInvalidScope)
	}
	return out, nil
}

func normalizeOrigins(origins []string) ([]string, error) {
	if len(origins) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(origins))
	seen := make(map[string]bool, len(origins))
	for _, raw := range origins {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if trimmed == "" {
			continue
		}
		if trimmed != "*" {
			u, err := url.Parse(trimmed)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" {
				return nil, fmt.Errorf("%w: %q", ErrInvalidOrigin, raw)
			}
			trimmed = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func (s *ServiceImpl) Create(ctx context.Context, teamID uint, name string) (string, error) {
	return s.CreateWithOptions(ctx, teamID, name, nil, nil)
}

func (s *ServiceImpl) CreateWithOptions(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time) (string, error) {
	return s.CreateWithMetadata(ctx, teamID, name, scopes, expiresAt, "", nil)
}

func (s *ServiceImpl) CreateWithMetadata(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time, appID string, allowedOrigins []string) (string, error) {
	normalizedScopes, err := normalizeScopes(scopes)
	if err != nil {
		return "", err
	}
	normalizedOrigins, err := normalizeOrigins(allowedOrigins)
	if err != nil {
		return "", err
	}
	cleanAppID := strings.TrimSpace(appID)
	if len(cleanAppID) > 128 {
		cleanAppID = cleanAppID[:128]
	}

	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	keyPrefix := "opsway_"
	prefixLen := 13
	if len(normalizedScopes) == 1 && normalizedScopes[0] == "client_ingest" {
		keyPrefix = "opsway_pub_"
		prefixLen = 17
	}
	plaintextKey := keyPrefix + hex.EncodeToString(b)

	hash := sha256.Sum256([]byte(plaintextKey))
	keyHash := hex.EncodeToString(hash[:])

	prefix := plaintextKey
	if len(prefix) > prefixLen {
		prefix = prefix[:prefixLen] + "…"
	}

	apiKey := &entities.APIKey{
		TeamID:         teamID,
		Name:           name,
		Prefix:         prefix,
		KeyHash:        keyHash,
		Scopes:         normalizedScopes,
		AppID:          cleanAppID,
		AllowedOrigins: normalizedOrigins,
		ExpiresAt:      expiresAt,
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
