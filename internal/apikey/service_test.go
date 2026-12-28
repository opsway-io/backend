package apikey

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
)

type memRepo struct {
	byHash map[string]*entities.APIKey
	nextID uint
}

func newMemRepo() *memRepo {
	return &memRepo{byHash: make(map[string]*entities.APIKey), nextID: 1}
}

func (m *memRepo) Create(_ context.Context, k *entities.APIKey) error {
	k.ID = m.nextID
	m.nextID++
	k.CreatedAt = time.Now().UTC()
	cp := *k
	m.byHash[k.KeyHash] = &cp
	return nil
}

func (m *memRepo) GetByTeamID(_ context.Context, teamID uint) (*[]entities.APIKey, error) {
	var out []entities.APIKey
	for _, v := range m.byHash {
		if v.TeamID == teamID {
			out = append(out, *v)
		}
	}
	return &out, nil
}

func (m *memRepo) GetByHash(_ context.Context, hash string) (*entities.APIKey, error) {
	v, ok := m.byHash[hash]
	if !ok {
		return nil, errors.New("not found")
	}
	cp := *v
	return &cp, nil
}

func (m *memRepo) TouchLastUsed(_ context.Context, keyID uint, at time.Time) error {
	for _, v := range m.byHash {
		if v.ID == keyID {
			v.LastUsedAt = &at
		}
	}
	return nil
}

func (m *memRepo) Delete(_ context.Context, teamID, keyID uint) error {
	for h, v := range m.byHash {
		if v.TeamID == teamID && v.ID == keyID {
			delete(m.byHash, h)
		}
	}
	return nil
}

func TestAPIKeyCreateScopesExpiryAndTouch(t *testing.T) {
	repo := newMemRepo()
	svc := NewService(repo)
	ctx := context.Background()

	plain, err := svc.CreateWithOptions(ctx, 7, "Log Shipper", []string{"INGEST", "mcp"}, nil)
	if err != nil {
		t.Fatalf("CreateWithOptions failed: %v", err)
	}
	if !strings.HasPrefix(plain, "opsway_") {
		t.Fatalf("expected opsway_ prefix, got %s", plain)
	}

	resolved, err := svc.GetByPlaintext(ctx, plain)
	if err != nil || resolved == nil {
		t.Fatalf("GetByPlaintext failed: %v", err)
	}
	if resolved.TeamID != 7 || len(resolved.Scopes) != 2 || resolved.Scopes[0] != "ingest" || resolved.Scopes[1] != "mcp" {
		t.Fatalf("unexpected resolved key: %+v", resolved)
	}

	// Verify LastUsedAt was touched
	keys, _ := svc.GetByTeamID(ctx, 7)
	if len(*keys) != 1 || (*keys)[0].LastUsedAt == nil || !strings.HasPrefix((*keys)[0].Prefix, "opsway_") {
		t.Fatalf("expected LastUsedAt and Prefix to be populated, got %+v", *keys)
	}

	// Expired key must be rejected
	past := time.Now().UTC().Add(-1 * time.Hour)
	expiredPlain, err := svc.CreateWithOptions(ctx, 7, "Expired Key", nil, &past)
	if err != nil {
		t.Fatalf("CreateWithOptions expired failed: %v", err)
	}
	if _, err := svc.GetByPlaintext(ctx, expiredPlain); !errors.Is(err, ErrKeyExpired) {
		t.Fatalf("expected ErrKeyExpired, got %v", err)
	}

	// Unrecognized scopes must return ErrInvalidScope rather than silently falling back to ["all"]
	if _, err := svc.CreateWithOptions(ctx, 7, "Bad Scope", []string{"unknown_scope"}, nil); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("expected ErrInvalidScope for unknown_scope, got %v", err)
	}
	if _, err := svc.CreateWithOptions(ctx, 7, "Mixed Bad Scope", []string{"ingest", "root"}, nil); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("expected ErrInvalidScope for mixed unknown scope, got %v", err)
	}

	// Publishable client_ingest key: gets opsway_pub_ prefix, metadata, and cannot mix privileged scopes
	pubPlain, err := svc.CreateWithMetadata(ctx, 7, "Calibrate Android", []string{"client_ingest"}, nil, "app.calibrate", []string{"https://calibrate.app/"})
	if err != nil {
		t.Fatalf("CreateWithMetadata failed: %v", err)
	}
	if !strings.HasPrefix(pubPlain, "opsway_pub_") {
		t.Fatalf("expected opsway_pub_ prefix, got %s", pubPlain)
	}
	pubKey, err := svc.GetByPlaintext(ctx, pubPlain)
	if err != nil || pubKey == nil || !pubKey.IsClientIngestOnly() {
		t.Fatalf("expected publishable client_ingest key, got %+v err=%v", pubKey, err)
	}
	if pubKey.AppID != "app.calibrate" || len(pubKey.AllowedOrigins) != 1 || pubKey.AllowedOrigins[0] != "https://calibrate.app" {
		t.Fatalf("unexpected metadata: %+v", pubKey)
	}
	if _, err := svc.CreateWithMetadata(ctx, 7, "Mixed Client", []string{"client_ingest", "read"}, nil, "", nil); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("expected ErrInvalidScope when mixing client_ingest with read, got %v", err)
	}
	if _, err := svc.CreateWithMetadata(ctx, 7, "Bad Origin", []string{"client_ingest"}, nil, "", []string{"javascript:alert(1)"}); !errors.Is(err, ErrInvalidOrigin) {
		t.Fatalf("expected ErrInvalidOrigin for invalid origin, got %v", err)
	}
}
