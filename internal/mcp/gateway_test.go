package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entities"
)

func TestCallPantomathMCP_StreamableHTTPSSE(t *testing.T) {
	var receivedAccept string
	var receivedTenant string
	var receivedAuth string
	var receivedParams ToolCallParams

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		receivedAccept = r.Header.Get("Accept")
		receivedTenant = r.Header.Get("X-Opsway-Tenant-ID")
		receivedAuth = r.Header.Get("Authorization")

		var req JSONRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("failed to decode request: %v", err)
		}
		if err := json.Unmarshal(req.Params, &receivedParams); err != nil {
			t.Fatalf("failed to decode params: %v", err)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"Live GraphRAG answer from Pantomath\"}]}}\n\n"))
	}))
	defer srv.Close()

	gw := NewGateway(GatewayConfig{
		LogSearchAgentKey: "pantomath-internal-key",
		PantomathURL:      srv.URL,
		PantomathEnabled:  true,
	}, nil, nil, nil, nil, nil)

	res, err := gw.CallTool(context.Background(), 42, "pantomath.ask_codebase", map[string]interface{}{
		"query":   "How is postgres configured?",
		"product": "status-monitoring",
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !strings.Contains(receivedAccept, "text/event-stream") {
		t.Fatalf("expected Accept header to include text/event-stream, got %q", receivedAccept)
	}
	if receivedTenant != "team_42" {
		t.Fatalf("expected X-Opsway-Tenant-ID team_42, got %q", receivedTenant)
	}
	if receivedAuth != "Bearer pantomath-internal-key" {
		t.Fatalf("expected Authorization Bearer pantomath-internal-key, got %q", receivedAuth)
	}
	if receivedParams.Name != "ask_pantomath" {
		t.Fatalf("expected upstream tool ask_pantomath, got %q", receivedParams.Name)
	}
	if got := receivedParams.Arguments["product"]; got != "status_monitoring" {
		t.Fatalf("expected hyphen-normalized product status_monitoring, got %v", got)
	}
	if got := receivedParams.Arguments["tenant"]; got != "team_42" {
		t.Fatalf("expected tenant arg team_42, got %v", got)
	}
	if res == nil || len(res.Content) == 0 || res.Content[0].Text != "Live GraphRAG answer from Pantomath" {
		t.Fatalf("unexpected tool result: %+v", res)
	}
}

func TestCallLogSearchMCP_PassesTeamTenantHeader(t *testing.T) {
	var receivedTenant string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedTenant = r.Header.Get("X-Opsway-Tenant-ID")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	defer srv.Close()

	gw := NewGateway(GatewayConfig{
		LogSearchURL:      srv.URL,
		LogSearchAgentKey: "test-key",
	}, nil, nil, nil, nil, nil)

	res, err := gw.CallTool(context.Background(), 99, "logs.list_services", map[string]interface{}{})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if receivedTenant != "team_99" {
		t.Fatalf("expected X-Opsway-Tenant-ID team_99, got %q", receivedTenant)
	}
	if res == nil || len(res.Content) == 0 || res.Content[0].Text != "ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestParseMCPToolResponse_PlainJSON(t *testing.T) {
	raw := []byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`)
	res, err := parseMCPToolResponse(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Content) != 1 || res.Content[0].Text != "ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestCallMonitoringMCP_ForwardsToStandaloneMonitoring(t *testing.T) {
	var receivedAuth string
	var receivedTenant string
	var receivedParams ToolCallParams

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		receivedAuth = r.Header.Get("Authorization")
		receivedTenant = r.Header.Get("X-Opsway-Tenant-ID")

		var req JSONRPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode rpc req: %v", err)
		}
		if err := json.Unmarshal(req.Params, &receivedParams); err != nil {
			t.Fatalf("decode rpc params: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"remote-monitoring-ok"}]}}`))
	}))
	defer srv.Close()

	gw := NewGateway(GatewayConfig{
		MonitoringURL:    srv.URL,
		MonitoringAPIKey: "mon-internal-secret",
	}, nil, nil, nil, nil, nil)

	res, err := gw.CallTool(context.Background(), 7, "monitoring.list_active_incidents", map[string]interface{}{"limit": 10})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if receivedAuth != "Bearer mon-internal-secret" {
		t.Fatalf("expected Authorization Bearer mon-internal-secret, got %q", receivedAuth)
	}
	if receivedTenant != "team_7" {
		t.Fatalf("expected X-Opsway-Tenant-ID team_7, got %q", receivedTenant)
	}
	if receivedParams.Name != "monitoring.list_active_incidents" {
		t.Fatalf("expected tool monitoring.list_active_incidents, got %q", receivedParams.Name)
	}
	if res == nil || len(res.Content) == 0 || res.Content[0].Text != "remote-monitoring-ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestCallMonitoringMCP_FallsBackToLocalOnFailure(t *testing.T) {
	failingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
	}))
	defer failingSrv.Close()

	gw := NewGateway(GatewayConfig{
		MonitoringURL:    failingSrv.URL,
		MonitoringAPIKey: "mon-internal-secret",
	}, nil, nil, nil, nil, nil)

	res, err := gw.CallTool(context.Background(), 7, "monitoring.list_active_incidents", map[string]interface{}{})
	if err != nil {
		t.Fatalf("expected graceful fallback without error, got %v", err)
	}
	if res == nil || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "active_incidents") {
		t.Fatalf("expected local monolith fallback payload, got %+v", res)
	}
}

type stubDataPlaneRouter struct {
	enabled     bool
	resp        *dataplane.ProxiedResponse
	proxyErr    error
	called      bool
	lastPath    string
	lastHeaders http.Header
	lastProduct entities.ProductSlug
}

func (s *stubDataPlaneRouter) IsBYOCEnabled(_ context.Context, _ uint, _ entities.ProductSlug) (bool, error) {
	return s.enabled, nil
}

func (s *stubDataPlaneRouter) ProxyHTTP(_ context.Context, _ uint, product entities.ProductSlug, _ string, path string, _ string, headers http.Header, _ []byte) (*dataplane.ProxiedResponse, error) {
	s.called = true
	s.lastPath = path
	s.lastProduct = product
	s.lastHeaders = headers.Clone()
	return s.resp, s.proxyErr
}

func TestCallLogSearchMCP_RoutesThroughBYOCTunnel(t *testing.T) {
	gw := NewGateway(GatewayConfig{
		LogSearchURL:      "http://should-not-be-called.invalid",
		LogSearchAgentKey: "agent-key",
	}, nil, nil, nil, nil, nil)

	rpcResp, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]interface{}{
			"content": []map[string]string{{"type": "text", "text": "byoc-log-search-result"}},
		},
	})
	router := &stubDataPlaneRouter{
		enabled: true,
		resp: &dataplane.ProxiedResponse{
			Status: http.StatusOK,
			Body:   rpcResp,
		},
	}
	gw.SetDataPlaneRouter(router)

	res, err := gw.CallTool(context.Background(), 42, "logs.get_error_summary", map[string]interface{}{"service_name": "payments"})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !router.called || router.lastPath != "/mcp" {
		t.Fatalf("expected BYOC router to be called with /mcp, got called=%v path=%q", router.called, router.lastPath)
	}
	if gotAuth := router.lastHeaders.Get("Authorization"); strings.Contains(gotAuth, "agent-key") {
		t.Fatalf("BYOC tunnel must NEVER receive internal shared secret, got Authorization=%q", gotAuth)
	}
	if res == nil || len(res.Content) == 0 || res.Content[0].Text != "byoc-log-search-result" {
		t.Fatalf("unexpected BYOC MCP result: %+v", res)
	}

	// Verify offline BYOC tunnel returns explicit error rather than silently returning SaaS fallback
	router.resp = nil
	router.proxyErr = dataplane.ErrTunnelNotConnected
	resOffline, err := gw.CallTool(context.Background(), 42, "logs.get_error_summary", map[string]interface{}{"service_name": "payments"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resOffline == nil || !resOffline.IsError || !strings.Contains(resOffline.Content[0].Text, "byoc_tunnel_offline") {
		t.Fatalf("expected explicit byoc_tunnel_offline error result, got %+v", resOffline)
	}
}

func TestTryBYOCMCP_UsesMintedTeamJWTAndNeverLeaksInternalSecrets(t *testing.T) {
	gw := NewGateway(GatewayConfig{
		MonitoringURL:     "http://saas-mon.invalid",
		MonitoringAPIKey:  "super-secret-monitoring-key",
		LogSearchURL:      "http://saas-logs.invalid",
		LogSearchAgentKey: "super-secret-agent-key",
		PantomathURL:      "http://saas-panto.invalid",
		PantomathEnabled:  true,
	}, nil, nil, nil, nil, nil)

	rpcResp, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]interface{}{
			"content": []map[string]string{{"type": "text", "text": "byoc-ok"}},
		},
	})
	router := &stubDataPlaneRouter{
		enabled: true,
		resp: &dataplane.ProxiedResponse{
			Status: http.StatusOK,
			Body:   rpcResp,
		},
	}
	gw.SetDataPlaneRouter(router)

	var mintedForTeam uint
	gw.SetTokenMinter(func(_ context.Context, teamID uint) (string, error) {
		mintedForTeam = teamID
		return "rs256.team.jwt.token", nil
	})

	for _, tc := range []struct {
		tool    string
		product entities.ProductSlug
	}{
		{"monitoring.list_active_incidents", entities.ProductMonitoring},
		{"logs.list_services", entities.ProductLogSearch},
		{"pantomath.list_products", entities.ProductPantomath},
	} {
		router.called = false
		router.lastHeaders = nil
		mintedForTeam = 0

		res, err := gw.CallTool(context.Background(), 77, tc.tool, map[string]interface{}{})
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.tool, err)
		}
		if !router.called || router.lastProduct != tc.product {
			t.Fatalf("%s: expected BYOC route for %s, got called=%v product=%s", tc.tool, tc.product, router.called, router.lastProduct)
		}
		if mintedForTeam != 77 {
			t.Fatalf("%s: expected minter called for team 77, got %d", tc.tool, mintedForTeam)
		}
		gotAuth := router.lastHeaders.Get("Authorization")
		if gotAuth != "Bearer rs256.team.jwt.token" {
			t.Fatalf("%s: expected minted JWT Bearer header, got %q", tc.tool, gotAuth)
		}
		if strings.Contains(gotAuth, "super-secret") {
			t.Fatalf("%s: internal secret leaked over BYOC tunnel: %q", tc.tool, gotAuth)
		}
		if res == nil || res.IsError || len(res.Content) == 0 || res.Content[0].Text != "byoc-ok" {
			t.Fatalf("%s: unexpected result: %+v", tc.tool, res)
		}
	}

	// Token minting failure must fail closed rather than sending unauthenticated or SaaS traffic.
	gw.SetTokenMinter(func(_ context.Context, _ uint) (string, error) {
		return "", context.DeadlineExceeded
	})
	router.called = false
	resErr, err := gw.CallTool(context.Background(), 77, "logs.list_services", map[string]interface{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if router.called {
		t.Fatalf("expected BYOC proxy NOT to be called when JWT minting fails")
	}
	if resErr == nil || !resErr.IsError || !strings.Contains(resErr.Content[0].Text, "byoc_auth_error") {
		t.Fatalf("expected byoc_auth_error, got %+v", resErr)
	}
}
