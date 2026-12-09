package dataplane

import (
	"context"
	"strings"
	"testing"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupDataPlaneTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&entities.TeamDataPlane{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestConfigure_ManagedSaaSToBYOCGeneratesFreshToken(t *testing.T) {
	db := setupDataPlaneTestDB(t)
	svc := NewService(db, nil)
	ctx := context.Background()

	// 1. Multiple teams creating managed_saas records must not collide on unique token_hash index
	res1, err := svc.Configure(ctx, 10, entities.ProductLogSearch, ConfigureInput{
		Mode:        entities.DataPlaneModeManagedSaaS,
		DisplayName: "Team 10 SaaS",
	})
	if err != nil {
		t.Fatalf("team 10 managed_saas configure failed: %v", err)
	}
	if res1.RelayToken != "" || res1.DataPlane.TokenPrefix != "" {
		t.Fatalf("expected no relay token in managed_saas mode, got token=%q prefix=%q", res1.RelayToken, res1.DataPlane.TokenPrefix)
	}

	res2, err := svc.Configure(ctx, 11, entities.ProductLogSearch, ConfigureInput{
		Mode:        entities.DataPlaneModeManagedSaaS,
		DisplayName: "Team 11 SaaS",
	})
	if err != nil {
		t.Fatalf("team 11 managed_saas configure failed: %v", err)
	}
	if res2.RelayToken != "" {
		t.Fatalf("expected empty relay token for team 11 managed_saas, got %q", res2.RelayToken)
	}

	// 2. Switching team 10 from managed_saas -> byoc_tunnel MUST generate & return a relay token
	byocRes, err := svc.Configure(ctx, 10, entities.ProductLogSearch, ConfigureInput{
		Mode:        entities.DataPlaneModeBYOCTunnel,
		DisplayName: "Prod EU Cluster",
		Region:      "eu-central-1",
	})
	if err != nil {
		t.Fatalf("switch to byoc_tunnel failed: %v", err)
	}
	if !strings.HasPrefix(byocRes.RelayToken, RelayTokenPrefix) {
		t.Fatalf("expected fresh opsway_dp_ relay token on switch to BYOC, got %q", byocRes.RelayToken)
	}
	if byocRes.DataPlane.Mode != entities.DataPlaneModeBYOCTunnel {
		t.Fatalf("expected byoc_tunnel mode, got %s", byocRes.DataPlane.Mode)
	}

	// Newly minted token must authenticate
	rec, err := svc.AuthenticateRelayToken(ctx, byocRes.RelayToken)
	if err != nil || rec.TeamID != 10 {
		t.Fatalf("expected relay token to authenticate for team 10, got rec=%+v err=%v", rec, err)
	}

	// 3. Updating metadata while staying in byoc_tunnel preserves the existing working token
	metaRes, err := svc.Configure(ctx, 10, entities.ProductLogSearch, ConfigureInput{
		Mode:        entities.DataPlaneModeBYOCTunnel,
		DisplayName: "Prod EU Cluster Renamed",
		Region:      "eu-west-1",
	})
	if err != nil {
		t.Fatalf("metadata update in byoc_tunnel failed: %v", err)
	}
	if metaRes.RelayToken != "" {
		t.Fatalf("expected metadata-only update not to rotate token, got %q", metaRes.RelayToken)
	}
	if _, err := svc.AuthenticateRelayToken(ctx, byocRes.RelayToken); err != nil {
		t.Fatalf("expected existing token to remain valid after metadata update: %v", err)
	}

	// 4. Switching back to managed_saas invalidates the old token, and re-enabling BYOC mints a fresh one
	if _, err := svc.Configure(ctx, 10, entities.ProductLogSearch, ConfigureInput{
		Mode: entities.DataPlaneModeManagedSaaS,
	}); err != nil {
		t.Fatalf("switch back to managed_saas failed: %v", err)
	}
	if _, err := svc.AuthenticateRelayToken(ctx, byocRes.RelayToken); err == nil {
		t.Fatalf("expected old relay token to be rejected after switching to managed_saas")
	}

	reEnabled, err := svc.Configure(ctx, 10, entities.ProductLogSearch, ConfigureInput{
		Mode: entities.DataPlaneModeBYOCTunnel,
	})
	if err != nil {
		t.Fatalf("re-enable byoc_tunnel failed: %v", err)
	}
	if !strings.HasPrefix(reEnabled.RelayToken, RelayTokenPrefix) || reEnabled.RelayToken == byocRes.RelayToken {
		t.Fatalf("expected a new relay token on re-enable, got %q", reEnabled.RelayToken)
	}
}
