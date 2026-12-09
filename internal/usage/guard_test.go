package usage

import (
	"context"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestComputeEnforcementTransition_FreeShorterGrace(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

	// 85% -> WARNING
	st, _, _, _ := ComputeEnforcementTransition(entities.PaymentPlanFree, false, nil, "ingestion_gb", 0.85, 1, nil, now)
	if st != entities.QuotaStateWarning {
		t.Fatalf("expected WARNING at 85%%, got %s", st)
	}

	// 105% -> GRACE with 24h expiry
	st, gStart, gEnd, _ := ComputeEnforcementTransition(entities.PaymentPlanFree, false, nil, "ingestion_gb", 1.05, 1, nil, now)
	if st != entities.QuotaStateGrace {
		t.Fatalf("expected GRACE at 105%%, got %s", st)
	}
	if gEnd == nil || gEnd.Sub(*gStart) != 24*time.Hour {
		t.Fatalf("expected 24h Free grace window, got %v", gEnd)
	}

	// 110% on Free -> THROTTLED (+10% cap)
	st, _, _, _ = ComputeEnforcementTransition(entities.PaymentPlanFree, false, nil, "ingestion_gb", 1.10, 1, gStart, now.Add(2*time.Hour))
	if st != entities.QuotaStateThrottled {
		t.Fatalf("expected THROTTLED at 110%% on Free, got %s", st)
	}

	// 105% after 25h on Free -> THROTTLED (24h expired)
	st, _, _, _ = ComputeEnforcementTransition(entities.PaymentPlanFree, false, nil, "ingestion_gb", 1.05, 1, gStart, now.Add(25*time.Hour))
	if st != entities.QuotaStateThrottled {
		t.Fatalf("expected THROTTLED after 24h on Free, got %s", st)
	}
}

func TestComputeEnforcementTransition_PaidGraceAndPayAsYouGo(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)

	// Paid without overage at 112% -> still GRACE (under 115% and 72h)
	st, gStart, gEnd, _ := ComputeEnforcementTransition(entities.PaymentPlanTeam, false, nil, "ingestion_gb", 56, 50, nil, now)
	if st != entities.QuotaStateGrace {
		t.Fatalf("expected GRACE at 112%% on Team, got %s", st)
	}
	if gEnd == nil || gEnd.Sub(*gStart) != 72*time.Hour {
		t.Fatalf("expected 72h Paid grace window, got %v", gEnd)
	}

	// Paid WITH pay-as-you-go overage at 160% -> OVERAGE_BILLING
	st, _, _, cents := ComputeEnforcementTransition(entities.PaymentPlanTeam, true, nil, "ingestion_gb", 80, 50, nil, now)
	if st != entities.QuotaStateOverageBilling {
		t.Fatalf("expected OVERAGE_BILLING when AllowOverage=true, got %s", st)
	}
	if cents != 1500 { // 30 GB * 50 cents
		t.Fatalf("expected 1500 cents overage, got %d", cents)
	}

	// Paid WITH pay-as-you-go overage AND spend cap of $10 (1000 cents) -> THROTTLED at $15
	capCents := 1000
	st, _, _, _ = ComputeEnforcementTransition(entities.PaymentPlanTeam, true, &capCents, "ingestion_gb", 80, 50, nil, now)
	if st != entities.QuotaStateThrottled {
		t.Fatalf("expected THROTTLED when spend cap exceeded, got %s", st)
	}
}

func TestGetTeamPlanLimits_IncludesMonitoringLimitsAndMaxRetentionAlias(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&entities.Team{}, &entities.TeamEntitlement{}, &entities.User{}, &entities.TeamUser{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	freeTeam := entities.Team{Name: "limits-free", PaymentPlan: entities.PaymentPlanFree}
	proTeam := entities.Team{Name: "limits-pro", PaymentPlan: entities.PaymentPlanPro}
	entTeam := entities.Team{Name: "limits-ent", PaymentPlan: entities.PaymentPlanEnterprise}
	custom180 := 180
	entTeam.MonitoringRetentionDays = &custom180

	if err := db.Create(&freeTeam).Error; err != nil {
		t.Fatalf("create free team: %v", err)
	}
	if err := db.Create(&proTeam).Error; err != nil {
		t.Fatalf("create pro team: %v", err)
	}
	if err := db.Create(&entTeam).Error; err != nil {
		t.Fatalf("create ent team: %v", err)
	}

	guard := NewGuard(db, nil, nil, nil, "https://my.opsway.eu", nil)

	freeLimits := guard.GetTeamPlanLimits(context.Background(), freeTeam.ID)
	if freeLimits["maxMonitors"] != 5 || freeLimits["maxStatusPages"] != 1 || freeLimits["maxHeartbeats"] != 5 {
		t.Fatalf("unexpected FREE monitoring limits: %+v", freeLimits)
	}
	if freeLimits["monitoringRetentionDays"] != 7 || freeLimits["maxRetentionDays"] != 7 {
		t.Fatalf("expected FREE retention=7 and maxRetentionDays=7, got %+v", freeLimits)
	}
	if freeLimits["minMonitorFreqSecs"] != uint64(60) || freeLimits["maxMonitorSteps"] != 3 {
		t.Fatalf("unexpected FREE freq/steps: %+v", freeLimits)
	}

	proLimits := guard.GetTeamPlanLimits(context.Background(), proTeam.ID)
	if proLimits["maxMonitors"] != 50 || proLimits["maxStatusPages"] != 5 || proLimits["maxHeartbeats"] != 50 {
		t.Fatalf("unexpected PRO monitoring limits: %+v", proLimits)
	}
	if proLimits["monitoringRetentionDays"] != 30 || proLimits["maxRetentionDays"] != 30 {
		t.Fatalf("expected PRO retention=30 and maxRetentionDays=30, got %+v", proLimits)
	}

	entLimits := guard.GetTeamPlanLimits(context.Background(), entTeam.ID)
	if entLimits["maxMonitors"] != 250 || entLimits["maxStatusPages"] != 25 || entLimits["maxHeartbeats"] != 250 {
		t.Fatalf("unexpected SCALE/ENTERPRISE monitoring limits: %+v", entLimits)
	}
	if entLimits["monitoringRetentionDays"] != 180 || entLimits["maxRetentionDays"] != 180 {
		t.Fatalf("expected SCALE/ENTERPRISE custom retention=180 and maxRetentionDays=180, got %+v", entLimits)
	}

	// Verify Monitoring Pro upgrade on an otherwise FREE team elevates ONLY monitoring limits
	// (including check frequency and multi-step count) without leaking into other products.
	if err := db.Create(&entities.TeamEntitlement{
		TeamID:  freeTeam.ID,
		Product: entities.ProductMonitoring,
		Tier:    entities.EntitlementTierPro,
		Enabled: true,
	}).Error; err != nil {
		t.Fatalf("create addon entitlement: %v", err)
	}
	addonLimits := guard.GetTeamPlanLimits(context.Background(), freeTeam.ID)
	if addonLimits["maxMonitors"] != 50 || addonLimits["maxStatusPages"] != 5 || addonLimits["maxHeartbeats"] != 50 {
		t.Fatalf("expected Monitoring Pro add-on to elevate monitoring limits, got %+v", addonLimits)
	}
	if addonLimits["minMonitorFreqSecs"] != uint64(30) || addonLimits["maxMonitorSteps"] != 10 {
		t.Fatalf("expected Monitoring Pro add-on to elevate freq/steps, got %+v", addonLimits)
	}
	if addonLimits["monitoringRetentionDays"] != 30 || addonLimits["maxRetentionDays"] != 30 {
		t.Fatalf("expected Monitoring Pro add-on retention=30, got %+v", addonLimits)
	}
	// Verify Log Search and Agent Context stay on FREE limits (product isolation)
	if addonLimits["logRetentionDays"] != 7 || addonLimits["maxRepos"] != 3 {
		t.Fatalf("expected non-upgraded products to remain on FREE limits, got %+v", addonLimits)
	}
}
