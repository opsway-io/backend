package teams_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/rest/controllers/suite"
	"github.com/opsway-io/backend/internal/rest/controllers/teams"
	"github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	teamMocks "github.com/opsway-io/backend/internal/team/mocks"
	userMocks "github.com/opsway-io/backend/internal/user/mocks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

func TestTeamsAndSuiteRouteRegistration(t *testing.T) {
	e := echo.New()
	authRoot := e.Group("/v1")
	logger := logrus.NewEntry(logrus.New())

	teamSvc := new(teamMocks.Service)
	userSvc := &mockUserService{Service: new(userMocks.Service)}

	noopProductGuard := func(entities.ProductSlug) func(echo.HandlerFunc) echo.HandlerFunc {
		return func(next echo.HandlerFunc) echo.HandlerFunc { return next }
	}
	teamsGroup := teams.Register(authRoot, logger, teamSvc, userSvc, nil, nil)
	suite.Register(authRoot, teamsGroup, logger, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "", "", noopProductGuard)

	routes := e.Routes()

	var getTeamRouteFound bool
	var getEntitlementsRouteFound bool
	var getUsageRouteFound bool
	for _, r := range routes {
		if r.Method == http.MethodGet && r.Path == "/v1/teams/:teamId" {
			// Ensure it is not NotFoundHandler
			assert.NotContains(t, r.Name, "NotFoundHandler")
			getTeamRouteFound = true
		}
		if r.Method == http.MethodGet && r.Path == "/v1/teams/:teamId/entitlements" {
			getEntitlementsRouteFound = true
		}
		if r.Method == http.MethodGet && r.Path == "/v1/teams/:teamId/usage" {
			getUsageRouteFound = true
		}
	}

	assert.True(t, getTeamRouteFound, "GET /v1/teams/:teamId route should be registered and not overwritten by NotFoundHandler")
	assert.True(t, getEntitlementsRouteFound, "GET /v1/teams/:teamId/entitlements route should be registered")
	assert.True(t, getUsageRouteFound, "GET /v1/teams/:teamId/usage route should be registered")
}

type fakeLifecyclePublisher struct {
	deletedTeams []uint
}

func (f *fakeLifecyclePublisher) Publish(ctx context.Context, evt hubcontrol.LifecycleEvent) error {
	return nil
}
func (f *fakeLifecyclePublisher) PublishTeamDeleted(ctx context.Context, teamID uint) error {
	f.deletedTeams = append(f.deletedTeams, teamID)
	return nil
}
func (f *fakeLifecyclePublisher) PublishUserDeleted(ctx context.Context, userID uint) error {
	return nil
}
func (f *fakeLifecyclePublisher) PublishEntitlementChanged(ctx context.Context, teamID uint, product string, tier string, enabled bool) error {
	return nil
}
func (f *fakeLifecyclePublisher) PublishAPIKeyRevoked(ctx context.Context, teamID uint, keyPrefix string) error {
	return nil
}

func TestDeleteTeam_PublishesLifecycleEvent(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	logger := logrus.NewEntry(logrus.New())

	teamSvc := new(teamMocks.Service)
	teamSvc.On("Delete", mock.Anything, uint(42)).Return(nil)

	pub := &fakeLifecyclePublisher{}
	h := &teams.Handlers{
		TeamService:        teamSvc,
		LifecyclePublisher: pub,
	}

	req := httptest.NewRequest(http.MethodDelete, "/v1/teams/42", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("teamId")
	c.SetParamValues("42")

	err := h.DeleteTeam(handlers.AuthenticatedContext{
		Context: c,
		Log:     logger,
		UserID:  1,
	})
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, []uint{42}, pub.deletedTeams)
}
