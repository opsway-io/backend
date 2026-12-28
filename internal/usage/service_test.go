package usage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/pkg/hubsdk"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestBuildQuotaItem(t *testing.T) {
	okItem := buildQuotaItem("monitors", "Active Monitors", 10, 50, "monitors", nil)
	if okItem.Status != "ok" || okItem.Percent != 20.0 {
		t.Fatalf("expected ok/20.0, got %s/%.1f", okItem.Status, okItem.Percent)
	}

	warnItem := buildQuotaItem("logs", "Log Ingestion", 42, 50, "GB", nil)
	if warnItem.Status != "warning" || warnItem.Percent != 84.0 {
		t.Fatalf("expected warning/84.0, got %s/%.1f", warnItem.Status, warnItem.Percent)
	}

	critItem := buildQuotaItem("runs", "AI Runs", 29, 30, "runs", nil)
	if critItem.Status != "critical" {
		t.Fatalf("expected critical, got %s", critItem.Status)
	}

	unlim := buildQuotaItem("monitors", "Active Monitors", 120, -1, "monitors", nil)
	if unlim.Status != "unlimited" || unlim.Percent != 0 {
		t.Fatalf("expected unlimited/0, got %s/%.1f", unlim.Status, unlim.Percent)
	}
}

func TestCalculateBillingCycleAndProjection(t *testing.T) {
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	cycle := calculateBillingCycle(now)
	if cycle.DaysTotal != 30 {
		t.Fatalf("expected 30 days in November, got %d", cycle.DaysTotal)
	}
	if cycle.DaysElapsed != 15 || cycle.DaysRemaining != 15 {
		t.Fatalf("expected 15 elapsed / 15 remaining, got %d / %d", cycle.DaysElapsed, cycle.DaysRemaining)
	}

	proj := projectMonthlyUsage(15, cycle)
	if proj == nil || *proj != 30.0 {
		t.Fatalf("expected projection 30.0, got %v", proj)
	}
}

func TestBuildDateSeries(t *testing.T) {
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 5, 23, 59, 0, 0, time.UTC)
	dates, byDate := buildDateSeries(from, to)
	if len(dates) != 5 || len(byDate) != 5 {
		t.Fatalf("expected 5 days, got %d", len(dates))
	}
	if dates[0] != "2026-11-01" || dates[4] != "2026-11-05" {
		t.Fatalf("unexpected boundaries: %s .. %s", dates[0], dates[4])
	}
}

func TestLogRetentionTierDefaultsAndCaps(t *testing.T) {
	freeTeam := &entities.Team{PaymentPlan: entities.PaymentPlanFree}
	if got := freeTeam.EffectiveLogRetentionDays(entities.EntitlementTierFree); got != 7 {
		t.Fatalf("expected Free default 7d, got %d", got)
	}
	custom180 := 180
	freeTeam.LogRetentionDays = &custom180
	if got := freeTeam.EffectiveLogRetentionDays(entities.EntitlementTierFree); got != 7 {
		t.Fatalf("expected Free clamped to 7d, got %d", got)
	}
	if got := freeTeam.EffectiveLogRetentionDays(entities.EntitlementTierPro); got != 30 {
		t.Fatalf("expected Pro clamped to 30d, got %d", got)
	}
	if got := freeTeam.EffectiveLogRetentionDays(entities.EntitlementTierEnterprise); got != 180 {
		t.Fatalf("expected Enterprise custom 180d, got %d", got)
	}
}

func openUsagePullTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(
		&entities.Team{},
		&entities.User{},
		&entities.TeamUser{},
		&entities.TeamInvitation{},
		&entities.TeamEntitlement{},
		&entities.ServiceCatalogItem{},
		&entities.APIKey{},
		&entities.UsageDailyCounter{},
		&entities.QuotaNotificationState{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestGetTeamUsage_PullsRemoteMonitoringSnapshotAndFallsBack(t *testing.T) {
	db := openUsagePullTestDB(t)
	team := entities.Team{Name: "remote-mon-team", PaymentPlan: entities.PaymentPlanPro}
	if err := db.Create(&team).Error; err != nil {
		t.Fatalf("create team: %v", err)
	}

	var gotAuth, gotTenant, gotFrom, gotTo string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/internal/usage" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotTenant = r.URL.Query().Get("tenant")
		gotFrom = r.URL.Query().Get("from")
		gotTo = r.URL.Query().Get("to")

		snap := hubsdk.ProductUsageSnapshot{
			Product: "monitoring",
			Tenant:  gotTenant,
			TeamID:  team.ID,
			UsedQuotas: map[string]float64{
				"monitors":            12,
				"status_pages":        3,
				"escalation_policies": 2,
			},
			Stats: map[string]int64{
				"probeExecutions":       4200,
				"activeHeartbeats":      7,
				"notificationsSent":     19,
				"incidentsOpened":       4,
				"statusPageSubscribers": 55,
			},
			DailySeries: []hubsdk.DailyProductMetric{
				{
					Date: "2026-12-02",
					Metrics: map[string]int64{
						"probes":        1500,
						"incidents":     2,
						"notifications": 6,
					},
				},
			},
			TopConsumers: []map[string]interface{}{
				{"monitorId": 101, "name": "Checkout API", "probes": 2100},
				{"monitorId": 102, "probes": 1050},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
	}))
	defer srv.Close()

	svc := NewService(db, products.NewRegistry(map[string]products.Endpoint{
		"monitoring": {URL: srv.URL, InternalKey: "mon-internal-key"},
	}, "fallback-key"), nil)

	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 3, 23, 59, 59, 0, time.UTC)

	res, err := svc.GetTeamUsage(context.Background(), team.ID, from, to)
	if err != nil {
		t.Fatalf("GetTeamUsage failed: %v", err)
	}
	if gotAuth != "Bearer mon-internal-key" {
		t.Fatalf("expected Authorization Bearer mon-internal-key, got %q", gotAuth)
	}
	if gotTenant != "team_1" || gotFrom == "" || gotTo == "" {
		t.Fatalf("unexpected query params: tenant=%q from=%q to=%q", gotTenant, gotFrom, gotTo)
	}

	mon := res.Products.Monitoring
	if mon.ProbeExecutions != 4200 || mon.ActiveHeartbeats != 7 || mon.NotificationsSent != 19 || mon.IncidentsOpened != 4 || mon.StatusPageSubscribers != 55 {
		t.Fatalf("unexpected remote MonitoringUsage stats: %+v", mon)
	}
	if len(mon.Quotas) < 3 || mon.Quotas[0].Used != 12 || mon.Quotas[1].Used != 3 || mon.Quotas[2].Used != 2 {
		t.Fatalf("unexpected remote MonitoringUsage quotas: %+v", mon.Quotas)
	}
	if len(res.TopConsumers.Monitors) != 2 || res.TopConsumers.Monitors[0].Name != "Checkout API" || res.TopConsumers.Monitors[0].SharePct != 50.0 {
		t.Fatalf("unexpected remote TopConsumers.Monitors: %+v", res.TopConsumers.Monitors)
	}
	if res.TopConsumers.Monitors[1].Name != "Monitor #102" || res.TopConsumers.Monitors[1].SharePct != 25.0 {
		t.Fatalf("unexpected second TopConsumer: %+v", res.TopConsumers.Monitors[1])
	}
	var foundDay bool
	for _, pt := range res.Timeseries {
		if pt.Date == "2026-12-02" {
			foundDay = true
			if pt.Probes != 1500 || pt.Incidents != 2 || pt.Notifications != 6 {
				t.Fatalf("unexpected timeseries point for 2026-12-02: %+v", pt)
			}
		}
	}
	if !foundDay {
		t.Fatalf("expected 2026-12-02 in timeseries")
	}

	// An unreachable Monitoring service reports zero usage rather than
	// reading stale Hub tables.
	failingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer failingSrv.Close()

	svc = NewService(db, products.NewRegistry(map[string]products.Endpoint{
		"monitoring": {URL: failingSrv.URL, InternalKey: "mon-internal-key"},
	}, ""), nil)
	fallbackRes, err := svc.GetTeamUsage(context.Background(), team.ID, from, to)
	if err != nil {
		t.Fatalf("GetTeamUsage with unreachable monitoring failed: %v", err)
	}
	if fallbackRes.Products.Monitoring.Quotas[0].Used != 0 {
		t.Fatalf("expected zero monitors when monitoring is unreachable, got %v", fallbackRes.Products.Monitoring.Quotas[0].Used)
	}
}

func TestFetchPantomathUsageAndPurge_SendInternalAuthHeader(t *testing.T) {
	var gotUsageAuth, gotUsageTenant string
	var gotPurgeAuth, gotPurgeTenant string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/usage":
			gotUsageAuth = r.Header.Get("Authorization")
			gotUsageTenant = r.Header.Get("X-Opsway-Tenant-ID")
			if gotUsageAuth != "Bearer test-internal-key" {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"tenant":           "team_7",
				"indexed_products": 2,
				"indexed_repos":    5,
				"vector_chunks":    1234,
				"products": []map[string]interface{}{
					{"product": "hub", "repo_count": 2, "vector_chunks": 800, "source": "indexed"},
					{"product": "log_search", "repo_count": 3, "vector_chunks": 434, "source": "indexed"},
				},
			})
		case "/v1/products/hub/purge":
			gotPurgeAuth = r.Header.Get("Authorization")
			gotPurgeTenant = r.Header.Get("X-Opsway-Tenant-ID")
			if gotPurgeAuth != "Bearer test-internal-key" {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"product":"hub","droppedCollections":1}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	svc := NewService(nil, products.NewRegistry(map[string]products.Endpoint{
		"pantomath": {URL: srv.URL, InternalKey: "test-internal-key"},
	}, ""), nil).(*serviceImpl)
	res := svc.fetchPantomathUsage(context.Background(), 7)
	if res == nil {
		t.Fatalf("expected non-nil pantomath usage response")
	}
	if gotUsageAuth != "Bearer test-internal-key" {
		t.Fatalf("expected Authorization Bearer test-internal-key, got %q", gotUsageAuth)
	}
	if gotUsageTenant != "team_7" {
		t.Fatalf("expected X-Opsway-Tenant-ID team_7, got %q", gotUsageTenant)
	}
	if res.IndexedProducts != 2 || len(res.Products) != 2 {
		t.Fatalf("expected 2 indexed products, got %+v", res)
	}

	guard := &Guard{usageSvc: svc, httpClient: srv.Client()}
	if ok := guard.purgePantomathProduct(context.Background(), 7, "hub"); !ok {
		t.Fatalf("expected purgePantomathProduct to succeed")
	}
	if gotPurgeAuth != "Bearer test-internal-key" {
		t.Fatalf("expected purge Authorization Bearer test-internal-key, got %q", gotPurgeAuth)
	}
	if gotPurgeTenant != "team_7" {
		t.Fatalf("expected purge X-Opsway-Tenant-ID team_7, got %q", gotPurgeTenant)
	}
}

func TestFetchUsage_NoCrossTenantFallbackWhenZero(t *testing.T) {
	var pantoTenants []string
	pantoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant := r.Header.Get("X-Opsway-Tenant-ID")
		pantoTenants = append(pantoTenants, tenant)
		w.Header().Set("Content-Type", "application/json")
		if tenant == "" {
			// Simulate another tenant's data that must NEVER leak into team_42
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"indexed_products": 5,
				"vector_chunks":    99999,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"tenant":           tenant,
			"indexed_products": 0,
			"vector_chunks":    0,
		})
	}))
	defer pantoSrv.Close()

	var logTenants []string
	logSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant := r.Header.Get("X-Opsway-Tenant-ID")
		logTenants = append(logTenants, tenant)
		w.Header().Set("Content-Type", "application/json")
		if tenant == "" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"events_ingested": 50000,
				"bytes_ingested":  10485760,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"tenant_id":       tenant,
			"events_ingested": 0,
			"bytes_ingested":  0,
		})
	}))
	defer logSrv.Close()

	svc := NewService(nil, products.NewRegistry(map[string]products.Endpoint{
		"log_search": {URL: logSrv.URL, InternalKey: "test-key"},
		"pantomath":  {URL: pantoSrv.URL, InternalKey: "test-key"},
	}, ""), nil).(*serviceImpl)
	now := time.Now().UTC()

	pantoRes := svc.fetchPantomathUsage(context.Background(), 42)
	if pantoRes == nil || pantoRes.IndexedProducts != 0 || pantoRes.VectorChunks != 0 {
		t.Fatalf("expected 0 pantomath usage for team_42, got %+v", pantoRes)
	}
	if len(pantoTenants) != 1 || pantoTenants[0] != "team_42" {
		t.Fatalf("expected single tenant-scoped pantomath request, got %v", pantoTenants)
	}

	logRes := svc.fetchLogSearchUsage(context.Background(), 42, now.Add(-time.Hour), now)
	if logRes == nil || logRes.EventsIngested != 0 || logRes.BytesIngested != 0 {
		t.Fatalf("expected 0 log-search usage for team_42, got %+v", logRes)
	}
	if len(logTenants) != 1 || logTenants[0] != "team_42" {
		t.Fatalf("expected single tenant-scoped log-search request, got %v", logTenants)
	}
}

func TestGetTeamUsage_ReadsAgentTriggerBreakdown(t *testing.T) {
	db := openUsagePullTestDB(t)
	team := entities.Team{Name: "agents-team", PaymentPlan: entities.PaymentPlanPro}
	if err := db.Create(&team).Error; err != nil {
		t.Fatal(err)
	}
	agents := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(hubsdk.ProductUsageSnapshot{
			Product: "managed_agent",
			Breakdowns: map[string][]map[string]interface{}{
				"triggers": {{"name": "LOG_SPIKE", "runs": 4, "tokens": 1200, "avgDurationMs": 850}},
			},
		})
	}))
	defer agents.Close()

	svc := NewService(db, products.NewRegistry(map[string]products.Endpoint{
		"managed_agent": {URL: agents.URL, InternalKey: "k"},
	}, ""), nil)
	res, err := svc.GetTeamUsage(context.Background(), team.ID, time.Now().AddDate(0, 0, -7), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	got := res.TopConsumers.AgentTriggers
	if len(got) != 1 || got[0].TriggerSource != "LOG_SPIKE" || got[0].Runs != 4 || got[0].TokensUsed != 1200 || got[0].AvgDurationMs != 850 {
		t.Fatalf("unexpected agent triggers: %+v", got)
	}
}
