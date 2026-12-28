package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opsway-io/backend/internal/products"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func catalogServer(t *testing.T, wantKey string, body any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/internal/catalog-resources" || r.Header.Get("Authorization") != "Bearer "+wantKey || r.URL.Query().Get("tenant") != "team_5" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDiscoverAllProductResourcesAcrossShapes(t *testing.T) {
	mon := catalogServer(t, "mon-key", map[string]any{"resources": []map[string]any{{"id": 11, "name": "Checkout API", "type": "monitor"}}})
	inc := catalogServer(t, "inc-key", map[string]any{"resources": []map[string]any{{"resourceId": "3", "resourceType": "on_call_schedule", "name": "Primary", "url": "https://incidents.opsway.eu/on-call"}}})
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", 500) }))
	defer down.Close()

	svc := NewService(nil, products.NewRegistry(map[string]products.Endpoint{
		"monitoring": {URL: mon.URL, InternalKey: "mon-key"},
		"incidents":  {URL: inc.URL, InternalKey: "inc-key"},
		"traces":     {URL: down.URL, InternalKey: "x"},
	}, ""))

	res := svc.DiscoverAllProductResources(context.Background(), 5)
	require.Len(t, res, 2, "unreachable products are skipped")
	assert.Equal(t, DiscoveredResource{ID: 11, Name: "Checkout API", Product: "monitoring", Type: "monitor"}, res[0])
	assert.Equal(t, uint(3), res[1].ID)
	assert.Equal(t, "incidents", res[1].Product)
	assert.Equal(t, "on_call_schedule", res[1].Type)
	assert.Equal(t, "https://incidents.opsway.eu/on-call", res[1].Meta["url"])

	monOnly, err := svc.DiscoverMonitoringResources(context.Background(), 5)
	require.NoError(t, err)
	assert.Len(t, monOnly, 1)
}

func TestDiscoverMonitoringResourcesWithoutMonitoringDeployed(t *testing.T) {
	svc := NewService(nil, products.NewRegistry(nil, ""))
	res, err := svc.DiscoverMonitoringResources(context.Background(), 5)
	require.NoError(t, err)
	assert.Empty(t, res)
}
