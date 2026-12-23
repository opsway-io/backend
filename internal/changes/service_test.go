package changes

import (
	"context"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newTestService(t *testing.T) Service {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&entities.ChangeEvent{}); err != nil {
		t.Fatal(err)
	}
	return NewService(db)
}

func fluxEvent(name, kind, sha, severity string) FluxEvent {
	var ev FluxEvent
	ev.InvolvedObject.Kind = kind
	ev.InvolvedObject.Name = name
	ev.Severity = severity
	ev.Timestamp = "2026-12-18T12:00:00Z"
	ev.Message = "Applied revision: master@sha1:" + sha
	ev.Reason = "ReconciliationSucceeded"
	ev.ReportingController = "kustomize-controller"
	ev.Metadata = map[string]string{"revision": "master@sha1:" + sha}
	return ev
}

func TestRecordFluxDeduplicatesAndIgnoresSources(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()

	ev, dedup, err := svc.RecordFlux(ctx, 1, fluxEvent("security", "Kustomization", "4a2e6c80a68854a138e6f638a6f11c349375d9b9", "info"))
	if err != nil || dedup || ev == nil {
		t.Fatalf("first flux event: ev=%v dedup=%v err=%v", ev, dedup, err)
	}
	if ev.ServiceName != "security" || ev.Kind != "FLUX_SYNC" || ev.CommitSHA != "4a2e6c80a688" || ev.Status != "DEPLOYED" || ev.Repository != "" {
		t.Fatalf("unexpected change: %+v", ev)
	}

	if _, dedup, _ := svc.RecordFlux(ctx, 1, fluxEvent("security", "Kustomization", "4a2e6c80a68854a138e6f638a6f11c349375d9b9", "info")); !dedup {
		t.Fatal("repeating the same revision and status should deduplicate")
	}
	if _, dedup, _ := svc.RecordFlux(ctx, 2, fluxEvent("security", "Kustomization", "4a2e6c80a68854a138e6f638a6f11c349375d9b9", "info")); dedup {
		t.Fatal("another team's identical event must not deduplicate against team 1")
	}
	failed, dedup, _ := svc.RecordFlux(ctx, 1, fluxEvent("security", "Kustomization", "4a2e6c80a68854a138e6f638a6f11c349375d9b9", "error"))
	if dedup || failed == nil || failed.Status != "FAILED" {
		t.Fatalf("a failure on the same revision should be recorded: %+v dedup=%v", failed, dedup)
	}
	if ignored, _, _ := svc.RecordFlux(ctx, 1, fluxEvent("flux-system", "GitRepository", "abc", "info")); ignored != nil {
		t.Fatal("GitRepository events should be ignored")
	}
}

func TestRecordRiskScoreCorrelateAndIsolation(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	now := time.Now().UTC()

	risky, err := svc.Record(ctx, 1, Input{
		ServiceName: "billing", Kind: "CONFIG_CHANGE", Title: "Rotate billing database secret",
		FilesChanged: 30, BlastRadius: []string{"billing", "checkout", "invoices"},
		OccurredAt: now.Add(-30 * time.Minute).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if risky.RiskLevel != "CRITICAL" || risky.RiskScore < 75 {
		t.Fatalf("expected a critical change, got %d %s", risky.RiskScore, risky.RiskLevel)
	}
	if _, err := svc.Record(ctx, 1, Input{ServiceName: "docs", Environment: "staging", Title: "Typo", OccurredAt: now.Add(-5 * time.Hour).Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Record(ctx, 1, Input{}); err == nil {
		t.Fatal("a change without a title must be rejected")
	}

	got, err := svc.Correlate(ctx, 1, "checkout", now, 120)
	if err != nil || len(got) != 1 || got[0].ID != risky.ID {
		t.Fatalf("correlate by blast radius: %+v %v", got, err)
	}
	if other, _ := svc.Correlate(ctx, 2, "", now, 120); len(other) != 0 {
		t.Fatalf("team 2 must not see team 1 changes: %+v", other)
	}
	if _, err := svc.Get(ctx, 2, risky.ID); err != ErrNotFound {
		t.Fatalf("cross-team get should be not found, got %v", err)
	}

	rolled, err := svc.MarkRolledBack(ctx, 1, risky.ID)
	if err != nil || rolled.Status != "ROLLED_BACK" {
		t.Fatalf("rollback: %+v %v", rolled, err)
	}
	sum, err := svc.Summary(ctx, 1)
	if err != nil || sum.TotalChanges != 2 || sum.HighRiskChanges != 1 || sum.Rollbacks != 1 || sum.ProductionDeploys != 1 {
		t.Fatalf("summary: %+v %v", sum, err)
	}

	res, handled, err := CallTool(ctx, svc, 1, "changes.get_summary", nil)
	if !handled || err != nil || res.(Summary).TotalChanges != 2 {
		t.Fatalf("MCP get_summary: %+v %v %v", res, handled, err)
	}
	if _, handled, _ := CallTool(ctx, svc, 1, "monitoring.list_monitors", nil); handled {
		t.Fatal("non-changes tools must not be handled")
	}
}
