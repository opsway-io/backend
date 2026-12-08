package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/event/events"
	"github.com/opsway-io/backend/internal/notification/email/templates"
)

func (w *worker) processAgentActionRequiredMessage(ctx context.Context, payload []byte) {
	var ev events.AgentActionRequiredEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		w.logger.WithError(err).Error("failed to unmarshal agent action required event")
		return
	}

	if len(ev.Channels) == 0 {
		w.logger.WithField("investigation_id", ev.InvestigationID).Debug("no notification channels configured for agent action required event")
		return
	}

	w.logger.WithFields(map[string]interface{}{
		"team_id":          ev.TeamID,
		"investigation_id": ev.InvestigationID,
		"service":          ev.ServiceName,
		"action_count":     len(ev.Actions),
		"channels":         ev.Channels,
		"is_test":          ev.IsTest,
	}).Info("Dispatching agent action required notifications")

	for _, channel := range ev.Channels {
		switch strings.ToLower(strings.TrimSpace(channel)) {
		case "email":
			w.sendAgentActionEmail(ctx, &ev)
		case "slack":
			w.sendAgentActionSlack(ctx, &ev)
		case "microsoft_teams":
			w.sendAgentActionTeams(ctx, &ev)
		case "webhook":
			w.sendAgentActionWebhook(ctx, &ev)
		case "discord":
			w.sendAgentActionDiscord(ctx, &ev)
		case "telegram":
			w.sendAgentActionTelegram(ctx, &ev)
		case "sms":
			w.sendAgentActionSms(ctx, &ev)
		case "voice":
			w.sendAgentActionVoice(ctx, &ev)
		case "datadog":
			w.sendAgentActionDatadog(ctx, &ev)
		case "new_relic":
			w.sendAgentActionNewRelic(ctx, &ev)
		}
	}
}

func (w *worker) agentActionDashboardURL(ev *events.AgentActionRequiredEvent) string {
	base := strings.TrimRight(w.config.ApplicationURL, "/")
	if base == "" {
		base = "https://my.opsway.eu"
	}
	if ev.IncidentID != nil && *ev.IncidentID > 0 {
		return fmt.Sprintf("%s/incidents/%d", base, *ev.IncidentID)
	}
	return fmt.Sprintf("%s/agents?tab=investigations", base)
}

func formatAgentActionsPlain(actions []events.AgentActionSummary) string {
	if len(actions) == 0 {
		return "- Review proposed remediation in dashboard"
	}
	lines := make([]string, 0, len(actions))
	for i, a := range actions {
		line := fmt.Sprintf("%d. [%s] %s", i+1, a.ActionType, a.Title)
		if a.DiffOrCommand != "" {
			cmd := a.DiffOrCommand
			if len(cmd) > 160 {
				cmd = cmd[:160] + "..."
			}
			line += fmt.Sprintf("\n   Command/Diff: %s", cmd)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func agentActionHeaderTitle(ev *events.AgentActionRequiredEvent) string {
	if ev.IsTest {
		return "🤖 [TEST] Agent Action Required"
	}
	return "🤖 Agent Action Required"
}

func (w *worker) sendAgentActionEmail(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	if w.emailSender == nil {
		w.logger.Warn("email sender not configured for agent action notification")
		return
	}

	offset := 0
	limit := 100
	query := ""
	users, err := w.teamService.GetUsersByID(ctx, ev.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users for agent action email")
		return
	}

	dashboardURL := w.agentActionDashboardURL(ev)
	actionsSummary := formatAgentActionsPlain(ev.Actions)

	for _, u := range *users {
		userName := "Team Member"
		if u.DisplayName != nil && *u.DisplayName != "" {
			userName = *u.DisplayName
		}

		tmpl := &templates.AgentActionRequiredTemplate{
			Name:           userName,
			ServiceName:    ev.ServiceName,
			RootCause:      ev.RootCauseSummary,
			ActionCount:    len(ev.Actions),
			ActionsSummary: actionsSummary,
			DashboardURL:   dashboardURL,
			IsTest:         ev.IsTest,
		}

		if err := w.emailSender.Send(ctx, userName, u.Email, tmpl); err != nil {
			w.logger.WithError(err).WithField("email", u.Email).Error("failed to send agent action required email")
		}
	}
}

func (w *worker) sendAgentActionSlack(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	t, err := w.teamService.GetByID(ctx, ev.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for agent action slack alert")
		return
	}
	if t.SlackWebhookURL == nil || *t.SlackWebhookURL == "" {
		w.logger.Debug("slack webhook not configured for team")
		return
	}

	dashboardURL := w.agentActionDashboardURL(ev)
	actionsText := formatAgentActionsPlain(ev.Actions)
	rootCause := ev.RootCauseSummary
	if rootCause == "" {
		rootCause = "Agent completed diagnosis and drafted remediation actions awaiting your approval."
	}

	blocks := []map[string]interface{}{
		{
			"type": "header",
			"text": map[string]interface{}{
				"type":  "plain_text",
				"text":  agentActionHeaderTitle(ev),
				"emoji": true,
			},
		},
		{
			"type": "section",
			"fields": []map[string]interface{}{
				{
					"type": "mrkdwn",
					"text": fmt.Sprintf("*Service:*\n%s", ev.ServiceName),
				},
				{
					"type": "mrkdwn",
					"text": fmt.Sprintf("*Pending Actions:*\n%d awaiting approval", len(ev.Actions)),
				},
			},
		},
		{
			"type": "section",
			"text": map[string]interface{}{
				"type": "mrkdwn",
				"text": fmt.Sprintf("*Root Cause Summary:*\n%s", rootCause),
			},
		},
		{
			"type": "section",
			"text": map[string]interface{}{
				"type": "mrkdwn",
				"text": fmt.Sprintf("*Proposed Remediation Actions:*\n```%s```", actionsText),
			},
		},
		{
			"type": "actions",
			"elements": []map[string]interface{}{
				{
					"type": "button",
					"text": map[string]interface{}{
						"type":  "plain_text",
						"text":  "Review & Approve in Dashboard",
						"emoji": true,
					},
					"style": "primary",
					"url":   dashboardURL,
				},
			},
		},
	}

	w.postJSONWebhook(ctx, *t.SlackWebhookURL, map[string]interface{}{"blocks": blocks}, "slack (agent action)")
}

func (w *worker) sendAgentActionDiscord(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	t, err := w.teamService.GetByID(ctx, ev.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for agent action discord alert")
		return
	}
	if t.DiscordWebhookURL == nil || *t.DiscordWebhookURL == "" {
		w.logger.Debug("discord webhook not configured for team")
		return
	}

	dashboardURL := w.agentActionDashboardURL(ev)
	actionsText := formatAgentActionsPlain(ev.Actions)
	desc := fmt.Sprintf(
		"**Root Cause:**\n%s\n\n**Pending Actions (%d):**\n```%s```\n[Review & Approve Actions on Dashboard](%s)",
		ev.RootCauseSummary,
		len(ev.Actions),
		actionsText,
		dashboardURL,
	)

	payload := map[string]interface{}{
		"embeds": []map[string]interface{}{
			{
				"title":       fmt.Sprintf("%s: %s", agentActionHeaderTitle(ev), ev.ServiceName),
				"description": desc,
				"color":       16098851, // Amber (#F5A623)
			},
		},
	}

	w.postJSONWebhook(ctx, *t.DiscordWebhookURL, payload, "discord (agent action)")
}

func (w *worker) sendAgentActionTeams(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	t, err := w.teamService.GetByID(ctx, ev.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for agent action teams alert")
		return
	}
	if t.MicrosoftTeamsWebhookURL == nil || *t.MicrosoftTeamsWebhookURL == "" {
		w.logger.Debug("microsoft teams webhook not configured for team")
		return
	}

	dashboardURL := w.agentActionDashboardURL(ev)
	actionsText := formatAgentActionsPlain(ev.Actions)
	payload := map[string]interface{}{
		"@type":      "MessageCard",
		"@context":   "http://schema.org/extensions",
		"themeColor": "F59E0B",
		"summary":    fmt.Sprintf("Opsway Agent Action Required: %s", ev.ServiceName),
		"sections": []map[string]interface{}{
			{
				"activityTitle":    fmt.Sprintf("%s: %s", agentActionHeaderTitle(ev), ev.ServiceName),
				"activitySubtitle": ev.RootCauseSummary,
				"text":             fmt.Sprintf("Pending actions (%d):\n\n%s\n\n[Review & Approve in Dashboard](%s)", len(ev.Actions), actionsText, dashboardURL),
			},
		},
	}

	w.postJSONWebhook(ctx, *t.MicrosoftTeamsWebhookURL, payload, "microsoft teams (agent action)")
}

func (w *worker) sendAgentActionTelegram(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	t, err := w.teamService.GetByID(ctx, ev.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for agent action telegram alert")
		return
	}
	if t.TelegramChatID == nil || *t.TelegramChatID == "" {
		w.logger.Debug("telegram chat id not configured for team")
		return
	}

	botToken := w.config.effectiveTelegramBotToken()
	if botToken == "" {
		w.logger.Warn("telegram bot token not configured; skipping agent action telegram alert")
		return
	}
	dashboardURL := w.agentActionDashboardURL(ev)
	actionsText := formatAgentActionsPlain(ev.Actions)
	message := fmt.Sprintf(
		"%s\n\n*Service:* %s\n*Pending Actions:* %d\n\n*Root Cause:*\n%s\n\n*Actions:*\n%s\n\n[Review & Approve](%s)",
		agentActionHeaderTitle(ev),
		ev.ServiceName,
		len(ev.Actions),
		ev.RootCauseSummary,
		actionsText,
		dashboardURL,
	)

	payload := map[string]interface{}{
		"chat_id":    *t.TelegramChatID,
		"text":       message,
		"parse_mode": "Markdown",
	}

	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
	w.postJSONWebhook(ctx, url, payload, "telegram (agent action)")
}

func (w *worker) sendAgentActionWebhook(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	t, err := w.teamService.GetByID(ctx, ev.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for agent action webhook alert")
		return
	}
	if t.WebhookURL == nil || *t.WebhookURL == "" {
		w.logger.Debug("generic webhook not configured for team")
		return
	}

	payload := map[string]interface{}{
		"event":             "agent.action_required",
		"teamId":            ev.TeamID,
		"investigationId":   ev.InvestigationID,
		"investigationUuid": ev.InvestigationUUID,
		"incidentId":        ev.IncidentID,
		"serviceName":       ev.ServiceName,
		"sourceProduct":     ev.SourceProduct,
		"rootCauseSummary":  ev.RootCauseSummary,
		"confidenceScore":   ev.ConfidenceScore,
		"actions":           ev.Actions,
		"dashboardUrl":      w.agentActionDashboardURL(ev),
		"isTest":            ev.IsTest,
		"timestamp":         time.Now().Unix(),
	}

	w.postJSONWebhook(ctx, *t.WebhookURL, payload, "generic webhook (agent action)")
}

func (w *worker) sendAgentActionSms(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	offset := 0
	limit := 100
	query := ""
	users, err := w.teamService.GetUsersByID(ctx, ev.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users for agent action sms")
		return
	}
	dashboardURL := w.agentActionDashboardURL(ev)
	msg := fmt.Sprintf("[Opsway Agent] %s (%s): %d action(s) awaiting approval. %s", agentActionHeaderTitle(ev), ev.ServiceName, len(ev.Actions), dashboardURL)
	for _, u := range *users {
		if u.PhoneNumber == nil || *u.PhoneNumber == "" {
			continue
		}
		w.sendTwilioSMS(ctx, *u.PhoneNumber, msg)
	}
}

func (w *worker) sendAgentActionVoice(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	offset := 0
	limit := 100
	query := ""
	users, err := w.teamService.GetUsersByID(ctx, ev.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users for agent action voice")
		return
	}
	spoken := fmt.Sprintf("Opsway autonomous agent alert for %s. %d remediation actions require your approval.", ev.ServiceName, len(ev.Actions))
	for _, u := range *users {
		if u.PhoneNumber == nil || *u.PhoneNumber == "" {
			continue
		}
		w.sendTwilioVoice(ctx, *u.PhoneNumber, spoken)
	}
}

func (w *worker) sendAgentActionDatadog(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	t, err := w.teamService.GetByID(ctx, ev.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for agent action datadog alert")
		return
	}
	if t.DatadogWebhookURL == nil || *t.DatadogWebhookURL == "" {
		w.logger.Debug("datadog webhook not configured for team")
		return
	}

	payload := map[string]interface{}{
		"title":            fmt.Sprintf("Opsway Agent Action Required: %s", ev.ServiceName),
		"text":             fmt.Sprintf("%s\n\nPending Actions:\n%s\n\nDashboard: %s", ev.RootCauseSummary, formatAgentActionsPlain(ev.Actions), w.agentActionDashboardURL(ev)),
		"alert_type":       "warning",
		"source_type_name": "Opsway",
		"tags":             []string{"source:opsway", "type:agent_action_required", fmt.Sprintf("service:%s", ev.ServiceName)},
	}

	w.postJSONWebhook(ctx, *t.DatadogWebhookURL, payload, "datadog (agent action)")
}

func (w *worker) sendAgentActionNewRelic(ctx context.Context, ev *events.AgentActionRequiredEvent) {
	t, err := w.teamService.GetByID(ctx, ev.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for agent action new relic alert")
		return
	}
	if t.NewRelicWebhookURL == nil || *t.NewRelicWebhookURL == "" {
		w.logger.Debug("new relic webhook not configured for team")
		return
	}

	payload := map[string]interface{}{
		"eventType":       "OpswayAgentActionRequired",
		"serviceName":     ev.ServiceName,
		"investigationId": ev.InvestigationID,
		"pendingActions":  len(ev.Actions),
		"description":     ev.RootCauseSummary,
		"dashboardUrl":    w.agentActionDashboardURL(ev),
		"timestamp":       time.Now().Unix(),
	}

	w.postJSONWebhook(ctx, *t.NewRelicWebhookURL, payload, "new relic (agent action)")
}

func (w *worker) postJSONWebhook(ctx context.Context, targetURL string, payload interface{}, label string) {
	body, err := json.Marshal(payload)
	if err != nil {
		w.logger.WithError(err).Errorf("failed to marshal %s payload", label)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Errorf("failed to create %s request", label)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Errorf("failed to send %s notification", label)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("%s notification returned error status: %d", label, resp.StatusCode)
	} else {
		w.logger.Infof("%s notification sent successfully", label)
	}
}

// Keep unused import guard clean in case entities is referenced in future extensions.
var _ = entities.InvestigationStatusAwaitingApproval
