package apikeys_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/rest/controllers/apikeys"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/team/mocks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

type keyAuthService struct {
	stubAPIKeyService
	byPlaintext map[string]*entities.APIKey
	created     bool
}

func (s *keyAuthService) GetByPlaintext(ctx context.Context, plaintextKey string) (*entities.APIKey, error) {
	if k, ok := s.byPlaintext[plaintextKey]; ok {
		return k, nil
	}
	return nil, errors.New("not found")
}

func (s *keyAuthService) CreateWithOptions(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time) (string, error) {
	s.created = true
	return "opsway_new", nil
}

func newKeyAuthServer(t *testing.T, svc *keyAuthService) (*echo.Echo, *bool) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	sessionCalled := false
	session := func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			sessionCalled = true
			return echo.ErrUnauthorized
		}
	}
	apikeys.RegisterWithKeyAuth(
		e.Group("/v1"),
		[]echo.MiddlewareFunc{session},
		nil,
		logrus.NewEntry(logrus.New()),
		mocks.NewService(t),
		svc,
	)
	return e, &sessionCalled
}

func doReq(e *echo.Echo, method, path, auth string) int {
	req := httptest.NewRequest(method, path, strings.NewReader(`{"name":"ci","scopes":["ingest"]}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec.Code
}

func TestKeyAuthAdminKeyManagesOwnTeamKeys(t *testing.T) {
	svc := &keyAuthService{byPlaintext: map[string]*entities.APIKey{
		"opsway_admin": {ID: 1, TeamID: 7, Scopes: []string{"admin"}},
		"opsway_read":  {ID: 2, TeamID: 7, Scopes: []string{"read", "all"}},
	}}
	e, sessionCalled := newKeyAuthServer(t, svc)

	assert.Equal(t, http.StatusOK, doReq(e, http.MethodGet, "/v1/teams/7/api-keys", "Bearer opsway_admin"))
	assert.Equal(t, http.StatusCreated, doReq(e, http.MethodPost, "/v1/teams/7/api-keys", "Bearer opsway_admin"))
	assert.True(t, svc.created)
	assert.Equal(t, http.StatusOK, doReq(e, http.MethodDelete, "/v1/teams/7/apikeys/2", "Bearer opsway_admin"))
	assert.False(t, *sessionCalled, "key requests must not fall through to session auth")

	// Wrong team, missing admin scope, unknown key.
	assert.Equal(t, http.StatusForbidden, doReq(e, http.MethodGet, "/v1/teams/8/api-keys", "Bearer opsway_admin"))
	assert.Equal(t, http.StatusForbidden, doReq(e, http.MethodPost, "/v1/teams/7/api-keys", "Bearer opsway_read"))
	assert.Equal(t, http.StatusUnauthorized, doReq(e, http.MethodGet, "/v1/teams/7/api-keys", "Bearer opsway_nope"))
}

func TestKeyAuthOtherRequestsUseSession(t *testing.T) {
	svc := &keyAuthService{byPlaintext: map[string]*entities.APIKey{}}
	e, sessionCalled := newKeyAuthServer(t, svc)

	assert.Equal(t, http.StatusUnauthorized, doReq(e, http.MethodGet, "/v1/teams/7/api-keys", "Bearer eyJhbGciOi.jwt"))
	assert.True(t, *sessionCalled)
}
