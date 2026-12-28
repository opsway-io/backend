package controllers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest/controllers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	teamMocks "github.com/opsway-io/backend/internal/team/mocks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

type stubAuthService struct {
	auth.Service
}

func (s *stubAuthService) Verify(_ context.Context, _ string) (bool, *auth.AccessClaims, error) {
	return true, &auth.AccessClaims{
		RegisteredClaims: jwt.RegisteredClaims{Subject: "3"},
	}, nil
}

func TestRegister_TeamRootRoutesNotOverwrittenByNotFoundHandler(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	logger := logrus.NewEntry(logrus.New())

	role := entities.TeamRoleOwner
	teamSvc := new(teamMocks.Service)
	teamSvc.On("GetUserRole", mock.Anything, uint(1), uint(3)).Return(&role, nil)
	teamSvc.On("GetByID", mock.Anything, uint(1)).Return(&entities.Team{
		ID:          1,
		Name:        "acme",
		PaymentPlan: entities.PaymentPlanPro,
	}, nil)

	controllers.Register(
		e,
		logger,
		nil,
		nil,
		nil,
		&stubAuthService{},
		nil,
		teamSvc,
		nil,
		nil,
		nil,
		nil,
		nil,
		products.NewRegistry(nil, ""),
		false,
		"", controllers.Delivery{},
	)

	expected := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/teams/:teamId"},
		{http.MethodPut, "/v1/teams/:teamId"},
		{http.MethodDelete, "/v1/teams/:teamId"},
		{http.MethodGet, "/v1/teams/:teamId/audit-logs"},
		{http.MethodGet, "/v1/teams/:teamId/users"},
		{http.MethodGet, "/v1/teams/:teamId/data-planes"},
		{http.MethodGet, "/v1/teams/:teamId/entitlements"},
		{http.MethodGet, "/v1/teams/:teamId/usage"},
		{http.MethodGet, "/v1/teams/:teamId/apikeys"},
		{http.MethodGet, "/v1/teams/:teamId/api-keys"},
	}

	routesByKey := make(map[string]string, len(e.Routes()))
	for _, r := range e.Routes() {
		routesByKey[r.Method+" "+r.Path] = r.Name
	}

	for _, exp := range expected {
		key := exp.method + " " + exp.path
		handlerName, found := routesByKey[key]
		assert.True(t, found, "expected route %s to be registered", key)
		assert.NotContains(t, handlerName, "NotFoundHandler", "route %s must not be overwritten by Echo NotFoundHandler", key)
	}

	// End-to-end dispatch check to verify Echo routes GET /v1/teams/1 to GetTeam (200 OK, not 404).
	req := httptest.NewRequest(http.MethodGet, "/v1/teams/1", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"name":"acme"`)
}

func TestAuditLogs_RequiresOwnerOrAdminRole(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	logger := logrus.NewEntry(logrus.New())

	memberRole := entities.TeamRoleMember
	teamSvc := new(teamMocks.Service)
	teamSvc.On("GetUserRole", mock.Anything, uint(1), uint(3)).Return(&memberRole, nil)

	controllers.Register(
		e,
		logger,
		nil,
		nil,
		nil,
		&stubAuthService{},
		nil,
		teamSvc,
		nil,
		nil,
		nil,
		nil,
		nil,
		products.NewRegistry(nil, ""),
		false,
		"", controllers.Delivery{},
	)

	req := httptest.NewRequest(http.MethodGet, "/v1/teams/1/audit-logs", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestPlatformCatalogIsPublic(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	controllers.Register(e, logrus.NewEntry(logrus.New()), nil, nil, nil, &stubAuthService{}, nil, nil, nil, nil, nil, nil, nil, products.NewRegistry(nil, ""), false, "", controllers.Delivery{})

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/platform/catalog", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"slug":"log_search"`)
	assert.Contains(t, rec.Body.String(), `"suites"`)
	assert.NotContains(t, rec.Body.String(), "UnprefixedUpstreamTools", "internal fields stay out of the API")
}
