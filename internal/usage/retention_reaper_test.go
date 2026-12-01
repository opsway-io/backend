package usage

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func openRetentionTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&entities.Team{}, &entities.TeamEntitlement{}, &entities.IncidentInvestigation{}); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}
	return db
}

func TestUpdateRetentionSettings_EnforcesPlanCaps(t *testing.T) {
	db := openRetentionTestDB(t)
	team := entities.Team{Name: "free-team", PaymentPlan: entities.PaymentPlanFree}
	if err := db.Create(&team).Error; err != nil {
		t.Fatalf("create team: %v", err)
	}

	svc := NewService(db, nil, nil, "", "", "", nil)

	// Shortening within Free cap (7d monitoring, 7d logs, 14d cold, 14d agents) must succeed
	monDays := 3
	logDays := 5
	agentDays := 7
	updated, err := svc.UpdateRetentionSettings(context.Background(), team.ID, UpdateRetentionSettingsInput{
		MonitoringRetentionDays: &monDays,
		LogRetentionDays:        &logDays,
		AgentRetentionDays:      &agentDays,
	})
	if err != nil {
		t.Fatalf("expected shortening within cap to succeed, got: %v", err)
	}
	if updated.Monitoring.RetentionDays != 3 || updated.LogSearch.RetentionDays != 5 || updated.ManagedAgent.RetentionDays != 7 {
		t.Fatalf("unexpected updated retention: %+v", updated)
	}

	// Exceeding Free Monitoring cap (7d) must fail with upgrade prompt
	tooHighMon := 30
	if _, err := svc.UpdateRetentionSettings(context.Background(), team.ID, UpdateRetentionSettingsInput{
		MonitoringRetentionDays: &tooHighMon,
	}); err == nil || !strings.Contains(err.Error(), "exceeds your") {
		t.Fatalf("expected plan cap error for monitoring retention=30 on FREE, got: %v", err)
	}

	// Exceeding Free Agent cap (14d) must fail with upgrade prompt
	tooHighAgent := 90
	if _, err := svc.UpdateRetentionSettings(context.Background(), team.ID, UpdateRetentionSettingsInput{
		AgentRetentionDays: &tooHighAgent,
	}); err == nil || !strings.Contains(err.Error(), "exceeds your") {
		t.Fatalf("expected plan cap error for agent retention=90 on FREE, got: %v", err)
	}

	// Upgrading team to Enterprise allows 365d
	db.Model(&team).Update("payment_plan", entities.PaymentPlanEnterprise)
	entDays := 365
	entUpdated, err := svc.UpdateRetentionSettings(context.Background(), team.ID, UpdateRetentionSettingsInput{
		MonitoringRetentionDays: &entDays,
		AgentRetentionDays:      &entDays,
	})
	if err != nil {
		t.Fatalf("expected Enterprise 365d retention to succeed, got: %v", err)
	}
	if entUpdated.Monitoring.RetentionDays != 365 || entUpdated.ManagedAgent.RetentionDays != 365 {
		t.Fatalf("unexpected Enterprise retention: %+v", entUpdated)
	}
}

func TestReapExpiredDataOnce_PrunesCompletedInvestigations(t *testing.T) {
	db := openRetentionTestDB(t)
	team := entities.Team{Name: "reap-team", PaymentPlan: entities.PaymentPlanFree}
	if err := db.Create(&team).Error; err != nil {
		t.Fatalf("create team: %v", err)
	}

	oldTime := time.Now().UTC().AddDate(0, 0, -20)
	recentTime := time.Now().UTC().AddDate(0, 0, -2)

	// 1. Expired completed investigation (should be pruned; Free cap = 14d)
	db.Create(&entities.IncidentInvestigation{
		UUID:      "inv-1",
		TeamID:    team.ID,
		Status:    "COMPLETED",
		CreatedAt: oldTime,
	})
	// 2. Expired but still RUNNING investigation (must NOT be pruned)
	db.Create(&entities.IncidentInvestigation{
		UUID:      "inv-2",
		TeamID:    team.ID,
		Status:    "RUNNING",
		CreatedAt: oldTime,
	})
	// 3. Recent completed investigation (must NOT be pruned)
	db.Create(&entities.IncidentInvestigation{
		UUID:      "inv-3",
		TeamID:    team.ID,
		Status:    "COMPLETED",
		CreatedAt: recentTime,
	})

	pruned := ReapExpiredDataOnce(context.Background(), db, nil, nil)
	if pruned != 1 {
		t.Fatalf("expected 1 pruned investigation, got %d", pruned)
	}

	var remaining int64
	db.Model(&entities.IncidentInvestigation{}).Where("team_id = ?", team.ID).Count(&remaining)
	if remaining != 2 {
		t.Fatalf("expected 2 remaining investigations, got %d", remaining)
	}
}
