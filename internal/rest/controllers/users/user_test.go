package users_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/rest/controllers/users"
	"github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	userMocks "github.com/opsway-io/backend/internal/user/mocks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

type stubUserService struct {
	*userMocks.Service
}

func (s *stubUserService) GetNotificationRules(ctx context.Context, userID uint) ([]entities.UserNotificationRule, error) {
	return nil, nil
}

func (s *stubUserService) SetNotificationRules(ctx context.Context, userID uint, rules []entities.UserNotificationRule) error {
	return nil
}

type fakeUserLifecyclePublisher struct {
	deletedUsers []uint
}

func (f *fakeUserLifecyclePublisher) Publish(ctx context.Context, evt hubcontrol.LifecycleEvent) error {
	return nil
}
func (f *fakeUserLifecyclePublisher) PublishTeamDeleted(ctx context.Context, teamID uint) error {
	return nil
}
func (f *fakeUserLifecyclePublisher) PublishUserDeleted(ctx context.Context, userID uint) error {
	f.deletedUsers = append(f.deletedUsers, userID)
	return nil
}
func (f *fakeUserLifecyclePublisher) PublishEntitlementChanged(ctx context.Context, teamID uint, product string, tier string, enabled bool) error {
	return nil
}
func (f *fakeUserLifecyclePublisher) PublishAPIKeyRevoked(ctx context.Context, teamID uint, keyPrefix string) error {
	return nil
}

func TestDeleteUser_PublishesLifecycleEvent(t *testing.T) {
	e := echo.New()
	e.Validator = helpers.NewValidator()
	logger := logrus.NewEntry(logrus.New())

	userSvc := &stubUserService{Service: new(userMocks.Service)}
	userSvc.On("Delete", mock.Anything, uint(77)).Return(nil)

	pub := &fakeUserLifecyclePublisher{}
	h := &users.Handlers{
		UserService:        userSvc,
		LifecyclePublisher: pub,
	}

	req := httptest.NewRequest(http.MethodDelete, "/v1/users/77", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("userId")
	c.SetParamValues("77")

	err := h.DeleteUser(handlers.AuthenticatedContext{
		Context: c,
		Log:     logger,
		UserID:  77,
	})
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, rec.Code)
	assert.Equal(t, []uint{77}, pub.deletedUsers)
}
