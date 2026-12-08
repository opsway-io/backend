package investigation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/event/events"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSynthesisResult_FencedJSON(t *testing.T) {
	raw := "```json\n" + `{
		"rootCauseSummary": "Upstream payment gateway returned HTTP 504 timeouts.",
		"detailedDiagnosis": "### Findings\n- Probe latency spiked to 10s",
		"confidenceScore": 0.88,
		"remediationActions": [
			{
				"title": "Restart payments worker",
				"description": "Clear wedged HTTP keep-alive pool",
				"actionType": "WEBHOOK_CALL",
				"targetService": "payments-api",
				"diffOrCommand": "POST https://hooks.internal/restart",
				"payloadJson": "{\"target_url\":\"https://hooks.internal/restart\"}"
			}
		]
	}` + "\n```"

	res := parseSynthesisResult(raw, "payments-api")
	assert.Equal(t, "Upstream payment gateway returned HTTP 504 timeouts.", res.RootCauseSummary)
	assert.InDelta(t, 0.88, res.ConfidenceScore, 0.001)
	require.Len(t, res.RemediationActions, 1)
	assert.Equal(t, "WEBHOOK_CALL", res.RemediationActions[0].ActionType)
}

func TestParseSynthesisResult_PlainTextFallback(t *testing.T) {
	res := parseSynthesisResult("DNS resolution failed for api.example.com across 2 regions.", "edge-proxy")
	assert.Contains(t, res.RootCauseSummary, "DNS resolution failed")
	assert.Equal(t, 0.65, res.ConfidenceScore)
}

func TestExtractCorrelatedLogs_RealLogSearchPayload(t *testing.T) {
	svc := &serviceImpl{logSearchPublicURL: "https://logs.opsway.eu"}
	payload := `{
		"logs": [
			{
				"id": "log-101",
				"timestamp": "2026-11-23T13:00:00Z",
				"service_name": "billing-worker",
				"log_level": "error",
				"message": "context deadline exceeded calling stripe.com",
				"labels": {"pod": "billing-worker-abc"}
			}
		]
	}`

	entries := svc.extractCorrelatedLogs(payload, "billing-worker")
	require.Len(t, entries, 1)
	assert.Equal(t, "log-101", entries[0].LogID)
	assert.Equal(t, "ERROR", entries[0].LogLevel)
	assert.Equal(t, "billing-worker", entries[0].ServiceName)
	assert.Contains(t, entries[0].Message, "context deadline exceeded")
	assert.Contains(t, entries[0].DeepLinkURL, "https://logs.opsway.eu/?query=")
}

func TestRunRemediationAction_ExecutesSignedWebhook(t *testing.T) {
	var receivedSig string
	var receivedBody map[string]interface{}

	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedSig = r.Header.Get("X-Opsway-Signature-256")
		_ = json.NewDecoder(r.Body).Decode(&receivedBody)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer webhookSrv.Close()

	secret := "top-secret-hmac"
	svc := &serviceImpl{httpClient: webhookSrv.Client()}
	incID := uint(99)
	inv := &entities.IncidentInvestigation{
		UUID:        "inv_test123",
		TeamID:      7,
		IncidentID:  &incID,
		ServiceName: "auth-service",
	}
	cfg := &entities.AgentConfig{
		ByoaWebhookSecret: &secret,
		RemediationPlaybooks: []entities.RemediationPlaybookConfig{
			{
				ID:        "pb_restart",
				Name:      "Restart Auth Service",
				TargetURL: webhookSrv.URL,
				Method:    "POST",
			},
		},
	}
	action := &entities.RemediationAction{
		Title:       "Restart Auth Service",
		ActionType:  "WEBHOOK_CALL",
		PayloadJSON: `{"playbook_id":"pb_restart"}`,
	}

	summary, err := svc.runRemediationAction(context.Background(), inv, action, cfg)
	require.NoError(t, err)
	assert.Contains(t, summary, "HTTP 202")
	assert.True(t, len(receivedSig) > 10 && receivedSig[:7] == "sha256=")
	assert.Equal(t, "auth-service", receivedBody["service"])
}

func TestExternalMCPDiscoveryAndCall(t *testing.T) {
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpcReq mcp.JSONRPCRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&rpcReq))
		w.Header().Set("Content-Type", "application/json")
		if rpcReq.Method == "tools/list" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"jsonrpc": "2.0",
				"id":      rpcReq.ID,
				"result": map[string]interface{}{
					"tools": []mcp.Tool{
						{Name: "get_pod_events", Description: "List K8s pod events"},
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      rpcReq.ID,
			"result": mcp.ToolCallResult{
				Content: []mcp.ContentItem{{Type: "text", Text: "OOMKilled on container api"}},
			},
		})
	}))
	defer extSrv.Close()

	svc := &serviceImpl{httpClient: extSrv.Client()}
	cfg := &entities.AgentConfig{
		ExternalMCPServers: []entities.ExternalMCPServerConfig{
			{Name: "k8s-ops", URL: extSrv.URL, Enabled: true},
		},
	}
	defs, routes := svc.buildAgentTools(context.Background(), 1, cfg)
	require.Len(t, defs, 1)
	assert.Equal(t, "ext.k8s_ops.get_pod_events", defs[0].Function.Name)

	res, err := svc.invokeAgentTool(context.Background(), 1, "ext.k8s_ops.get_pod_events", map[string]interface{}{"ns": "prod"}, routes)
	require.NoError(t, err)
	assert.Equal(t, "OOMKilled on container api", extractFirstText(res))
}

type recordingEventService struct {
	published []events.Event
}

func (r *recordingEventService) Publish(ev events.Event) error {
	r.published = append(r.published, ev)
	return nil
}

func (r *recordingEventService) Subscribe(ctx context.Context, topic string) (<-chan *message.Message, error) {
	return nil, nil
}

func (r *recordingEventService) Close() error { return nil }

func TestPublishActionRequiredNotification(t *testing.T) {
	evBus := &recordingEventService{}
	svc := &serviceImpl{
		eventService: evBus,
		logger:       logrus.NewEntry(logrus.New()),
	}

	rootCause := "Connection pool saturated"
	inv := &entities.IncidentInvestigation{
		ID:               55,
		UUID:             "inv-55",
		TeamID:           3,
		ServiceName:      "billing-api",
		Status:           entities.InvestigationStatusAwaitingApproval,
		RootCauseSummary: &rootCause,
	}
	actions := []entities.RemediationAction{
		{ID: 1, Title: "Restart billing-api", ActionType: "K8S_ROLLOUT_RESTART", Status: "PENDING_APPROVAL"},
		{ID: 2, Title: "Already done", ActionType: "CLI_COMMAND", Status: "EXECUTED"},
	}

	// Disabled config should not publish
	svc.publishActionRequiredNotification(context.Background(), inv, actions, &entities.AgentConfig{
		ActionNotificationEnabled:  false,
		ActionNotificationChannels: []string{"slack"},
	})
	assert.Empty(t, evBus.published)

	// Enabled config with channels should publish only pending actions
	svc.publishActionRequiredNotification(context.Background(), inv, actions, &entities.AgentConfig{
		ActionNotificationEnabled:  true,
		ActionNotificationChannels: []string{"email", "slack"},
	})
	require.Len(t, evBus.published, 1)
	emitted, ok := evBus.published[0].(events.AgentActionRequiredEvent)
	require.True(t, ok)
	assert.Equal(t, uint(55), emitted.InvestigationID)
	assert.Equal(t, []string{"email", "slack"}, emitted.Channels)
	require.Len(t, emitted.Actions, 1)
	assert.Equal(t, "Restart billing-api", emitted.Actions[0].Title)
}

func TestSanitizeRemediationProposal_RejectsHallucinatedProseDiff(t *testing.T) {
	// Exact hallucinated proposal from Investigation #749
	bogus := agentRemediationProposal{
		Title:         "Review and Optimize Schema Definition",
		Description:   "The schema definition in schema.rs needs to be optimized to handle high error counts.",
		ActionType:    "GITHUB_PR",
		TargetService: "milvus",
		DiffOrCommand: "- Add a field to handle high error counts.\n- Adjust the schema to better handle error rates.",
		PayloadJSON:   "{}",
	}
	_, ok := sanitizeRemediationProposal(bogus)
	assert.False(t, ok, "placeholder prose diff without executable target should be rejected")

	// Real kubectl command must be preserved
	realCmd := agentRemediationProposal{
		Title:         "Restart milvus-proxy",
		Description:   "Reset expired etcd session lease",
		ActionType:    "CLI_COMMAND",
		TargetService: "milvus",
		DiffOrCommand: "kubectl rollout restart deployment/milvus-milvus-proxy -n milvus",
		PayloadJSON:   "{}",
	}
	cleaned, ok := sanitizeRemediationProposal(realCmd)
	require.True(t, ok)
	assert.Equal(t, realCmd.DiffOrCommand, cleaned.DiffOrCommand)

	// Real unified diff must be preserved
	realDiff := agentRemediationProposal{
		Title:         "Increase Milvus etcd session TTL",
		Description:   "Prevent lease expiry during disk stalls",
		ActionType:    "GITHUB_PR",
		TargetService: "milvus",
		DiffOrCommand: "--- a/cluster/platform/milvus/milvus.yaml\n+++ b/cluster/platform/milvus/milvus.yaml\n@@ -22,2 +22,6 @@\n+    common:\n+      session:\n+        ttl: 60",
		PayloadJSON:   "{}",
	}
	cleanedDiff, ok := sanitizeRemediationProposal(realDiff)
	require.True(t, ok)
	assert.Contains(t, cleanedDiff.DiffOrCommand, "ttl: 60")
}

func TestExtractCorrelatedLogs_TopErrorPatternsAndSemanticResults(t *testing.T) {
	svc := &serviceImpl{logSearchPublicURL: "https://logs.opsway.eu"}

	summaryPayload := `{
		"error_count": 1428,
		"top_error_patterns": [
			{
				"count": 120,
				"signature": "confirm the lease is expired",
				"sample_message": "[ERROR] [sessionutil/session_util.go:662] confirm the lease is expired",
				"services": ["milvus"]
			}
		]
	}`
	entries := svc.extractCorrelatedLogs(summaryPayload, "milvus")
	require.Len(t, entries, 1)
	assert.Equal(t, "ERROR", entries[0].LogLevel)
	assert.Equal(t, "milvus", entries[0].ServiceName)
	assert.Contains(t, entries[0].Message, "confirm the lease is expired")

	semanticPayload := `{
		"results": [
			{
				"score": 0.91,
				"log": {
					"timestamp": "2026-12-08T12:45:01Z",
					"service_name": "milvus",
					"log_level": "ERROR",
					"message": "rpc error: code = DeadlineExceeded"
				}
			}
		]
	}`
	semEntries := svc.extractCorrelatedLogs(semanticPayload, "milvus")
	require.Len(t, semEntries, 1)
	assert.Equal(t, "ERROR", semEntries[0].LogLevel)
	assert.Contains(t, semEntries[0].Message, "DeadlineExceeded")
}
