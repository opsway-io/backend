package webhooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	teamMocks "github.com/opsway-io/backend/internal/team/mocks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v81"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type testStripeBillingService struct {
	billing.Service
	eventToReturn stripe.Event
}

func (s *testStripeBillingService) ConstructEvent(_ []byte, _ string) (stripe.Event, error) {
	return s.eventToReturn, nil
}

func TestStripeWebhook_FailedProcessingAllowsRetryAndDeduplicatesAfterSuccess(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&entities.Team{}, &entities.TeamEntitlement{}, &entities.TeamSubscription{}, &entities.StripeWebhookEvent{}))

	realBilling := billing.NewService(billing.Config{Domain: "https://my.opsway.eu"}, db)

	subPayload, err := json.Marshal(stripe.Subscription{
		ID:       "sub_retry_1",
		Status:   stripe.SubscriptionStatusActive,
		Customer: &stripe.Customer{ID: "cus_retry_1"},
	})
	require.NoError(t, err)

	evt := stripe.Event{
		ID:   "evt_transient_fail_1",
		Type: "customer.subscription.updated",
		Data: &stripe.EventData{Raw: subPayload},
	}

	billSvc := &testStripeBillingService{
		Service:       realBilling,
		eventToReturn: evt,
	}

	teamSvc := new(teamMocks.Service)
	// First delivery: transient DB failure looking up team -> 500
	teamSvc.On("GetByStripeID", mock.Anything, "cus_retry_1").Return((*entities.Team)(nil), errors.New("transient db error")).Once()

	teamEntity := &entities.Team{ID: 15, Name: "retry-team", PaymentPlan: entities.PaymentPlanFree}
	// Second delivery (Stripe retry): succeeds -> 200
	teamSvc.On("GetByStripeID", mock.Anything, "cus_retry_1").Return(teamEntity, nil).Once()
	teamSvc.On("UpdateTeam", mock.Anything, teamEntity).Return(nil).Once()

	h := &Handlers{
		BillingService: billSvc,
		TeamService:    teamSvc,
	}

	e := echo.New()
	logger := logrus.NewEntry(logrus.New())

	dispatch := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/stripe", bytes.NewReader([]byte(`{}`)))
		rec := httptest.NewRecorder()
		c := e.NewContext(req, rec)
		err := h.handleWebhook(hs.StripeContext{
			Context:   c,
			Log:       logger,
			Signature: "t=1,v1=sig",
		})
		require.NoError(t, err)
		return rec
	}

	// 1. First attempt fails with 500 -> dedup record must be released
	rec1 := dispatch()
	assert.Equal(t, http.StatusInternalServerError, rec1.Code)

	var count int64
	require.NoError(t, db.Model(&entities.StripeWebhookEvent{}).Where("event_id = ?", evt.ID).Count(&count).Error)
	assert.Equal(t, int64(0), count, "failed webhook event must not remain recorded in stripe_webhook_events")

	// 2. Retry succeeds with 200 -> dedup record persisted
	rec2 := dispatch()
	assert.Equal(t, http.StatusOK, rec2.Code)

	require.NoError(t, db.Model(&entities.StripeWebhookEvent{}).Where("event_id = ?", evt.ID).Count(&count).Error)
	assert.Equal(t, int64(1), count, "succeeded webhook event must be recorded")

	// 3. Third delivery (duplicate after success) -> ignored with 200 OK without calling TeamService again
	rec3 := dispatch()
	assert.Equal(t, http.StatusOK, rec3.Code)
	teamSvc.AssertExpectations(t)
}
