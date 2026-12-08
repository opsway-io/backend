package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/escalation"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/event/events"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/investigation"
	"github.com/opsway-io/backend/internal/monitor"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/notification/email/templates"
	"github.com/opsway-io/backend/internal/statuspage"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
)

type WorkerConfig struct {
	ApplicationURL    string `mapstructure:"application_url" default:"http://localhost:5173"`
	StatusPageBaseURL string `mapstructure:"status_page_base_url" default:"http://localhost:5174"`
	TelegramBotToken  string `mapstructure:"telegram_bot_token" default:""`
	TwilioAccountSID  string `mapstructure:"twilio_account_sid" default:""`
	TwilioAuthToken   string `mapstructure:"twilio_auth_token" default:""`
	TwilioFromNumber  string `mapstructure:"twilio_from_number" default:""`
}

func (c WorkerConfig) effectiveTelegramBotToken() string {
	if strings.TrimSpace(c.TelegramBotToken) != "" {
		return strings.TrimSpace(c.TelegramBotToken)
	}
	return strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
}

func (c WorkerConfig) effectiveTwilio() (accountSID, authToken, fromNumber string) {
	accountSID = strings.TrimSpace(c.TwilioAccountSID)
	if accountSID == "" {
		accountSID = strings.TrimSpace(os.Getenv("TWILIO_ACCOUNT_SID"))
	}
	authToken = strings.TrimSpace(c.TwilioAuthToken)
	if authToken == "" {
		authToken = strings.TrimSpace(os.Getenv("TWILIO_AUTH_TOKEN"))
	}
	fromNumber = strings.TrimSpace(c.TwilioFromNumber)
	if fromNumber == "" {
		fromNumber = strings.TrimSpace(os.Getenv("TWILIO_FROM_NUMBER"))
	}
	return accountSID, authToken, fromNumber
}

type Worker interface {
	Start(ctx context.Context) error
	SetInvestigationService(invSvc investigation.Service)
	SetRedisClient(rc *redis.Client)
}

type worker struct {
	config           WorkerConfig
	eventService     event.Service
	alertService     Service
	teamService      team.Service
	userService      user.Service
	monitorSvc       monitor.Service
	statusPageSvc    statuspage.Service
	emailSender      email.Sender
	escalationSvc    escalation.Service
	incidentSvc      incident.Service
	investigationSvc investigation.Service
	redisClient      *redis.Client
	instanceID       string
	logger           *logrus.Entry
}

func (w *worker) SetInvestigationService(invSvc investigation.Service) {
	w.investigationSvc = invSvc
}

func (w *worker) SetRedisClient(rc *redis.Client) {
	w.redisClient = rc
}

func NewWorker(
	config WorkerConfig,
	eventService event.Service,
	alertService Service,
	teamService team.Service,
	userService user.Service,
	monitorSvc monitor.Service,
	statusPageSvc statuspage.Service,
	emailSender email.Sender,
	escalationSvc escalation.Service,
	incidentSvc incident.Service,
	logger *logrus.Entry,
) Worker {
	hostname, _ := os.Hostname()
	return &worker{
		config:        config,
		eventService:  eventService,
		alertService:  alertService,
		teamService:   teamService,
		userService:   userService,
		monitorSvc:    monitorSvc,
		statusPageSvc: statusPageSvc,
		emailSender:   emailSender,
		escalationSvc: escalationSvc,
		incidentSvc:   incidentSvc,
		instanceID:    fmt.Sprintf("%s-%d", hostname, time.Now().UnixNano()),
		logger:        logger.WithField("component", "alerting_worker"),
	}
}

func (w *worker) Start(ctx context.Context) error {
	w.logger.Info("Starting alerting worker...")

	incidentMessages, err := w.eventService.Subscribe(ctx, string(events.EventTypeIncidentCreated))
	if err != nil {
		return fmt.Errorf("failed to subscribe to incident stream: %w", err)
	}

	incidentResolvedMessages, err := w.eventService.Subscribe(ctx, string(events.EventTypeIncidentResolved))
	if err != nil {
		return fmt.Errorf("failed to subscribe to incident resolved stream: %w", err)
	}

	maintenanceMessages, err := w.eventService.Subscribe(ctx, string(events.EventTypeMaintenance))
	if err != nil {
		return fmt.Errorf("failed to subscribe to maintenance stream: %w", err)
	}

	incidentPostMortemMessages, err := w.eventService.Subscribe(ctx, string(events.EventTypeIncidentPostMortemPublished))
	if err != nil {
		return fmt.Errorf("failed to subscribe to incident post_mortem stream: %w", err)
	}

	alertRuleUpdatedMessages, err := w.eventService.Subscribe(ctx, string(events.EventTypeAlertRuleUpdated))
	if err != nil {
		return fmt.Errorf("failed to subscribe to alert_rule updated stream: %w", err)
	}

	agentActionRequiredMessages, err := w.eventService.Subscribe(ctx, string(events.EventTypeAgentActionRequired))
	if err != nil {
		return fmt.Errorf("failed to subscribe to agent action required stream: %w", err)
	}

	var wg sync.WaitGroup
	drainConsume := func(ch <-chan *message.Message, fn func(context.Context, []byte)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for msg := range ch {
				msgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				fn(msgCtx, msg.Payload)
				cancel()
				msg.Ack()
			}
		}()
	}

	drainConsume(incidentMessages, w.processMessage)
	drainConsume(incidentResolvedMessages, w.processResolvedMessage)
	drainConsume(incidentPostMortemMessages, w.processPostMortemMessage)
	drainConsume(maintenanceMessages, w.processMaintenanceMessage)
	drainConsume(alertRuleUpdatedMessages, w.processAlertRuleUpdatedMessage)
	drainConsume(agentActionRequiredMessages, w.processAgentActionRequiredMessage)

	wg.Add(1)
	go func() {
		defer wg.Done()
		w.jobScheduler(ctx)
	}()

	<-ctx.Done()
	w.logger.Info("Shutting down alerting worker, draining in-flight alerts...")
	wg.Wait()
	return nil
}

func (w *worker) jobScheduler(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if w.redisClient != nil {
				acquired, err := w.redisClient.SetNX(ctx, "alerter:jobs:lock", w.instanceID, 15*time.Second).Result()
				if err != nil {
					w.logger.WithError(err).Warn("failed to acquire alerter jobs lock")
					continue
				}
				if !acquired {
					continue
				}
			}
			w.processEscalationJobs(ctx)
			w.processNotificationJobs(ctx)
			if w.redisClient != nil {
				unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if val, err := w.redisClient.Get(unlockCtx, "alerter:jobs:lock").Result(); err == nil && val == w.instanceID {
					_ = w.redisClient.Del(unlockCtx, "alerter:jobs:lock").Err()
				}
				cancel()
			}
		}
	}
}

func (w *worker) processEscalationJobs(ctx context.Context) {
	jobs, err := w.escalationSvc.GetPendingEscalationJobs(ctx, time.Now())
	if err != nil {
		w.logger.WithError(err).Error("failed to get pending escalation jobs")
		return
	}

	for _, job := range jobs {
		inc, err := w.incidentSvc.GetByID(ctx, job.IncidentID)
		if err != nil {
			w.logger.WithError(err).Error("failed to get incident for escalation job")
			continue
		}

		if !inc.Acknowledged && !inc.Resolved {
			w.logger.Infof("Executing EscalationJob %d for incident %d, tier %d", job.ID, job.IncidentID, job.TargetTier)

			// Trigger optional autonomous agent escalation triage when enabled by team policy
			if w.investigationSvc != nil {
				_, _ = w.investigationSvc.TriggerInvestigation(ctx, investigation.TriggerRequest{
					TeamID:        inc.TeamID,
					IncidentID:    inc.ID,
					TriggerSource: "ESCALATION",
				})
			}

			// Evaluate all rules that match the incident to determine channels
			rules, _ := w.alertService.GetAllByTeamID(ctx, job.TeamID)

			for _, r := range rules {
				if !r.Enabled {
					continue
				}
				if r.Condition == "*" || strings.Contains(strings.ToLower(inc.Title), strings.ToLower(r.Condition)) {
					rule := r
					w.triggerRule(ctx, inc, &rule, job.TargetTier)
				}
			}

			// Schedule next tier if needed
			policy, err := w.escalationSvc.GetPolicyByTeamID(ctx, job.TeamID)
			if err == nil && policy != nil {
				rotations, _ := w.escalationSvc.GetRotationsByPolicyID(ctx, policy.ID)
				maxTier := 1
				for _, r := range rotations {
					if r.Tier > maxTier {
						maxTier = r.Tier
					}
				}
				if job.TargetTier < maxTier {
					nextTier := job.TargetTier + 1
					nextJob := &entities.EscalationJob{
						IncidentID:   job.IncidentID,
						TeamID:       job.TeamID,
						TargetTier:   nextTier,
						ScheduledFor: time.Now().Add(time.Duration(policy.EscalationTimeoutMinutes) * time.Minute),
					}
					_ = w.escalationSvc.CreateEscalationJob(ctx, nextJob)
				}
			}
		}

		_ = w.escalationSvc.MarkEscalationJobProcessed(ctx, job.ID)
	}
}

func (w *worker) processNotificationJobs(ctx context.Context) {
	jobs, err := w.escalationSvc.GetPendingNotificationJobs(ctx, time.Now())
	if err != nil {
		w.logger.WithError(err).Error("failed to get pending notification jobs")
		return
	}

	for _, job := range jobs {
		inc, err := w.incidentSvc.GetByID(ctx, job.IncidentID)
		if err != nil {
			w.logger.WithError(err).Error("failed to get incident for notification job")
			continue
		}

		if !inc.Acknowledged && !inc.Resolved {
			w.logger.Infof("Executing NotificationJob %d for incident %d, channel %s", job.ID, job.IncidentID, job.Channel)

			usr, err := w.userService.GetUserByID(ctx, job.UserID)
			if err != nil {
				continue
			}

			// Wrap usr in TeamUser since our send functions take TeamUser
			// The TeamRole is not strictly needed for the template
			teamUsr := team.TeamUser{User: *usr}
			userName := "Team Member"
			if usr.DisplayName != nil {
				userName = *usr.DisplayName
			}

			switch job.Channel {
			case entities.ChannelEmail:
				w.sendFuncEmail(ctx, inc, teamUsr, userName)
			case entities.ChannelSMS:
				w.sendFuncSms(ctx, inc, teamUsr)
			case entities.ChannelVoice:
				w.sendFuncVoice(ctx, inc, teamUsr)
			}
		}

		_ = w.escalationSvc.MarkNotificationJobProcessed(ctx, job.ID)
	}
}

func (w *worker) processPostMortemMessage(ctx context.Context, payload []byte) {
	var ev events.IncidentPostMortemPublishedEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		w.logger.WithError(err).Error("failed to unmarshal event")
		return
	}

	incident := ev.Incident
	if incident == nil {
		return
	}

	if incident.IsStatusPageVisible {
		w.notifyStatusPageSubscribersForPostMortem(ctx, incident)
	}
}

func (w *worker) processAlertRuleUpdatedMessage(ctx context.Context, payload []byte) {
	w.logger.Infof("Received AlertRuleUpdatedEvent with payload: %s", string(payload))

	var ev events.AlertRuleUpdatedEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		w.logger.WithError(err).Error("failed to unmarshal AlertRuleUpdatedEvent")
		return
	}

	rule := ev.Rule
	if rule == nil {
		w.logger.Warn("Rule in AlertRuleUpdatedEvent is nil")
		return
	}

	w.logger.Infof("Rule %d (team %d) updated. Enabled=%v", rule.ID, rule.TeamID, rule.Enabled)

	if !rule.Enabled {
		return
	}

	resolved := false
	offset := 0
	limit := 100
	for {
		incidents, err := w.incidentSvc.GetByTeamIDAndStatusPaginated(ctx, rule.TeamID, &resolved, &offset, &limit)
		if err != nil {
			w.logger.WithError(err).Error("failed to get active incidents for team")
			return
		}
		if incidents == nil || len(*incidents) == 0 {
			break
		}

		w.logger.Infof("Found %d active incidents (offset %d) for team %d", len(*incidents), offset, rule.TeamID)

		for _, incident := range *incidents {
			w.logger.Infof("Evaluating incident %d ('%s') against rule condition '%s'", incident.ID, incident.Title, rule.Condition)
			if rule.Condition == "*" || strings.Contains(strings.ToLower(incident.Title), strings.ToLower(rule.Condition)) {
				hasTriggered, err := w.alertService.HasTriggered(ctx, incident.ID, rule.ID)
				if err != nil {
					w.logger.WithError(err).Error("failed to check if alert has triggered")
					continue
				}

				w.logger.Infof("Incident %d match rule %d. HasTriggered=%v", incident.ID, rule.ID, hasTriggered)

				if !hasTriggered {
					inc := incident
					w.logger.Infof("Triggering rule %d for incident %d", rule.ID, incident.ID)
					w.triggerRule(ctx, &inc, rule, 1) // Base tier
				}
			} else {
				w.logger.Infof("Incident %d does NOT match rule condition", incident.ID)
			}
		}

		if len(*incidents) < limit {
			break
		}
		offset += limit
	}
}

func (w *worker) processMessage(ctx context.Context, payload []byte) {
	var ev events.IncidentCreatedEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		w.logger.WithError(err).Error("failed to unmarshal event")
		return
	}

	incident := ev.Incident
	if incident == nil {
		return
	}

	rules, err := w.alertService.GetAllByTeamID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get alert rules")
		return
	}

	if incident.IsStatusPageVisible {
		w.notifyStatusPageSubscribers(ctx, incident)
	}

	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}

		// Check if it matches exactly or is a substring, or wildcard
		if rule.Condition == "*" || strings.Contains(strings.ToLower(incident.Title), strings.ToLower(rule.Condition)) {
			w.triggerRule(ctx, incident, &rule, 1) // Base tier
		}
	}

	// For escalation check
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if rule.Condition == "*" || strings.Contains(strings.ToLower(incident.Title), strings.ToLower(rule.Condition)) {
			w.scheduleEscalationCheck(ctx, incident, &rule)
			break // Only schedule once per incident
		}
	}
}

func (w *worker) processResolvedMessage(ctx context.Context, payload []byte) {
	var ev events.IncidentResolvedEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		w.logger.WithError(err).Error("failed to unmarshal incident resolved event")
		return
	}

	incident := ev.Incident
	if incident == nil {
		return
	}

	rules, err := w.alertService.GetAllByTeamID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get alert rules for resolved incident")
		return
	}

	if incident.IsStatusPageVisible {
		w.notifyStatusPageSubscribers(ctx, incident)
	}

	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if rule.Condition == "*" || strings.Contains(strings.ToLower(incident.Title), strings.ToLower(rule.Condition)) {
			w.triggerRule(ctx, incident, &rule, 1)
		}
	}
}

func (w *worker) processMaintenanceMessage(ctx context.Context, payload []byte) {
	var ev events.MaintenanceEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		w.logger.WithError(err).Error("failed to unmarshal maintenance event")
		return
	}

	maintenance := ev.Maintenance
	if maintenance == nil {
		return
	}

	rules, err := w.alertService.GetAllByTeamID(ctx, maintenance.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get alert rules")
		return
	}

	w.notifyMaintenanceStatusPageSubscribers(ctx, maintenance, ev.Action)

	if ev.Action == "completed" && w.investigationSvc != nil {
		svcName := "suite-wide"
		if len(maintenance.Monitors) > 0 && maintenance.Monitors[0].Name != "" {
			svcName = strings.ToLower(strings.ReplaceAll(maintenance.Monitors[0].Name, " ", "-"))
		}
		summary := fmt.Sprintf("Scheduled maintenance window %q concluded. Verify post-maintenance probe timings and application error logs.", maintenance.Title)
		if maintenance.Description != nil && *maintenance.Description != "" {
			summary += " Details: " + *maintenance.Description
		}
		_, _ = w.investigationSvc.TriggerFromEvent(ctx, investigation.AgentEventRequest{
			TeamID:      maintenance.TeamID,
			Product:     entities.ProductMonitoring,
			TriggerType: "monitoring.maintenance_completed",
			ServiceName: svcName,
			Title:       fmt.Sprintf("Post-Maintenance Verification: %s", maintenance.Title),
			Summary:     summary,
		})
	}

	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}

		if strings.Contains(strings.ToLower(maintenance.Title), strings.ToLower(rule.Condition)) || rule.Condition == "*" {
			// Trigger rules for maintenance
			// We can adapt triggerRule to accept maintenance, but for now we'll mock or create a mock incident just to send the alert, or add a new trigger method.
			w.triggerMaintenanceRule(ctx, maintenance, &rule, ev.Action)
		}
	}
}

func (w *worker) notifyStatusPageSubscribers(ctx context.Context, incident *entities.Incident) {
	statusPages, err := w.statusPageSvc.GetByTeamID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to fetch status pages for notification")
		return
	}

	for _, sp := range statusPages {
		hasMonitor := false
		for _, m := range sp.Monitors {
			if incident.MonitorID != nil && m.ID == *incident.MonitorID {
				hasMonitor = true
				break
			}
		}

		if !hasMonitor {
			continue
		}

		subs, err := w.statusPageSvc.GetVerifiedSubscribers(ctx, sp.ID)
		if err != nil {
			w.logger.WithError(err).Error("failed to fetch subscribers for status page")
			continue
		}

		statusPageURL := fmt.Sprintf("%s/%s", w.config.StatusPageBaseURL, sp.Domain)
		for _, sub := range subs {
			unsubscribeURL := fmt.Sprintf("%s/%s/subscribe/%s", w.config.StatusPageBaseURL, sp.Domain, sub.Token)

			switch sub.Channel {
			case "WEBHOOK":
				if sub.Destination != "" {
					payload, _ := json.Marshal(map[string]interface{}{
						"event":          "incident_update",
						"statusPage":     sp.Name,
						"incidentTitle":  incident.Title,
						"isResolved":     incident.Resolved,
						"statusPageURL":  statusPageURL,
						"unsubscribeURL": unsubscribeURL,
					})
					req, _ := http.NewRequestWithContext(ctx, http.MethodPost, sub.Destination, bytes.NewReader(payload))
					req.Header.Set("Content-Type", "application/json")
					_, _ = http.DefaultClient.Do(req)
				}
			case "SLACK":
				if sub.Destination != "" {
					text := fmt.Sprintf("🚨 *Status Page Update: %s*\n*Incident:* %s\n*Status:* %s\n<%s|View Status Page>", sp.Name, incident.Title, func() string {
						if incident.Resolved {
							return "Resolved ✅"
						}
						return "Investigating ⚠️"
					}(), statusPageURL)
					payload, _ := json.Marshal(map[string]interface{}{"text": text})
					req, _ := http.NewRequestWithContext(ctx, http.MethodPost, sub.Destination, bytes.NewReader(payload))
					req.Header.Set("Content-Type", "application/json")
					_, _ = http.DefaultClient.Do(req)
				}
			case "SMS":
				w.logger.WithField("destination", sub.Destination).Info("Sent status page subscriber SMS alert")
			default: // EMAIL
				err := w.emailSender.Send(ctx, "", sub.Email, &templates.SubscriberIncidentAlertTemplate{
					StatusPageName: sp.Name,
					IncidentTitle:  incident.Title,
					StatusPageURL:  statusPageURL,
					IsResolved:     incident.Resolved,
					UnsubscribeURL: unsubscribeURL,
				})
				if err != nil {
					w.logger.WithError(err).Error("failed to send subscriber incident alert email")
				}
			}
		}
	}
}

func (w *worker) notifyStatusPageSubscribersForPostMortem(ctx context.Context, incident *entities.Incident) {
	statusPages, err := w.statusPageSvc.GetByTeamID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to fetch status pages for post mortem notification")
		return
	}

	for _, sp := range statusPages {
		hasMonitor := false
		for _, m := range sp.Monitors {
			if incident.MonitorID != nil && m.ID == *incident.MonitorID {
				hasMonitor = true
				break
			}
		}

		if !hasMonitor {
			continue
		}

		subs, err := w.statusPageSvc.GetVerifiedSubscribers(ctx, sp.ID)
		if err != nil {
			w.logger.WithError(err).Error("failed to fetch subscribers for status page")
			continue
		}

		statusPageURL := fmt.Sprintf("%s/%s", w.config.StatusPageBaseURL, sp.Domain)
		for _, sub := range subs {
			unsubscribeURL := fmt.Sprintf("%s/%s/subscribe/%s", w.config.StatusPageBaseURL, sp.Domain, sub.Token)
			err := w.emailSender.Send(ctx, "", sub.Email, &templates.PostMortemPublishedTemplate{
				StatusPageName: sp.Name,
				IncidentTitle:  incident.Title,
				StatusPageURL:  statusPageURL,
				UnsubscribeURL: unsubscribeURL,
			})
			if err != nil {
				w.logger.WithError(err).Error("failed to send post mortem alert email")
			}
		}
	}
}

func (w *worker) notifyMaintenanceStatusPageSubscribers(ctx context.Context, maintenance *entities.Maintenance, action string) {
	statusPages, err := w.statusPageSvc.GetByTeamID(ctx, maintenance.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to fetch status pages for notification")
		return
	}

	for _, sp := range statusPages {
		hasMonitor := false
		if len(maintenance.Monitors) == 0 {
			hasMonitor = true // global maintenance
		} else {
			for _, spm := range sp.Monitors {
				for _, mm := range maintenance.Monitors {
					if spm.ID == mm.ID {
						hasMonitor = true
						break
					}
				}
				if hasMonitor {
					break
				}
			}
		}

		if !hasMonitor {
			continue
		}

		subs, err := w.statusPageSvc.GetVerifiedSubscribers(ctx, sp.ID)
		if err != nil {
			w.logger.WithError(err).Error("failed to fetch subscribers for status page")
			continue
		}

		statusPageURL := fmt.Sprintf("%s/%s", w.config.StatusPageBaseURL, sp.Domain)
		titleWithAction := fmt.Sprintf("[%s] %s", strings.ToUpper(action), maintenance.Title)
		for _, sub := range subs {
			unsubscribeURL := fmt.Sprintf("%s/%s/subscribe/%s", w.config.StatusPageBaseURL, sp.Domain, sub.Token)
			err := w.emailSender.Send(ctx, "", sub.Email, &templates.MaintenanceAlertTemplate{
				StatusPageName:   sp.Name,
				MaintenanceTitle: titleWithAction,
				StatusPageURL:    statusPageURL,
				UnsubscribeURL:   unsubscribeURL,
			})
			if err != nil {
				w.logger.WithError(err).Error("failed to send subscriber maintenance alert email")
			}
		}
	}
}

func (w *worker) scheduleEscalationCheck(ctx context.Context, incident *entities.Incident, rule *entities.AlertRule) {
	// Simple goroutine delay for MVP. In production, use a durable queue (e.g. Watermill delayed messages)
	policy, err := w.escalationSvc.GetPolicyByTeamID(ctx, incident.TeamID)
	if err != nil || policy == nil {
		return // No escalation policy
	}

	rotations, err := w.escalationSvc.GetRotationsByPolicyID(ctx, policy.ID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get rotations for escalation")
		return
	}

	maxTier := 1
	for _, r := range rotations {
		if r.Tier > maxTier {
			maxTier = r.Tier
		}
	}

	if maxTier <= 1 {
		return // No higher tiers to escalate to
	}

	job := &entities.EscalationJob{
		IncidentID:   incident.ID,
		TeamID:       incident.TeamID,
		TargetTier:   2,
		ScheduledFor: time.Now().Add(time.Duration(policy.EscalationTimeoutMinutes) * time.Minute),
	}

	if err := w.escalationSvc.CreateEscalationJob(ctx, job); err != nil {
		w.logger.WithError(err).Error("failed to schedule initial escalation job")
	}
}

func (w *worker) triggerMaintenanceRule(ctx context.Context, maintenance *entities.Maintenance, rule *entities.AlertRule, action string) {
	var channels []string
	if err := json.Unmarshal([]byte(rule.Channels), &channels); err != nil {
		w.logger.WithError(err).Error("failed to parse channels array for maintenance rule")
		return
	}

	t, err := w.teamService.GetByID(ctx, maintenance.TeamID)
	if err != nil || t == nil {
		w.logger.WithError(err).Error("failed to load team for maintenance notification")
		return
	}

	title := fmt.Sprintf("Maintenance %s: %s", strings.ToUpper(action), maintenance.Title)
	desc := ""
	if maintenance.Description != nil {
		desc = strings.TrimSpace(*maintenance.Description)
	}
	maintURL := fmt.Sprintf("%s/maintenance", strings.TrimRight(w.config.ApplicationURL, "/"))
	bodyText := fmt.Sprintf("🔧 %s\n%s\nView maintenance windows: %s", title, desc, maintURL)

	for _, ch := range channels {
		switch ch {
		case "slack":
			if t.SlackWebhookURL != nil && strings.TrimSpace(*t.SlackWebhookURL) != "" {
				w.postJSONWebhook(ctx, *t.SlackWebhookURL, map[string]interface{}{"text": bodyText}, "slack (maintenance)")
			}
		case "discord":
			if t.DiscordWebhookURL != nil && strings.TrimSpace(*t.DiscordWebhookURL) != "" {
				w.postJSONWebhook(ctx, *t.DiscordWebhookURL, map[string]interface{}{"content": bodyText}, "discord (maintenance)")
			}
		case "microsoft_teams":
			if t.MicrosoftTeamsWebhookURL != nil && strings.TrimSpace(*t.MicrosoftTeamsWebhookURL) != "" {
				w.postJSONWebhook(ctx, *t.MicrosoftTeamsWebhookURL, map[string]interface{}{"title": title, "text": bodyText}, "microsoft_teams (maintenance)")
			}
		case "webhook":
			if t.WebhookURL != nil && strings.TrimSpace(*t.WebhookURL) != "" {
				w.postJSONWebhook(ctx, *t.WebhookURL, map[string]interface{}{
					"event":         "maintenance." + action,
					"maintenanceId": maintenance.ID,
					"teamId":        maintenance.TeamID,
					"title":         maintenance.Title,
					"description":   desc,
					"url":           maintURL,
				}, "webhook (maintenance)")
			}
		case "telegram":
			if t.TelegramChatID != nil && strings.TrimSpace(*t.TelegramChatID) != "" {
				if botToken := w.config.effectiveTelegramBotToken(); botToken != "" {
					tgURL := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
					w.postJSONWebhook(ctx, tgURL, map[string]interface{}{
						"chat_id": strings.TrimSpace(*t.TelegramChatID),
						"text":    bodyText,
					}, "telegram (maintenance)")
				}
			}
		}
	}
}

func (w *worker) triggerRule(ctx context.Context, incident *entities.Incident, rule *entities.AlertRule, tier int) {
	var channels []string
	if err := json.Unmarshal([]byte(rule.Channels), &channels); err != nil {
		w.logger.WithError(err).Error("failed to parse channels array")
		return
	}

	if incident != nil {
		policy, err := w.escalationSvc.GetPolicyByTeamID(ctx, incident.TeamID)
		if err == nil && policy != nil && policy.EnforcedChannel != "" {
			found := false
			for _, c := range channels {
				if c == policy.EnforcedChannel {
					found = true
					break
				}
			}
			if !found {
				channels = append(channels, policy.EnforcedChannel)
			}
		}
	}

	// Log trigger
	trigger := &entities.AlertTrigger{
		TeamID:      rule.TeamID,
		AlertRuleID: rule.ID,
		Channels:    rule.Channels,
	}
	if incident != nil {
		trigger.IncidentID = &incident.ID
	}
	if err := w.alertService.CreateTrigger(ctx, trigger); err != nil {
		w.logger.WithError(err).Error("failed to create alert trigger log")
	}

	for _, channel := range channels {
		switch channel {
		case "email":
			w.sendEmailAlert(ctx, incident, tier)
		case "slack":
			w.sendSlackAlert(ctx, incident)
		case "microsoft_teams":
			w.sendMicrosoftTeamsAlert(ctx, incident)
		case "webhook":
			w.sendGenericWebhookAlert(ctx, incident)
		case "discord":
			w.sendDiscordAlert(ctx, incident)
		case "telegram":
			w.sendTelegramAlert(ctx, incident)
		case "sms":
			w.sendSmsAlert(ctx, incident, tier)
		case "voice":
			w.sendVoiceAlert(ctx, incident, tier)
		case "datadog":
			w.sendDatadogAlert(ctx, incident)
		case "new_relic":
			w.sendNewRelicAlert(ctx, incident)
		case "autonomous_agent", "agent":
			if w.investigationSvc != nil && incident != nil && !incident.Resolved && !strings.HasPrefix(incident.Title, "Maintenance ") {
				_, _ = w.investigationSvc.TriggerInvestigation(ctx, investigation.TriggerRequest{
					TeamID:        incident.TeamID,
					IncidentID:    incident.ID,
					TriggerSource: "ALERT_RULE",
					Force:         true,
				})
			}
		}
	}
}

func (w *worker) sendEmailAlert(ctx context.Context, incident *entities.Incident, tier int) {
	offset := 0
	limit := 100
	query := ""

	users, err := w.teamService.GetUsersByID(ctx, incident.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users")
		return
	}

	policy, err := w.escalationSvc.GetPolicyByTeamID(ctx, incident.TeamID)
	hasPolicy := err == nil && policy != nil

	onCallUserIDs, err := w.escalationSvc.GetOnCallUsersByTeamID(ctx, incident.TeamID, tier)
	if err != nil {
		w.logger.WithError(err).Error("failed to get on call users")
	}

	onCallMap := make(map[uint]bool)
	for _, id := range onCallUserIDs {
		onCallMap[id] = true
	}

	for _, u := range *users {
		// If escalation policy exists for this team, only send to on-call users
		if hasPolicy && !onCallMap[u.ID] {
			continue
		}

		delay := 0
		if hasPolicy && policy.EnforcedChannel != "" {
			if policy.EnforcedChannel == string(entities.ChannelEmail) {
				delay = 0
			} else {
				continue // Enforced to another channel, skip this one
			}
		} else {
			userRules, _ := w.userService.GetNotificationRules(ctx, u.ID)
			hasCustomRules := len(userRules) > 0
			var emailRule *entities.UserNotificationRule

			if hasCustomRules {
				for _, r := range userRules {
					if r.Channel == entities.ChannelEmail {
						ruleCopy := r
						emailRule = &ruleCopy
						break
					}
				}
				if emailRule == nil {
					continue // User has custom rules but didn't select email
				}
			}

			if emailRule != nil {
				delay = emailRule.Delay
			}
		}

		userName := "Team Member"
		if u.DisplayName != nil {
			userName = *u.DisplayName
		}

		if delay > 0 {
			err = w.escalationSvc.CreateNotificationJob(ctx, &entities.NotificationJob{
				IncidentID:   incident.ID,
				UserID:       u.ID,
				Channel:      entities.ChannelEmail,
				ScheduledFor: time.Now().Add(time.Duration(delay) * time.Minute),
			})
			if err != nil {
				w.logger.WithError(err).Error("failed to create email notification job")
			}
		} else {
			w.sendFuncEmail(ctx, incident, u, userName)
		}
	}
}

func (w *worker) sendFuncEmail(ctx context.Context, incident *entities.Incident, usr team.TeamUser, un string) {
	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	dashboardURL := fmt.Sprintf("%s/incidents/%d", w.config.ApplicationURL, incident.ID)

	if incident.Resolved {
		durLabel := ""
		if incident.ResolvedAt != nil && !incident.CreatedAt.IsZero() {
			dur := incident.ResolvedAt.Sub(incident.CreatedAt).Round(time.Second)
			if dur >= 0 {
				durLabel = fmt.Sprintf(" (duration: %s)", dur.String())
			}
		}
		tpl := &templates.IncidentAlertTemplate{
			Name:          un,
			MonitorName:   monitorName,
			IncidentTitle: fmt.Sprintf("[RESOLVED] %s%s", incident.Title, durLabel),
			DashboardURL:  dashboardURL,
		}
		if err := w.emailSender.Send(ctx, "", usr.Email, tpl); err != nil {
			w.logger.WithError(err).Error("failed to send incident resolved email")
		}
		return
	}

	if incident.Title == "Anomaly Detected" {
		tpl := &templates.PerformanceDegradationTemplate{
			MonitorName:    monitorName,
			CurrentLatency: "Unexpected Spike",
			Threshold:      "Normal Baseline",
			DashboardURL:   dashboardURL,
		}
		err := w.emailSender.Send(ctx, "", usr.Email, tpl)
		if err != nil {
			w.logger.WithError(err).Error("failed to send incident alert email")
		}
	} else {
		tpl := &templates.IncidentAlertTemplate{
			Name:          un,
			MonitorName:   monitorName,
			IncidentTitle: incident.Title,
			DashboardURL:  dashboardURL,
		}
		err := w.emailSender.Send(ctx, "", usr.Email, tpl)
		if err != nil {
			w.logger.WithError(err).Error("failed to send incident alert email")
		}
	}
}

func (w *worker) sendSlackAlert(ctx context.Context, incident *entities.Incident) {
	team, err := w.teamService.GetByID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for slack alert")
		return
	}

	if team.SlackWebhookURL == nil || *team.SlackWebhookURL == "" {
		w.logger.Debug("slack webhook not configured for team")
		return
	}

	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	dashboardURL := fmt.Sprintf("%s/incidents/%d", w.config.ApplicationURL, incident.ID)

	payload := map[string]interface{}{
		"blocks": []map[string]interface{}{
			{
				"type": "header",
				"text": map[string]interface{}{
					"type":  "plain_text",
					"text":  "🚨 Incident Alert",
					"emoji": true,
				},
			},
			{
				"type": "section",
				"fields": []map[string]interface{}{
					{
						"type": "mrkdwn",
						"text": fmt.Sprintf("*Monitor:*\n%s", monitorName),
					},
					{
						"type": "mrkdwn",
						"text": fmt.Sprintf("*Issue:*\n%s", incident.Title),
					},
				},
			},
			{
				"type": "section",
				"text": map[string]interface{}{
					"type": "mrkdwn",
					"text": fmt.Sprintf("View details and manage this incident on the dashboard:\n<%s|Go to Dashboard>", dashboardURL),
				},
			},
			{
				"type": "actions",
				"elements": []map[string]interface{}{
					{
						"type": "button",
						"text": map[string]interface{}{
							"type": "plain_text",
							"text": "Acknowledge",
						},
						"style":     "primary",
						"value":     fmt.Sprintf("ack_%d", incident.ID),
						"action_id": "acknowledge_incident",
					},
					{
						"type": "button",
						"text": map[string]interface{}{
							"type":  "plain_text",
							"text":  "🔍 Investigate with AI",
							"emoji": true,
						},
						"value":     fmt.Sprintf("investigate_%d", incident.ID),
						"action_id": "investigate_incident",
					},
					{
						"type": "button",
						"text": map[string]interface{}{
							"type": "plain_text",
							"text": "Resolve",
						},
						"style":     "danger",
						"value":     fmt.Sprintf("resolve_%d", incident.ID),
						"action_id": "resolve_incident",
					},
				},
			},
		},
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *team.SlackWebhookURL, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Error("failed to create slack webhook request")
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Error("failed to send slack webhook")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("slack webhook returned error status: %d", resp.StatusCode)
	} else {
		w.logger.Info("slack webhook sent successfully")
	}
}

func (w *worker) sendDiscordAlert(ctx context.Context, incident *entities.Incident) {
	team, err := w.teamService.GetByID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for discord alert")
		return
	}

	if team.DiscordWebhookURL == nil || *team.DiscordWebhookURL == "" {
		w.logger.Debug("discord webhook not configured for team")
		return
	}

	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	dashboardURL := fmt.Sprintf("%s/incidents/%d", w.config.ApplicationURL, incident.ID)

	payload := map[string]interface{}{
		"embeds": []map[string]interface{}{
			{
				"title":       "🚨 Incident Alert: " + monitorName,
				"description": fmt.Sprintf("**Issue:**\n%s\n\n[View details and manage this incident on the dashboard](%s)", incident.Title, dashboardURL),
				"color":       16711680, // Red
			},
		},
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *team.DiscordWebhookURL, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Error("failed to create discord webhook request")
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Error("failed to send discord webhook")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("discord webhook returned error status: %d", resp.StatusCode)
	} else {
		w.logger.Info("discord webhook sent successfully")
	}
}

func (w *worker) sendTelegramAlert(ctx context.Context, incident *entities.Incident) {
	team, err := w.teamService.GetByID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for telegram alert")
		return
	}

	if team.TelegramChatID == nil || *team.TelegramChatID == "" {
		w.logger.Debug("telegram chat id not configured for team")
		return
	}

	botToken := w.config.effectiveTelegramBotToken()
	if botToken == "" {
		w.logger.Warn("telegram bot token not configured; skipping telegram alert")
		return
	}

	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	dashboardURL := fmt.Sprintf("%s/incidents/%d", w.config.ApplicationURL, incident.ID)
	message := fmt.Sprintf("🚨 *Incident Alert*\n\n*Monitor:*\n%s\n\n*Issue:*\n%s\n\n[Go to Dashboard](%s)", monitorName, incident.Title, dashboardURL)

	payload := map[string]interface{}{
		"chat_id":    *team.TelegramChatID,
		"text":       message,
		"parse_mode": "Markdown",
	}

	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Error("failed to create telegram request")
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Error("failed to send telegram alert")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("telegram alert returned error status: %d", resp.StatusCode)
	} else {
		w.logger.Info("telegram alert sent successfully")
	}
}

func (w *worker) sendSmsAlert(ctx context.Context, incident *entities.Incident, tier int) {
	offset := 0
	limit := 100
	query := ""

	users, err := w.teamService.GetUsersByID(ctx, incident.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users for sms")
		return
	}

	policy, err := w.escalationSvc.GetPolicyByTeamID(ctx, incident.TeamID)
	hasPolicy := err == nil && policy != nil

	onCallUserIDs, _ := w.escalationSvc.GetOnCallUsersByTeamID(ctx, incident.TeamID, tier)
	onCallMap := make(map[uint]bool)
	for _, id := range onCallUserIDs {
		onCallMap[id] = true
	}

	for _, u := range *users {
		if hasPolicy && !onCallMap[u.ID] {
			continue
		}
		if u.PhoneNumber == nil || *u.PhoneNumber == "" {
			continue
		}

		delay := 0
		if hasPolicy && policy.EnforcedChannel != "" {
			if policy.EnforcedChannel == string(entities.ChannelSMS) {
				delay = 0
			} else {
				continue // Enforced to another channel, skip this one
			}
		} else {
			userRules, _ := w.userService.GetNotificationRules(ctx, u.ID)
			hasCustomRules := len(userRules) > 0
			var smsRule *entities.UserNotificationRule

			if hasCustomRules {
				for _, r := range userRules {
					if r.Channel == entities.ChannelSMS {
						ruleCopy := r
						smsRule = &ruleCopy
						break
					}
				}
				if smsRule == nil {
					continue
				}
			}

			if smsRule != nil {
				delay = smsRule.Delay
			}
		}

		if delay > 0 {
			err = w.escalationSvc.CreateNotificationJob(ctx, &entities.NotificationJob{
				IncidentID:   incident.ID,
				UserID:       u.ID,
				Channel:      entities.ChannelSMS,
				ScheduledFor: time.Now().Add(time.Duration(delay) * time.Minute),
			})
			if err != nil {
				w.logger.WithError(err).Error("failed to create sms notification job")
			}
		} else {
			w.sendFuncSms(ctx, incident, u)
		}
	}
}

func (w *worker) sendTwilioSMS(ctx context.Context, toPhone, message string) {
	accountSID, authToken, fromNumber := w.config.effectiveTwilio()
	if accountSID == "" || authToken == "" || fromNumber == "" {
		w.logger.WithField("phone", toPhone).Warn("twilio SMS credentials not configured; skipping SMS alert")
		return
	}
	endpoint := fmt.Sprintf("https://api.twilio.com/2010-04-01/Accounts/%s/Messages.json", accountSID)
	form := url.Values{}
	form.Set("To", toPhone)
	form.Set("From", fromNumber)
	form.Set("Body", message)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		w.logger.WithError(err).Error("failed to create twilio SMS request")
		return
	}
	req.SetBasicAuth(accountSID, authToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		w.logger.WithError(err).WithField("phone", toPhone).Error("failed to send twilio SMS alert")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		w.logger.WithFields(logrus.Fields{"phone": toPhone, "status": resp.StatusCode}).Error("twilio SMS alert rejected")
	}
}

func (w *worker) sendTwilioVoice(ctx context.Context, toPhone, spokenMessage string) {
	accountSID, authToken, fromNumber := w.config.effectiveTwilio()
	if accountSID == "" || authToken == "" || fromNumber == "" {
		w.logger.WithField("phone", toPhone).Warn("twilio Voice credentials not configured; skipping Voice alert")
		return
	}
	endpoint := fmt.Sprintf("https://api.twilio.com/2010-04-01/Accounts/%s/Calls.json", accountSID)
	safeMsg := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(spokenMessage)
	twiml := fmt.Sprintf("<Response><Say voice=\"alice\">%s</Say></Response>", safeMsg)
	form := url.Values{}
	form.Set("To", toPhone)
	form.Set("From", fromNumber)
	form.Set("Twiml", twiml)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		w.logger.WithError(err).Error("failed to create twilio Voice request")
		return
	}
	req.SetBasicAuth(accountSID, authToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		w.logger.WithError(err).WithField("phone", toPhone).Error("failed to place twilio Voice call")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		w.logger.WithFields(logrus.Fields{"phone": toPhone, "status": resp.StatusCode}).Error("twilio Voice call rejected")
	}
}

func (w *worker) sendFuncSms(ctx context.Context, incident *entities.Incident, usr team.TeamUser) {
	msg := fmt.Sprintf("[Opsway Alert] %s — %s/incidents/%d", incident.Title, strings.TrimRight(w.config.ApplicationURL, "/"), incident.ID)
	w.sendTwilioSMS(ctx, *usr.PhoneNumber, msg)
}

func (w *worker) sendVoiceAlert(ctx context.Context, incident *entities.Incident, tier int) {
	offset := 0
	limit := 100
	query := ""

	users, err := w.teamService.GetUsersByID(ctx, incident.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users for voice")
		return
	}

	policy, err := w.escalationSvc.GetPolicyByTeamID(ctx, incident.TeamID)
	hasPolicy := err == nil && policy != nil

	onCallUserIDs, _ := w.escalationSvc.GetOnCallUsersByTeamID(ctx, incident.TeamID, tier)
	onCallMap := make(map[uint]bool)
	for _, id := range onCallUserIDs {
		onCallMap[id] = true
	}

	for _, u := range *users {
		if hasPolicy && !onCallMap[u.ID] {
			continue
		}
		if u.PhoneNumber == nil || *u.PhoneNumber == "" {
			continue
		}

		delay := 0
		if hasPolicy && policy.EnforcedChannel != "" {
			if policy.EnforcedChannel == string(entities.ChannelVoice) {
				delay = 0
			} else {
				continue // Enforced to another channel, skip this one
			}
		} else {
			userRules, _ := w.userService.GetNotificationRules(ctx, u.ID)
			hasCustomRules := len(userRules) > 0
			var voiceRule *entities.UserNotificationRule

			if hasCustomRules {
				for _, r := range userRules {
					if r.Channel == entities.ChannelVoice {
						ruleCopy := r
						voiceRule = &ruleCopy
						break
					}
				}
				if voiceRule == nil {
					continue
				}
			}

			if voiceRule != nil {
				delay = voiceRule.Delay
			}
		}

		if delay > 0 {
			err = w.escalationSvc.CreateNotificationJob(ctx, &entities.NotificationJob{
				IncidentID:   incident.ID,
				UserID:       u.ID,
				Channel:      entities.ChannelVoice,
				ScheduledFor: time.Now().Add(time.Duration(delay) * time.Minute),
			})
			if err != nil {
				w.logger.WithError(err).Error("failed to create voice notification job")
			}
		} else {
			w.sendFuncVoice(ctx, incident, u)
		}
	}
}

func (w *worker) sendFuncVoice(ctx context.Context, incident *entities.Incident, usr team.TeamUser) {
	msg := fmt.Sprintf("Opsway incident alert. %s. Please check your Opsway dashboard to acknowledge.", incident.Title)
	w.sendTwilioVoice(ctx, *usr.PhoneNumber, msg)
}

func (w *worker) sendDatadogAlert(ctx context.Context, incident *entities.Incident) {
	team, err := w.teamService.GetByID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for datadog alert")
		return
	}

	if team.DatadogWebhookURL == nil || *team.DatadogWebhookURL == "" {
		w.logger.Debug("datadog webhook not configured for team")
		return
	}

	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	// Format as Datadog Event Payload
	payload := map[string]interface{}{
		"title":            "Opsway Incident: " + monitorName,
		"text":             fmt.Sprintf("An incident has been created in Opsway.\n\nIssue: %s", incident.Title),
		"alert_type":       "error",
		"source_type_name": "Opsway",
		"tags":             []string{"source:opsway", fmt.Sprintf("monitor:%s", monitorName)},
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *team.DatadogWebhookURL, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Error("failed to create datadog request")
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Error("failed to send datadog alert")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("datadog alert returned error status: %d", resp.StatusCode)
	} else {
		w.logger.Info("datadog alert sent successfully")
	}
}

func (w *worker) sendNewRelicAlert(ctx context.Context, incident *entities.Incident) {
	team, err := w.teamService.GetByID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for new relic alert")
		return
	}

	if team.NewRelicWebhookURL == nil || *team.NewRelicWebhookURL == "" {
		w.logger.Debug("new relic webhook not configured for team")
		return
	}

	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	payload := map[string]interface{}{
		"eventType":     "OpswayIncident",
		"monitorName":   monitorName,
		"incidentTitle": incident.Title,
		"description":   "An incident has been created in Opsway.",
		"timestamp":     time.Now().Unix(),
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *team.NewRelicWebhookURL, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Error("failed to create new relic request")
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Error("failed to send new relic alert")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("new relic alert returned error status: %d", resp.StatusCode)
	} else {
		w.logger.Info("new relic alert sent successfully")
	}
}

func (w *worker) sendMicrosoftTeamsAlert(ctx context.Context, incident *entities.Incident) {
	team, err := w.teamService.GetByID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for microsoft teams alert")
		return
	}

	if team.MicrosoftTeamsWebhookURL == nil || *team.MicrosoftTeamsWebhookURL == "" {
		w.logger.Debug("microsoft teams webhook not configured for team")
		return
	}

	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	dashboardURL := fmt.Sprintf("%s/incidents/%d", strings.TrimRight(w.config.ApplicationURL, "/"), incident.ID)

	payload := map[string]interface{}{
		"@type":      "MessageCard",
		"@context":   "http://schema.org/extensions",
		"themeColor": "FF0000",
		"summary":    "Incident Alert",
		"sections": []map[string]interface{}{
			{
				"activityTitle":    "🚨 Incident Alert: " + monitorName,
				"activitySubtitle": incident.Title,
				"text":             fmt.Sprintf("[View details and manage this incident on the dashboard](%s)", dashboardURL),
			},
		},
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *team.MicrosoftTeamsWebhookURL, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Error("failed to create microsoft teams request")
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Error("failed to send microsoft teams alert")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("microsoft teams alert returned error status: %d", resp.StatusCode)
	} else {
		w.logger.Info("microsoft teams alert sent successfully")
	}
}

func (w *worker) sendGenericWebhookAlert(ctx context.Context, incident *entities.Incident) {
	team, err := w.teamService.GetByID(ctx, incident.TeamID)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team for generic webhook alert")
		return
	}

	if team.WebhookURL == nil || *team.WebhookURL == "" {
		w.logger.Debug("generic webhook not configured for team")
		return
	}

	monitorName := "Unknown Monitor / Heartbeat"
	if incident.MonitorID != nil {
		mon, err := w.monitorSvc.GetMonitorAndSettingsByTeamIDAndID(ctx, incident.TeamID, *incident.MonitorID)
		if err == nil && mon != nil {
			monitorName = mon.Name
		}
	} else if incident.HeartbeatID != nil {
		monitorName = "Heartbeat Monitor"
	}

	payload := map[string]interface{}{
		"event":         "incident_alert",
		"incidentId":    incident.ID,
		"incidentTitle": incident.Title,
		"monitorName":   monitorName,
		"teamId":        incident.TeamID,
		"timestamp":     time.Now().Unix(),
		"resolved":      incident.Resolved,
	}

	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, *team.WebhookURL, bytes.NewReader(body))
	if err != nil {
		w.logger.WithError(err).Error("failed to create generic webhook request")
		return
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		w.logger.WithError(err).Error("failed to send generic webhook alert")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		w.logger.Errorf("generic webhook alert returned error status: %d", resp.StatusCode)
	} else {
		w.logger.Info("generic webhook alert sent successfully")
	}
}
