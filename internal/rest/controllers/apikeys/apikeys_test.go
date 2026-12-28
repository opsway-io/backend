package apikeys_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/rest/controllers/apikeys"
	"github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

type stubAPIKeyService struct {
	keys    []entities.APIKey
	deleted bool
}

func (s *stubAPIKeyService) Create(ctx context.Context, teamID uint, name string) (string, error) {
	return "", nil
}
func (s *stubAPIKeyService) CreateWithOptions(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time) (string, error) {
	return "", nil
}
func (s *stubAPIKeyService) CreateWithMetadata(ctx context.Context, teamID uint, name string, scopes []string, expiresAt *time.Time, appID string, allowedOrigins []string) (string, error) {
	return "opsway_pub_testkey", nil
}
func (s *stubAPIKeyService) GetByTeamID(ctx context.Context, teamID uint) (*[]entities.APIKey, error) {
	return &s.keys, nil
}
func (s *stubAPIKeyService) GetByPlaintext(ctx context.Context, plaintextKey string) (*entities.APIKey, error) {
	return nil, nil
}
func (s *stubAPIKeyService) Delete(ctx context.Context, teamID, keyID uint) error {
	s.deleted = true
	return nil
}

type fakeAPIKeyLifecyclePublisher struct {
	revokedTeamID uint
	revokedPrefix string
	calls         int
}

func (f *fakeAPIKeyLifecyclePublisher) Publish(ctx context.Context, evt hubcontrol.LifecycleEvent) error {
	return nil
}
func (f *fakeAPIKeyLifecyclePublisher) PublishTeamDeleted(ctx context.Context, teamID uint) error {
	return nil
}
func (f *fakeAPIKeyLifecyclePublisher) PublishUserDeleted(ctx context.Context, userID uint) error {
	return nil
}
func (f *fakeAPIKeyLifecyclePublisher) PublishEntitlementChanged(ctx context.Context, teamID uint, product string, tier string, enabled bool) error {
	return nil
}
func (f *fakeAPIKeyLifecyclePublisher) PublishAPIKeyRevoked(ctx context.Context, teamID uint, keyPrefix string) error {
	f.calls++
	f.revokedTeamID = teamID
	f.revokedPrefix = keyPrefix
	return nil
}

func TestDeleteApiKey_PublishesLifecycleEventWithTrimmedPrefix(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	logger := logrus.NewEntry(logrus.New())

	keySvc := &stubAPIKeyService{
		keys: []entities.APIKey{
			{ID: 19, TeamID: 5, Prefix: "opsway_abcdef…"},
		},
	}
	pub := &fakeAPIKeyLifecyclePublisher{}
	h := &apikeys.Handlers{
		ApiKeyService:      keySvc,
		LifecyclePublisher: pub,
	}

	req := httptest.NewRequest(http.MethodDelete, "/v1/teams/5/api-keys/19", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("teamId", "keyId")
	c.SetParamValues("5", "19")

	err := h.DeleteApiKey(handlers.AuthenticatedContext{
		Context: c,
		Log:     logger,
		UserID:  1,
	})
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.True(t, keySvc.deleted)
	assert.Equal(t, 1, pub.calls)
	assert.Equal(t, uint(5), pub.revokedTeamID)
	assert.Equal(t, "opsway_abcdef", pub.revokedPrefix)
}
