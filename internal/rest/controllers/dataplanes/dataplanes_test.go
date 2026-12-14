package dataplanes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/rest/controllers/dataplanes"
	"github.com/opsway-io/backend/internal/rest/handlers"
	teamMocks "github.com/opsway-io/backend/internal/team/mocks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type stubBillingService struct {
	billing.Service
	enterprise bool
}

func (s *stubBillingService) HasEnterprisePlatform(_ context.Context, _ uint) bool {
	return s.enterprise
}

type stubDataPlaneService struct {
	rotateCalled bool
	lastHeaders  http.Header
	proxyResp    *dataplane.ProxiedResponse
}

func (s *stubDataPlaneService) ListForTeam(_ context.Context, _ uint) ([]dataplane.DataPlaneView, error) {
	return nil, nil
}
func (s *stubDataPlaneService) GetForTeamProduct(_ context.Context, _ uint, _ entities.ProductSlug) (*dataplane.DataPlaneView, error) {
	return nil, nil
}
func (s *stubDataPlaneService) Configure(_ context.Context, _ uint, _ entities.ProductSlug, _ dataplane.ConfigureInput) (*dataplane.ConfigureResult, error) {
	return &dataplane.ConfigureResult{}, nil
}
func (s *stubDataPlaneService) RotateToken(_ context.Context, teamID uint, product entities.ProductSlug) (*dataplane.ConfigureResult, error) {
	s.rotateCalled = true
	return &dataplane.ConfigureResult{
		DataPlane:  dataplane.DataPlaneView{TeamID: teamID, Product: product, Mode: entities.DataPlaneModeBYOCTunnel},
		RelayToken: "opsway_dp_rotated",
	}, nil
}
func (s *stubDataPlaneService) DeleteAllForTeam(_ context.Context, _ uint) error { return nil }
func (s *stubDataPlaneService) Delete(_ context.Context, _ uint, _ entities.ProductSlug) error {
	return nil
}
func (s *stubDataPlaneService) AuthenticateRelayToken(_ context.Context, _ string) (*entities.TeamDataPlane, error) {
	return nil, nil
}
func (s *stubDataPlaneService) ServeTunnel(_ uint, _ entities.ProductSlug, _ *websocket.Conn, _ dataplane.HelloFrame) {
}
func (s *stubDataPlaneService) IsBYOCEnabled(_ context.Context, _ uint, _ entities.ProductSlug) (bool, error) {
	return true, nil
}
func (s *stubDataPlaneService) ProxyHTTP(_ context.Context, _ uint, _ entities.ProductSlug, _, _, _ string, headers http.Header, _ []byte) (*dataplane.ProxiedResponse, error) {
	s.lastHeaders = headers.Clone()
	if s.proxyResp != nil {
		return s.proxyResp, nil
	}
	return &dataplane.ProxiedResponse{Status: http.StatusOK, Body: []byte(`{"ok":true}`)}, nil
}
func (s *stubDataPlaneService) Broker() *dataplane.Broker { return nil }

func TestPostRotateDataPlaneToken_EnforcesEnterprisePlatformGate(t *testing.T) {
	e := echo.New()
	logger := logrus.NewEntry(logrus.New())

	dpSvc := &stubDataPlaneService{}
	billSvc := &stubBillingService{enterprise: false}
	h := &dataplanes.Handlers{
		DataPlaneService: dpSvc,
		BillingService:   billSvc,
		Logger:           logger,
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/teams/5/data-planes/log_search/rotate-token", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("teamId", "product")
	c.SetParamValues("5", "log_search")

	err := h.PostRotateDataPlaneToken(handlers.AuthenticatedContext{
		Context: c,
		Log:     logger,
		UserID:  9,
	})
	require.Error(t, err)
	httpErr, ok := err.(*echo.HTTPError)
	require.True(t, ok)
	assert.Equal(t, http.StatusPaymentRequired, httpErr.Code)
	assert.False(t, dpSvc.rotateCalled, "RotateToken must not be invoked without Enterprise Platform")

	// With Enterprise Platform enabled, rotation succeeds.
	billSvc.enterprise = true
	rec2 := httptest.NewRecorder()
	c2 := e.NewContext(req, rec2)
	c2.SetParamNames("teamId", "product")
	c2.SetParamValues("5", "log_search")
	err = h.PostRotateDataPlaneToken(handlers.AuthenticatedContext{
		Context: c2,
		Log:     logger,
		UserID:  9,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec2.Code)
	assert.True(t, dpSvc.rotateCalled)
}

func TestProxyToDataPlane_MintsRS256JWTForCookieAuthenticatedRequests(t *testing.T) {
	e := echo.New()
	logger := logrus.NewEntry(logrus.New())
	authSvc := auth.NewService(auth.Config{Issuer: "https://api.opsway.eu"}, nil)
	dpSvc := &stubDataPlaneService{}

	teamSvc := new(teamMocks.Service)
	teamSvc.On("GetByID", mock.Anything, uint(7)).Return(&entities.Team{
		ID:          7,
		Name:        "acme",
		PaymentPlan: entities.PaymentPlanEnterprise,
	}, nil)

	h := &dataplanes.Handlers{
		DataPlaneService:      dpSvc,
		TeamService:           teamSvc,
		AuthenticationService: authSvc,
		Logger:                logger,
	}

	role := entities.TeamRoleAdmin
	// Cookie-authenticated browser request: NO Authorization header
	req := httptest.NewRequest(http.MethodGet, "/v1/teams/7/data-planes/log_search/proxy/v1/logs", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("teamId", "product", "*")
	c.SetParamValues("7", "log_search", "v1/logs")

	err := h.ProxyToDataPlane(handlers.AuthenticatedContext{
		Context:  c,
		Log:      logger,
		UserID:   42,
		TeamRole: &role,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)

	authHdr := dpSvc.lastHeaders.Get("Authorization")
	require.True(t, strings.HasPrefix(authHdr, "Bearer "), "expected Bearer JWT on proxied request, got %q", authHdr)
	tokenStr := strings.TrimPrefix(authHdr, "Bearer ")

	claims, verifyErr := authSvc.VerifyProductSessionToken(context.Background(), tokenStr)
	require.NoError(t, verifyErr)
	assert.Equal(t, uint(42), claims.UserID)
	assert.Equal(t, uint(7), claims.TeamID)
	assert.Equal(t, "team_7", claims.TenantID)
	assert.Equal(t, "ADMIN", claims.Role)
	assert.Equal(t, "ENTERPRISE", claims.Plan)
}
