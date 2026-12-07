package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestDiscoverMonitoringResources_RemoteAndFallback(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.Exec(`CREATE TABLE monitors (id INTEGER PRIMARY KEY AUTOINCREMENT, team_id INTEGER NOT NULL, name TEXT NOT NULL)`).Error; err != nil {
		t.Fatalf("create monitors table: %v", err)
	}
	if err := db.Exec(`INSERT INTO monitors (team_id, name) VALUES (?, ?)`, 5, "Local Fallback Monitor").Error; err != nil {
		t.Fatalf("seed local monitor: %v", err)
	}

	var gotAuth, gotTenant string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/internal/catalog-resources" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotTenant = r.URL.Query().Get("tenant")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"product": "monitoring",
			"teamId":  5,
			"resources": []map[string]interface{}{
				{"id": 10, "name": "Checkout API"},
				{"id": 11, "name": "Auth Health"},
			},
		})
	}))
	defer srv.Close()

	svc := NewService(db)
	svc.SetMonitoringConfig(srv.URL, "mon-key")

	resources, err := svc.DiscoverMonitoringResources(context.Background(), 5)
	if err != nil {
		t.Fatalf("DiscoverMonitoringResources failed: %v", err)
	}
	if gotAuth != "Bearer mon-key" || gotTenant != "team_5" {
		t.Fatalf("unexpected request auth=%q tenant=%q", gotAuth, gotTenant)
	}
	if len(resources) != 2 || resources[0].Name != "Checkout API" || resources[0].Product != "monitoring" || resources[0].Type != "monitor" {
		t.Fatalf("unexpected discovered resources: %+v", resources)
	}

	// Verify fallback to local DB when remote monitoring fails
	failingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "offline", http.StatusBadGateway)
	}))
	defer failingSrv.Close()

	svc.SetMonitoringConfig(failingSrv.URL, "mon-key")
	fallback, err := svc.DiscoverMonitoringResources(context.Background(), 5)
	if err != nil {
		t.Fatalf("fallback discovery failed: %v", err)
	}
	if len(fallback) != 1 || fallback[0].Name != "Local Fallback Monitor" {
		t.Fatalf("expected 1 local fallback monitor, got %+v", fallback)
	}
}
