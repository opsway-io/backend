package webhooks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/investigation"
	"github.com/opsway-io/backend/internal/rest/controllers/webhooks"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubInvestigationService struct {
	events   []investigation.AgentEventRequest
	triggers []investigation.TriggerRequest
}

func (s *stubInvestigationService) GetEntitlements(ctx context.Context, teamID uint) ([]entities.TeamEntitlement, error) {
	return nil, nil
}
func (s *stubInvestigationService) UpdateEntitlement(ctx context.Context, teamID uint, product entities.ProductSlug, tier entities.EntitlementTier, enabled bool) (*entities.TeamEntitlement, error) {
	return nil, nil
}
func (s *stubInvestigationService) ListServiceCatalog(ctx context.Context, teamID uint) ([]entities.ServiceCatalogItem, error) {
	return nil, nil
}
func (s *stubInvestigationService) UpsertServiceCatalogItem(ctx context.Context, item *entities.ServiceCatalogItem) (*entities.ServiceCatalogItem, error) {
	return nil, nil
}
func (s *stubInvestigationService) DeleteServiceCatalogItem(ctx context.Context, teamID uint, itemID uint) error {
	return nil
}
func (s *stubInvestigationService) SetEventService(eventService event.Service) {}
func (s *stubInvestigationService) StartScheduler(ctx context.Context)         {}
func (s *stubInvestigationService) EvaluateScheduledTriggers(ctx context.Context, now time.Time) int {
	return 0
}
func (s *stubInvestigationService) GetAgentConfig(ctx context.Context, teamID uint) (*entities.AgentConfig, error) {
	return nil, nil
}
func (s *stubInvestigationService) UpdateAgentConfig(ctx context.Context, teamID uint, cfg *entities.AgentConfig) (*entities.AgentConfig, error) {
	return nil, nil
}
func (s *stubInvestigationService) SendTestActionNotification(ctx context.Context, teamID uint, channels []string) ([]string, error) {
	return nil, nil
}
func (s *stubInvestigationService) ListTriggerRules(ctx context.Context, teamID uint) ([]entities.AgentTriggerRule, error) {
	return nil, nil
}
func (s *stubInvestigationService) ListActiveTriggerRulesByProduct(ctx context.Context, product entities.ProductSlug) ([]entities.AgentTriggerRule, error) {
	return nil, nil
}
func (s *stubInvestigationService) CreateTriggerRule(ctx context.Context, rule *entities.AgentTriggerRule) (*entities.AgentTriggerRule, error) {
	return nil, nil
}
func (s *stubInvestigationService) UpdateTriggerRule(ctx context.Context, teamID uint, ruleID uint, incoming *entities.AgentTriggerRule) (*entities.AgentTriggerRule, error) {
	return nil, nil
}
func (s *stubInvestigationService) DeleteTriggerRule(ctx context.Context, teamID uint, ruleID uint) error {
	return nil
}
func (s *stubInvestigationService) ListInvestigationsByTeam(ctx context.Context, teamID uint, limit int) ([]entities.IncidentInvestigation, error) {
	return nil, nil
}
func (s *stubInvestigationService) GetInvestigationsByIncident(ctx context.Context, teamID uint, incidentID uint) ([]entities.IncidentInvestigation, error) {
	return nil, nil
}
func (s *stubInvestigationService) TriggerInvestigation(ctx context.Context, req investigation.TriggerRequest) (*entities.IncidentInvestigation, error) {
	s.triggers = append(s.triggers, req)
	return &entities.IncidentInvestigation{UUID: "inv_slack_test"}, nil
}
func (s *stubInvestigationService) TriggerFromEvent(ctx context.Context, req investigation.AgentEventRequest) (*entities.IncidentInvestigation, error) {
	s.events = append(s.events, req)
	return &entities.IncidentInvestigation{UUID: "inv_webhook_test", TriggerType: req.TriggerType, ServiceName: req.ServiceName}, nil
}
func (s *stubInvestigationService) HandleByoaCallback(ctx context.Context, teamID uint, incidentID uint, invUUID string, payload investigation.ByoaCallbackPayload) (*entities.IncidentInvestigation, error) {
	return nil, nil
}
func (s *stubInvestigationService) ApproveRemediationAction(ctx context.Context, teamID uint, investigationID uint, actionID uint, userID *uint) (*entities.IncidentInvestigation, error) {
	return nil, nil
}
func (s *stubInvestigationService) RejectRemediationAction(ctx context.Context, teamID uint, investigationID uint, actionID uint) (*entities.IncidentInvestigation, error) {
	return nil, nil
}

func TestNativeAgentWebhooks(t *testing.T) {
	e := echo.New()
	teamSvc := &mockTeamService{}
	incSvc := &mockIncidentService{}
	invSvc := &stubInvestigationService{}
	logger := logrus.NewEntry(logrus.StandardLogger())

	wh := webhooks.Register(e.Group("/v1"), logger, nil, teamSvc, incSvc, nil)
	wh.InvestigationService = invSvc

	t.Run("GitHubWorkflowFailure", func(t *testing.T) {
		body, _ := json.Marshal(map[string]interface{}{
			"action": "completed",
			"repository": map[string]interface{}{
				"name":      "checkout-api",
				"full_name": "opsway-io/checkout-api",
			},
			"workflow_run": map[string]interface{}{
				"name":        "Build & Deploy",
				"conclusion":  "failure",
				"head_branch": "main",
				"head_sha":    "abc1234",
				"html_url":    "https://github.com/opsway-io/checkout-api/actions/runs/1",
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github/1", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Event", "workflow_run")
		rec := httptest.NewRecorder()

		e.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusCreated, rec.Code)
		require.Len(t, invSvc.events, 1)
		assert.Equal(t, "webhook.github_deployment", invSvc.events[0].TriggerType)
		assert.Equal(t, "checkout-api", invSvc.events[0].ServiceName)
	})

	t.Run("SentryIssueAlert", func(t *testing.T) {
		body, _ := json.Marshal(map[string]interface{}{
			"action": "triggered",
			"data": map[string]interface{}{
				"issue": map[string]interface{}{
					"title":   "ZeroDivisionError in invoice calc",
					"culprit": "billing/calc.py",
					"level":   "error",
					"project": map[string]interface{}{"slug": "billing-worker"},
				},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/sentry/1", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		e.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusCreated, rec.Code)
		require.Len(t, invSvc.events, 2)
		assert.Equal(t, "webhook.sentry_issue", invSvc.events[1].TriggerType)
		assert.Equal(t, "billing-worker", invSvc.events[1].ServiceName)
	})

	t.Run("FluxGitOpsAlert", func(t *testing.T) {
		body, _ := json.Marshal(map[string]interface{}{
			"involvedObject": map[string]interface{}{
				"kind":      "Kustomization",
				"name":      "backend-apps",
				"namespace": "flux-system",
			},
			"severity": "error",
			"reason":   "ReconciliationFailed",
			"message":  "kustomize build failed",
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/flux/1", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		e.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusCreated, rec.Code)
		require.Len(t, invSvc.events, 3)
		assert.Equal(t, "webhook.gitops_sync", invSvc.events[2].TriggerType)
		assert.Equal(t, "backend-apps", invSvc.events[2].ServiceName)
	})
}
