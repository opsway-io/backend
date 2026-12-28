package suite_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest/controllers/suite"
	"github.com/opsway-io/backend/internal/rest/handlers"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	mw "github.com/opsway-io/backend/internal/rest/middleware"
	teamMocks "github.com/opsway-io/backend/internal/team/mocks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type stubAPIKeySvc struct {
	keys map[string]*entities.APIKey
}

func (s *stubAPIKeySvc) Create(_ context.Context, _ uint, _ string) (string, error) { return "", nil }
func (s *stubAPIKeySvc) CreateWithOptions(_ context.Context, _ uint, _ string, _ []string, _ *time.Time) (string, error) {
	return "", nil
}
func (s *stubAPIKeySvc) CreateWithMetadata(_ context.Context, _ uint, _ string, _ []string, _ *time.Time, _ string, _ []string) (string, error) {
	return "", nil
}
func (s *stubAPIKeySvc) GetByTeamID(_ context.Context, _ uint) (*[]entities.APIKey, error) {
	return nil, nil
}
func (s *stubAPIKeySvc) GetByPlaintext(_ context.Context, plaintextKey string) (*entities.APIKey, error) {
	if k, ok := s.keys[plaintextKey]; ok {
		return k, nil
	}
	return nil, echo.ErrUnauthorized
}
func (s *stubAPIKeySvc) Delete(_ context.Context, _, _ uint) error { return nil }

type stubDataPlaneRouter struct {
	enabled     bool
	calls       []string
	lastMethod  string
	lastPath    string
	lastQuery   string
	lastHeaders http.Header
	lastBody    []byte
	resp        *dataplane.ProxiedResponse
}

func (s *stubDataPlaneRouter) IsBYOCEnabled(_ context.Context, _ uint, prod entities.ProductSlug) (bool, error) {
	return s.enabled && prod == entities.ProductPantomath, nil
}

func (s *stubDataPlaneRouter) ProxyHTTP(_ context.Context, _ uint, _ entities.ProductSlug, method, path, rawQuery string, headers http.Header, body []byte) (*dataplane.ProxiedResponse, error) {
	s.calls = append(s.calls, method+" "+path)
	s.lastMethod = method
	s.lastPath = path
	s.lastQuery = rawQuery
	s.lastHeaders = headers.Clone()
	s.lastBody = append([]byte(nil), body...)
	if s.resp != nil {
		return s.resp, nil
	}
	return &dataplane.ProxiedResponse{Status: http.StatusOK, Body: []byte(`{"status":"ok"}`)}, nil
}

type stubAuthSvc struct {
	auth.Service
	userID string
}

func (s *stubAuthSvc) Verify(_ context.Context, token string) (bool, *auth.AccessClaims, error) {
	if token != "valid-session" {
		return false, nil, echo.ErrUnauthorized
	}
	return true, &auth.AccessClaims{
		RegisteredClaims: jwt.RegisteredClaims{Subject: s.userID},
	}, nil
}

func TestInternalEndpoints_FailClosedWhenKeyEmpty(t *testing.T) {
	e := echo.New()
	logger := logrus.NewEntry(logrus.New())

	hEmpty := &suite.Handlers{
		InternalAgentKey: "",
		Logger:           logger,
	}

	req1 := httptest.NewRequest(http.MethodGet, "/v1/internal/quota-state?tenant=team_1", nil)
	rec1 := httptest.NewRecorder()
	err := hEmpty.GetInternalQuotaState(e.NewContext(req1, rec1))
	assert.Equal(t, echo.ErrUnauthorized, err)

	req2 := httptest.NewRequest(http.MethodPost, "/v1/internal/validate-api-key", strings.NewReader(`{"apiKey":"opsway_123"}`))
	rec2 := httptest.NewRecorder()
	err = hEmpty.PostInternalValidateAPIKey(e.NewContext(req2, rec2))
	assert.Equal(t, echo.ErrUnauthorized, err)

	// With configured secret: wrong bearer rejected, exact bearer accepted
	hAuth := &suite.Handlers{
		InternalAgentKey: "top-secret-internal",
		Logger:           logger,
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/v1/internal/quota-state?tenant=team_1", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong")
	err = hAuth.GetInternalQuotaState(e.NewContext(reqBad, httptest.NewRecorder()))
	assert.Equal(t, echo.ErrUnauthorized, err)

	reqGood := httptest.NewRequest(http.MethodGet, "/v1/internal/quota-state?tenant=team_1", nil)
	reqGood.Header.Set("Authorization", "Bearer top-secret-internal")
	recGood := httptest.NewRecorder()
	err = hAuth.GetInternalQuotaState(e.NewContext(reqGood, recGood))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, recGood.Code)
}

func TestPostMCPGateway_EnforcesAPIKeyMCPScope(t *testing.T) {
	e := echo.New()
	logger := logrus.NewEntry(logrus.New())
	gw := mcp.NewGateway(mcp.GatewayConfig{}, nil, logger)

	apiKeys := &stubAPIKeySvc{
		keys: map[string]*entities.APIKey{
			"opsway_ingest_only": {ID: 1, TeamID: 12, Scopes: []string{"ingest"}},
			"opsway_read_only":   {ID: 2, TeamID: 12, Scopes: []string{"read"}},
			"opsway_mcp_key":     {ID: 3, TeamID: 12, Scopes: []string{"mcp"}},
		},
	}

	h := &suite.Handlers{
		MCPGateway:    gw,
		ApiKeyService: apiKeys,
		Logger:        logger,
	}

	call := func(token string) *httptest.ResponseRecorder {
		body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		err := h.PostMCPGateway(e.NewContext(req, rec))
		require.NoError(t, err)
		return rec
	}

	assert.Equal(t, http.StatusForbidden, call("opsway_ingest_only").Code)
	assert.Equal(t, http.StatusForbidden, call("opsway_read_only").Code)
	assert.Equal(t, http.StatusOK, call("opsway_mcp_key").Code)
}

func TestGetMCPTools_RequiresAuthAndPreventsCrossTeamEnumeration(t *testing.T) {
	e := echo.New()
	logger := logrus.NewEntry(logrus.New())
	gw := mcp.NewGateway(mcp.GatewayConfig{}, nil, logger)
	authSvc := &stubAuthSvc{userID: "7"}
	AuthGuard := mw.AuthGuardFactory(logger, authSvc)

	teamSvc := new(teamMocks.Service)
	memberRole := entities.TeamRoleMember
	teamSvc.On("GetUserRole", mock.Anything, uint(5), uint(7)).Return(&memberRole, nil)
	teamSvc.On("GetUserRole", mock.Anything, uint(99), uint(7)).Return((*entities.TeamRole)(nil), echo.ErrNotFound)

	apiKeys := &stubAPIKeySvc{
		keys: map[string]*entities.APIKey{
			"opsway_ingest_only": {ID: 1, TeamID: 5, Scopes: []string{"ingest"}},
			"opsway_mcp_key":     {ID: 2, TeamID: 5, Scopes: []string{"mcp"}},
		},
	}

	root := e.Group("/v1")
	teamGroup := root.Group("/teams/:teamId")
	suite.Register(root, teamGroup, logger, nil, nil, teamSvc, nil, nil, nil, gw, apiKeys, nil, nil, "internal-secret", nil, nil, AuthGuard())

	// 1. Unauthenticated request must fail with 401
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/mcp/tools?teamId=99", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// 2. Authenticated user requesting another team's tools must fail with 403
	reqOther := httptest.NewRequest(http.MethodGet, "/v1/mcp/tools?teamId=99", nil)
	reqOther.Header.Set("Authorization", "Bearer valid-session")
	recOther := httptest.NewRecorder()
	e.ServeHTTP(recOther, reqOther)
	assert.Equal(t, http.StatusForbidden, recOther.Code)

	// 3. Authenticated user requesting own team succeeds with 200
	reqOwn := httptest.NewRequest(http.MethodGet, "/v1/mcp/tools?teamId=5", nil)
	reqOwn.Header.Set("Authorization", "Bearer valid-session")
	recOwn := httptest.NewRecorder()
	e.ServeHTTP(recOwn, reqOwn)
	assert.Equal(t, http.StatusOK, recOwn.Code)

	// 4. Ingest-only API key rejected with 403
	reqIngest := httptest.NewRequest(http.MethodGet, "/v1/mcp/tools", nil)
	reqIngest.Header.Set("Authorization", "Bearer opsway_ingest_only")
	recIngest := httptest.NewRecorder()
	e.ServeHTTP(recIngest, reqIngest)
	assert.Equal(t, http.StatusForbidden, recIngest.Code)

	// 5. MCP-scoped API key succeeds with 200
	reqMCP := httptest.NewRequest(http.MethodGet, "/v1/mcp/tools?teamId=99", nil)
	reqMCP.Header.Set("Authorization", "Bearer opsway_mcp_key")
	recMCP := httptest.NewRecorder()
	e.ServeHTTP(recMCP, reqMCP)
	assert.Equal(t, http.StatusOK, recMCP.Code)
}

func TestSuiteAdminMutations_EnforceOwnerOrAdminRoleGuard(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	logger := logrus.NewEntry(logrus.New())
	authSvc := &stubAuthSvc{userID: "7"}
	AuthGuard := mw.AuthGuardFactory(logger, authSvc)

	memberRole := entities.TeamRoleMember
	teamSvc := new(teamMocks.Service)
	teamSvc.On("GetUserRole", mock.Anything, uint(5), uint(7)).Return(&memberRole, nil)
	TeamGuard := mw.TeamGuardFactory(logger, teamSvc)

	root := e.Group("/v1")
	teamGroup := root.Group("/teams/:teamId", AuthGuard(), TeamGuard())
	suite.Register(root, teamGroup, logger, nil, nil, teamSvc, nil, nil, nil, nil, nil, nil, nil, "internal-secret", nil, nil, AuthGuard(), TeamGuard())

	mutatingAdminRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodPut, "/v1/teams/5/entitlements"},
		{http.MethodPut, "/v1/teams/5/overage-settings"},
		{http.MethodPut, "/v1/teams/5/retention-settings"},
		{http.MethodPut, "/v1/teams/5/log-settings"},
		{http.MethodPut, "/v1/teams/5/pantomath/active-product"},
		{http.MethodPost, "/v1/teams/5/pantomath/products"},
		{http.MethodDelete, "/v1/teams/5/pantomath/products/core"},
		{http.MethodPost, "/v1/teams/5/pantomath/products/core/sync"},
		{http.MethodPost, "/v1/teams/5/pantomath/products/core/repos"},
		{http.MethodDelete, "/v1/teams/5/pantomath/products/core/repos"},
		{http.MethodPost, "/v1/teams/5/service-catalog"},
		{http.MethodPut, "/v1/teams/5/service-catalog/1"},
		{http.MethodDelete, "/v1/teams/5/service-catalog/1"},
		{http.MethodPut, "/v1/teams/5/agent-config"},
		{http.MethodPost, "/v1/teams/5/agent-config/test-notification"},
		{http.MethodPost, "/v1/teams/5/agent-triggers"},
		{http.MethodPut, "/v1/teams/5/agent-triggers/1"},
		{http.MethodDelete, "/v1/teams/5/agent-triggers/1"},
		{http.MethodPost, "/v1/teams/5/investigations/1/remediations/2/approve"},
		{http.MethodPost, "/v1/teams/5/investigations/1/remediations/2/reject"},
	}

	for _, tc := range mutatingAdminRoutes {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid-session")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusForbidden, rec.Code, "MEMBER must be forbidden from %s %s", tc.method, tc.path)
	}
}

func TestPantomathHandlers_RouteThroughBYOCTunnelWithMintedJWT(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	logger := logrus.NewEntry(logrus.New())

	saasCalled := false
	saasSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saasCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer saasSrv.Close()

	router := &stubDataPlaneRouter{
		enabled: true,
		resp:    &dataplane.ProxiedResponse{Status: http.StatusAccepted, Body: []byte(`{"queued":true}`)},
	}
	h := &suite.Handlers{
		Products: products.NewRegistry(map[string]products.Endpoint{
			"pantomath": {URL: saasSrv.URL, InternalKey: "saas-internal-secret-must-not-leak"},
		}, ""),
		DataPlaneRouter: router,
		BYOCTokenMinter: func(_ context.Context, teamID uint) (string, error) {
			assert.Equal(t, uint(42), teamID)
			return "rs256-byoc-pantomath-jwt", nil
		},
		Logger: logger,
	}

	// 1. PostCreatePantomathProduct
	createBody, _ := json.Marshal(map[string]interface{}{
		"product": "payments-core",
		"repos":   []string{"https://github.com/acme/payments"},
	})
	req1 := httptest.NewRequest(http.MethodPost, "/v1/teams/42/pantomath/products", bytes.NewReader(createBody))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	c1 := e.NewContext(req1, rec1)
	c1.SetParamNames("teamId")
	c1.SetParamValues("42")
	require.NoError(t, h.PostCreatePantomathProduct(handlers.AuthenticatedContext{Context: c1, Log: logger, UserID: 1}))
	assert.Equal(t, http.StatusAccepted, rec1.Code)
	assert.Equal(t, http.MethodPost, router.lastMethod)
	assert.Equal(t, "/v1/products", router.lastPath)
	assert.Equal(t, "tenant=team_42", router.lastQuery)
	assert.Equal(t, "Bearer rs256-byoc-pantomath-jwt", router.lastHeaders.Get("Authorization"))
	assert.False(t, saasCalled)

	// 2. PostSyncPantomathProduct
	router.resp = &dataplane.ProxiedResponse{Status: http.StatusOK, Body: []byte(`{"syncing":true}`)}
	req2 := httptest.NewRequest(http.MethodPost, "/v1/teams/42/pantomath/products/payments_core/sync", strings.NewReader(`{}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	c2 := e.NewContext(req2, rec2)
	c2.SetParamNames("teamId", "product")
	c2.SetParamValues("42", "payments_core")
	require.NoError(t, h.PostSyncPantomathProduct(handlers.AuthenticatedContext{Context: c2, Log: logger, UserID: 1}))
	assert.Equal(t, http.StatusOK, rec2.Code)
	assert.Equal(t, "/v1/products/payments_core/sync", router.lastPath)
	assert.Equal(t, "Bearer rs256-byoc-pantomath-jwt", router.lastHeaders.Get("Authorization"))
	assert.False(t, saasCalled)

	// 3. DeletePantomathProductRepo
	req3 := httptest.NewRequest(http.MethodDelete, "/v1/teams/42/pantomath/products/payments_core/repos", strings.NewReader(`{"repo":"acme/payments"}`))
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	c3 := e.NewContext(req3, rec3)
	c3.SetParamNames("teamId", "product")
	c3.SetParamValues("42", "payments_core")
	require.NoError(t, h.DeletePantomathProductRepo(handlers.AuthenticatedContext{Context: c3, Log: logger, UserID: 1}))
	assert.Equal(t, http.StatusOK, rec3.Code)
	assert.Equal(t, http.MethodDelete, router.lastMethod)
	assert.Equal(t, "/v1/products/payments_core/repos", router.lastPath)
	assert.Equal(t, "Bearer rs256-byoc-pantomath-jwt", router.lastHeaders.Get("Authorization"))
	assert.False(t, saasCalled)
}

func TestInternalQuotaStateRejectsMissingTenant(t *testing.T) {
	e := echo.New()
	h := &suite.Handlers{InternalAgentKey: "internal-secret"}
	for _, q := range []string{"", "?tenant=", "?tenant=team_x", "?tenant=team_0"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/internal/quota-state"+q, nil)
		req.Header.Set("Authorization", "Bearer internal-secret")
		rec := httptest.NewRecorder()
		err := h.GetInternalQuotaState(e.NewContext(req, rec))
		he, ok := err.(*echo.HTTPError)
		if !ok || he.Code != http.StatusBadRequest {
			t.Fatalf("query %q: expected 400, got %v", q, err)
		}
	}
}

func TestInternalAuthAcceptsAnyProductKey(t *testing.T) {
	e := echo.New()
	h := &suite.Handlers{
		InternalAgentKey: "legacy-shared",
		Products: products.NewRegistry(map[string]products.Endpoint{
			"traces": {URL: "http://traces", InternalKey: "traces-own-key"},
		}, ""),
	}
	for key, want := range map[string]int{"traces-own-key": http.StatusBadRequest, "legacy-shared": http.StatusBadRequest, "wrong": http.StatusUnauthorized} {
		req := httptest.NewRequest(http.MethodGet, "/v1/internal/quota-state", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		err := h.GetInternalQuotaState(e.NewContext(req, httptest.NewRecorder()))
		he, ok := err.(*echo.HTTPError)
		if !ok || he.Code != want {
			t.Fatalf("key %q: expected %d, got %v", key, want, err)
		}
	}
}

func TestAgentRoutesForwardToAgentsProduct(t *testing.T) {
	var gotPath, gotAuth, gotTenant, gotUser, gotQuery string
	agents := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotTenant, gotUser, gotQuery = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Opsway-Tenant-ID"), r.Header.Get("X-Opsway-User-Id"), r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"forwarded":true}`))
	}))
	defer agents.Close()

	h := &suite.Handlers{Products: products.NewRegistry(map[string]products.Endpoint{
		"managed_agent": {URL: agents.URL, InternalKey: "agents-key"},
	}, "")}
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/v1/teams/9/investigations?limit=5", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("teamId")
	c.SetParamValues("9")

	if err := h.ForwardTeamToAgents(hs.AuthenticatedContext{Context: c, UserID: 3}); err != nil {
		t.Fatal(err)
	}
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.JSONEq(t, `{"forwarded":true}`, rec.Body.String())
	assert.Equal(t, "/v1/teams/9/investigations", gotPath)
	assert.Equal(t, "limit=5", gotQuery)
	assert.Equal(t, "Bearer agents-key", gotAuth)
	assert.Equal(t, "team_9", gotTenant)
	assert.Equal(t, "3", gotUser)
}
