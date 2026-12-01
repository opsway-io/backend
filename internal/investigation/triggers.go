package investigation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/gorm"
)

type AgentEventRequest struct {
	TeamID         uint                   `json:"teamId"`
	Product        entities.ProductSlug   `json:"product"`     // "monitoring", "log_search", "pantomath", "schedule", "platform", "webhook"
	TriggerType    string                 `json:"triggerType"` // e.g. "logs.error_count_threshold", "pantomath.post_deploy_check", "schedule.health_audit"
	TriggerRuleID  *uint                  `json:"triggerRuleId,omitempty"`
	TriggerSource  string                 `json:"triggerSource,omitempty"`
	ServiceName    string                 `json:"serviceName"`
	Title          string                 `json:"title"`
	Summary        string                 `json:"summary"`
	UserPrompt     string                 `json:"userPrompt,omitempty"`
	CreateIncident bool                   `json:"createIncident,omitempty"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
	Force          bool                   `json:"force,omitempty"`
	Sync           bool                   `json:"-"`
}

type TriggerTypeMeta struct {
	Product                entities.ProductSlug `json:"product"`
	TriggerType            string               `json:"triggerType"`
	Name                   string               `json:"name"`
	Description            string               `json:"description"`
	DefaultThreshold       float64              `json:"defaultThreshold"`
	DefaultWindowSeconds   int                  `json:"defaultWindowSeconds"`
	DefaultCooldownMinutes int                  `json:"defaultCooldownMinutes"`
	SupportsThreshold      bool                 `json:"supportsThreshold"`
	SupportsWindow         bool                 `json:"supportsWindow"`
	SupportsPattern        bool                 `json:"supportsPattern"`
	PatternLabel           string               `json:"patternLabel,omitempty"`
	PatternPlaceholder     string               `json:"patternPlaceholder,omitempty"`
	SupportsSchedule       bool                 `json:"supportsSchedule"`
	DefaultScheduleCron    string               `json:"defaultScheduleCron,omitempty"`
	DefaultCustomPrompt    string               `json:"defaultCustomPrompt,omitempty"`
	DefaultCreateIncident  bool                 `json:"defaultCreateIncident"`
}

// GetTriggerCatalog returns the canonical cross-product catalog of all autonomous agent triggers.
func GetTriggerCatalog() []TriggerTypeMeta {
	return []TriggerTypeMeta{
		// 1. Monitoring
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.target_down",
			Name:                   "Target Down & Probe Outage",
			Description:            "Automatically investigate confirmed multi-location uptime probe outages (HTTP, TCP, DNS, ICMP, DB).",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   180,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			DefaultCreateIncident:  true,
		},
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.assertion_failed",
			Name:                   "Multi-Step & Browser Assertion Breach",
			Description:            "Investigate HTTP status, JSON schema, header, response time, or Playwright synthetic step assertion failures.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   180,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			DefaultCreateIncident:  true,
		},
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.latency_anomaly",
			Name:                   "Forecaster Latency Anomaly Streak",
			Description:            "Trigger agent triage when Forecaster IsolationForest detects sustained anomalous response times.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			DefaultCreateIncident:  true,
		},
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.heartbeat_missed",
			Name:                   "Cron / Worker Heartbeat Missed",
			Description:            "Investigate missed scheduled cron jobs, backup pipelines, or background queue worker heartbeats.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 30,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  true,
		},
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.ssl_expiry",
			Name:                   "SSL/TLS Expiry & Handshake Diagnostics",
			Description:            "Diagnose expiring or invalid TLS certificates, cert-manager renewal failures, and deprecated TLS versions.",
			DefaultThreshold:       7,
			DefaultWindowSeconds:   3600,
			DefaultCooldownMinutes: 360,
			SupportsThreshold:      true,
			SupportsWindow:         false,
			DefaultCustomPrompt:    "Check Kubernetes cert-manager / Ingress manifests via Agent Context and recent ingress/acme logs.",
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.incident_escalated",
			Name:                   "Unacknowledged Incident On-Call Escalation",
			Description:            "Run root-cause triage automatically when an incident goes unacknowledged and escalates to the next on-call tier.",
			DefaultThreshold:       2,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 30,
			SupportsThreshold:      true,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.maintenance_completed",
			Name:                   "Post-Maintenance Health Verification",
			Description:            "Verify monitor probe timings and error logs automatically when a scheduled maintenance window concludes.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 30,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCustomPrompt:    "Verify post-maintenance service health: check probe latencies and ensure no new ERROR logs appeared.",
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductMonitoring,
			TriggerType:            "monitoring.changelog_published",
			Name:                   "Release Changelog Post-Deploy Check",
			Description:            "Run an automated post-release health check whenever a new release changelog entry is published.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 30,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},

		// 2. Log Search
		{
			Product:                entities.ProductLogSearch,
			TriggerType:            "logs.error_count_threshold",
			Name:                   "Error Log Spike (>= N ERRORs / Window)",
			Description:            "Trigger standalone or incident-backed log triage when a service emits N or more ERROR/FATAL logs.",
			DefaultThreshold:       25,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductLogSearch,
			TriggerType:            "logs.error_rate_spike",
			Name:                   "High Error Rate Surge (> X% / Window)",
			Description:            "Trigger investigation when a service's error ratio exceeds X% over the evaluation window.",
			DefaultThreshold:       5,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductLogSearch,
			TriggerType:            "logs.pattern_match",
			Name:                   "Critical Log Pattern (OOM / Panic / Deadlock)",
			Description:            "Immediately investigate when critical crash, security, or database error signatures appear in logs.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			SupportsPattern:        true,
			PatternLabel:           "Regex / Crash Signature Pattern",
			PatternPlaceholder:     "OOMKilled|panic:|SQLSTATE 53300|deadlock",
			DefaultCreateIncident:  true,
		},
		{
			Product:                entities.ProductLogSearch,
			TriggerType:            "logs.saved_query_threshold",
			Name:                   "Custom Search / Saved Query Threshold",
			Description:            "Evaluate any Log Search query filter every minute and trigger an agent when matching events exceed threshold.",
			DefaultThreshold:       10,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			SupportsPattern:        true,
			PatternLabel:           "Log Search Query Filter",
			PatternPlaceholder:     `level=ERROR "connection refused" OR status>=502`,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductLogSearch,
			TriggerType:            "logs.volume_spike",
			Name:                   "Runaway Log Volume / Quota Burn Surge",
			Description:            "Detect noisy services emitting excessive total log events in a short window before ingestion quotas are exhausted.",
			DefaultThreshold:       5000,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 60,
			SupportsThreshold:      true,
			SupportsWindow:         true,
			DefaultCustomPrompt:    "Identify the noisy log patterns driving the volume surge and recommend drop filters or log level fixes.",
			DefaultCreateIncident:  false,
		},

		// 3. Agent Context (Pantomath)
		{
			Product:                entities.ProductPantomath,
			TriggerType:            "pantomath.post_deploy_check",
			Name:                   "Post-Deploy / Git Push Regression Check",
			Description:            "Correlate new errors and probe latency shifts after a repository push, GitHub deployment, or release.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 30,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductPantomath,
			TriggerType:            "pantomath.ci_workflow_failed",
			Name:                   "CI/CD Workflow or Deployment Failure",
			Description:            "Diagnose failed GitHub Actions workflows or deployment rollouts against recent code changes and logs.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductPantomath,
			TriggerType:            "pantomath.infra_drift_detected",
			Name:                   "Kubernetes / GitOps Manifest Change Check",
			Description:            "Verify workload health and pod logs when Kubernetes, Helm, or Flux manifests change during context sync.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 30,
			SupportsThreshold:      true,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductPantomath,
			TriggerType:            "pantomath.sync_failure",
			Name:                   "Context Repository / Connector Sync Failure",
			Description:            "Investigate and alert when Agent Context fails to clone, authenticate, or index a repository or connector.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 60,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},

		// 4. Scheduled & Recurring Routines
		{
			Product:                entities.ProductSchedule,
			TriggerType:            "schedule.health_audit",
			Name:                   "Daily Morning SRE Health & Log Audit",
			Description:            "Proactively audit active incidents, probe latency trends, and top error logs across services on a cron schedule.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 60,
			SupportsSchedule:       true,
			DefaultScheduleCron:    "0 8 * * *",
			DefaultCustomPrompt:    "Audit active incidents, probe latencies, and top error summaries across services. Highlight top reliability risks.",
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductSchedule,
			TriggerType:            "schedule.slo_review",
			Name:                   "Weekly Reliability & Hygiene Review",
			Description:            "Weekly synthesis of recurring incidents, flaky monitors, SSL expiries, and noisy log services.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 120,
			SupportsSchedule:       true,
			DefaultScheduleCron:    "0 9 * * 1",
			DefaultCustomPrompt:    "Review recurring incidents, latency anomalies, and error log trends from the past week and propose concrete hygiene actions.",
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductSchedule,
			TriggerType:            "schedule.cron",
			Name:                   "Custom Scheduled Agent Routine",
			Description:            "Run any custom autonomous investigation or operational check on a 5-field UTC cron expression or @macro.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 30,
			SupportsSchedule:       true,
			DefaultScheduleCron:    "0 */6 * * *",
			DefaultCustomPrompt:    "Inspect service health, recent logs, and deployment dependencies.",
			DefaultCreateIncident:  false,
		},

		// 5. Platform / Suite Governance
		{
			Product:                entities.ProductPlatform,
			TriggerType:            "platform.quota_spike",
			Name:                   "Suite Quota & Overage Burn Diagnosis",
			Description:            "Automatically identify top runaway services or monitors when workspace usage enters Warning (80%+), Grace, or Throttled state.",
			DefaultThreshold:       80,
			DefaultWindowSeconds:   3600,
			DefaultCooldownMinutes: 360,
			SupportsThreshold:      true,
			SupportsWindow:         false,
			DefaultCustomPrompt:    "Identify the service or monitor driving excessive quota consumption and recommend drop filters, probe intervals, or rate limits.",
			DefaultCreateIncident:  false,
		},

		// 6. External Webhooks & ChatOps
		{
			Product:                entities.ProductWebhook,
			TriggerType:            "webhook.custom_alert",
			Name:                   "Inbound Agent Event API (/agent-events)",
			Description:            "Trigger investigations from CI/CD, ArgoCD, K8s Event Exporter, or custom scripts using a Team API Key.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 5,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductWebhook,
			TriggerType:            "webhook.github_deployment",
			Name:                   "GitHub Deployments, Actions & Releases",
			Description:            "Trigger post-deploy checks or CI failure root-cause analysis from native GitHub webhooks (/v1/webhooks/github/:teamId).",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 10,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  false,
		},
		{
			Product:                entities.ProductWebhook,
			TriggerType:            "webhook.sentry_issue",
			Name:                   "Sentry Issue & Error Spike Webhook",
			Description:            "Correlate unhandled Sentry exceptions with Pantomath code AST and cluster logs (/v1/webhooks/sentry/:teamId).",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  true,
		},
		{
			Product:                entities.ProductWebhook,
			TriggerType:            "webhook.gitops_sync",
			Name:                   "Flux CD / ArgoCD / Grafana GitOps Webhook",
			Description:            "Investigate Flux Kustomization/HelmRelease reconciliation failures or Grafana Unified Alerts (/v1/webhooks/gitops/:teamId).",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  true,
		},
		{
			Product:                entities.ProductWebhook,
			TriggerType:            "webhook.alertmanager",
			Name:                   "Prometheus Alertmanager / CloudWatch / APM",
			Description:            "Control autonomous triage for inbound Prometheus, AWS CloudWatch, Datadog, and New Relic alert webhooks.",
			DefaultThreshold:       1,
			DefaultWindowSeconds:   300,
			DefaultCooldownMinutes: 15,
			SupportsThreshold:      false,
			SupportsWindow:         false,
			DefaultCreateIncident:  true,
		},
	}
}

// NormalizeTriggerType maps legacy or shorthand trigger type identifiers onto canonical slugs.
func NormalizeTriggerType(product entities.ProductSlug, raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToUpper(trimmed) {
	case "ERROR_SPIKE", "ERROR_COUNT", "ERROR_COUNT_THRESHOLD":
		return "logs.error_count_threshold"
	case "ERROR_RATE", "ERROR_RATE_SPIKE":
		return "logs.error_rate_spike"
	case "PATTERN_MATCH":
		return "logs.pattern_match"
	case "SAVED_QUERY", "QUERY_THRESHOLD", "SAVED_QUERY_THRESHOLD":
		return "logs.saved_query_threshold"
	case "VOLUME_SPIKE":
		return "logs.volume_spike"
	case "TARGET_DOWN":
		return "monitoring.target_down"
	case "LATENCY_ANOMALY", "ANOMALY":
		return "monitoring.latency_anomaly"
	case "HEARTBEAT_MISSED", "HEARTBEAT":
		return "monitoring.heartbeat_missed"
	case "SSL_EXPIRY", "TLS_EXPIRY":
		return "monitoring.ssl_expiry"
	case "POST_DEPLOY", "POST_DEPLOY_CHECK":
		return "pantomath.post_deploy_check"
	case "CRON", "SCHEDULE":
		return "schedule.cron"
	}
	if trimmed == "" {
		switch product {
		case entities.ProductMonitoring:
			return "monitoring.target_down"
		case entities.ProductLogSearch:
			return "logs.error_count_threshold"
		case entities.ProductPantomath:
			return "pantomath.post_deploy_check"
		case entities.ProductSchedule:
			return "schedule.cron"
		case entities.ProductPlatform:
			return "platform.quota_spike"
		default:
			return "webhook.custom_alert"
		}
	}
	return trimmed
}

// MatchesServiceFilter returns true when filter is empty/"*" or when serviceName matches any
// comma-separated entry (case-insensitive exact or filepath-style '*' glob match).
func MatchesServiceFilter(filter string, serviceName string) bool {
	trimmedFilter := strings.TrimSpace(filter)
	if trimmedFilter == "" || trimmedFilter == "*" {
		return true
	}
	svc := strings.ToLower(strings.TrimSpace(serviceName))
	if svc == "" {
		return false
	}
	for _, token := range strings.Split(trimmedFilter, ",") {
		pat := strings.ToLower(strings.TrimSpace(token))
		if pat == "" || pat == "*" {
			return true
		}
		if pat == svc {
			return true
		}
		if strings.Contains(pat, "*") {
			if ok, err := filepath.Match(pat, svc); err == nil && ok {
				return true
			}
		}
	}
	return false
}

func (s *serviceImpl) isUnderActiveMaintenance(ctx context.Context, teamID uint, monitorID *uint) bool {
	if s.db == nil {
		return false
	}
	now := time.Now()
	var active []entities.Maintenance
	if err := s.db.WithContext(ctx).
		Preload("Monitors").
		Where(`team_id = ? AND start <= ? AND "end" >= ?`, teamID, now, now).
		Find(&active).Error; err != nil {
		return false
	}
	for _, m := range active {
		if len(m.Monitors) == 0 {
			return true // Team-wide maintenance window
		}
		if monitorID != nil {
			for _, mon := range m.Monitors {
				if mon.ID == *monitorID {
					return true
				}
			}
		}
	}
	return false
}

func (s *serviceImpl) ListTriggerRules(ctx context.Context, teamID uint) ([]entities.AgentTriggerRule, error) {
	var rules []entities.AgentTriggerRule
	if err := s.db.WithContext(ctx).Where("team_id = ?", teamID).Order("product asc, id asc").Find(&rules).Error; err != nil {
		return nil, err
	}

	if len(rules) == 0 {
		defaults := defaultTriggerRulesForTeam(teamID)
		for i := range defaults {
			_ = s.db.WithContext(ctx).Create(&defaults[i]).Error
		}
		rules = defaults
	} else {
		// Normalize any legacy uppercase triggerType strings saved by older UI clients
		for i := range rules {
			norm := NormalizeTriggerType(rules[i].Product, rules[i].TriggerType)
			if norm != rules[i].TriggerType {
				rules[i].TriggerType = norm
				_ = s.db.WithContext(ctx).Model(&entities.AgentTriggerRule{}).Where("id = ?", rules[i].ID).Update("trigger_type", norm).Error
			}
		}
	}
	return rules, nil
}

func defaultTriggerRulesForTeam(teamID uint) []entities.AgentTriggerRule {
	return []entities.AgentTriggerRule{
		{
			TeamID:          teamID,
			Product:         entities.ProductMonitoring,
			TriggerType:     "monitoring.target_down",
			Name:            "Target Down & Assertion Failures",
			Description:     "Automatically investigate confirmed uptime probe failures and HTTP assertion breaches.",
			Enabled:         true,
			Threshold:       1,
			WindowSeconds:   180,
			CooldownMinutes: 15,
			CreateIncident:  true,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductMonitoring,
			TriggerType:     "monitoring.latency_anomaly",
			Name:            "Latency Anomaly Streak",
			Description:     "Trigger agent triage when Forecaster detects sustained anomalous probe latencies.",
			Enabled:         false,
			Threshold:       1,
			WindowSeconds:   300,
			CooldownMinutes: 15,
			CreateIncident:  true,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductMonitoring,
			TriggerType:     "monitoring.heartbeat_missed",
			Name:            "Cron & Worker Heartbeat Missed",
			Description:     "Investigate missed scheduled jobs, backups, or background worker heartbeats.",
			Enabled:         false,
			Threshold:       1,
			WindowSeconds:   300,
			CooldownMinutes: 30,
			CreateIncident:  true,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductLogSearch,
			TriggerType:     "logs.error_count_threshold",
			Name:            "Error Log Spike (>= 25 ERRORs / 5m)",
			Description:     "Trigger standalone log triage when a service emits 25 or more ERROR/FATAL logs within 5 minutes.",
			Enabled:         true,
			Threshold:       25,
			WindowSeconds:   300,
			CooldownMinutes: 15,
			CreateIncident:  false,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductLogSearch,
			TriggerType:     "logs.error_rate_spike",
			Name:            "High Error Rate (> 5% / 5m)",
			Description:     "Trigger investigation when a service's error rate exceeds 5% over a 5-minute window.",
			Enabled:         false,
			Threshold:       5,
			WindowSeconds:   300,
			CooldownMinutes: 15,
			CreateIncident:  false,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductLogSearch,
			TriggerType:     "logs.pattern_match",
			Name:            "Critical Pattern (OOM / Panic / Deadlock)",
			Description:     "Immediately investigate when critical crash signatures appear in application logs.",
			Enabled:         true,
			Threshold:       1,
			WindowSeconds:   300,
			Pattern:         "OOMKilled|panic:|SQLSTATE 53300|deadlock",
			CooldownMinutes: 15,
			CreateIncident:  true,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductPantomath,
			TriggerType:     "pantomath.post_deploy_check",
			Name:            "Post-Deploy Regression Check",
			Description:     "Correlate new errors and latency shifts after a repository push or deployment.",
			Enabled:         false,
			Threshold:       1,
			WindowSeconds:   300,
			CooldownMinutes: 30,
			CreateIncident:  false,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductSchedule,
			TriggerType:     "schedule.health_audit",
			Name:            "Daily Morning SRE Health Audit",
			Description:     "Run a proactive daily morning check across monitors, logs, and recent deployments.",
			Enabled:         false,
			Threshold:       1,
			WindowSeconds:   300,
			ScheduleCron:    "0 8 * * *",
			CustomPrompt:    "Audit active incidents, probe latencies, and top error summaries across services. Highlight top reliability risks.",
			CooldownMinutes: 60,
			CreateIncident:  false,
		},
		{
			TeamID:          teamID,
			Product:         entities.ProductPlatform,
			TriggerType:     "platform.quota_spike",
			Name:            "Quota Burn & Runaway Consumer Triage",
			Description:     "Diagnose top noisy services or monitors when workspace usage enters Warning (80%+) or Throttled state.",
			Enabled:         false,
			Threshold:       80,
			WindowSeconds:   3600,
			CooldownMinutes: 360,
			CreateIncident:  false,
		},
	}
}

func (s *serviceImpl) ListActiveTriggerRulesByProduct(ctx context.Context, product entities.ProductSlug) ([]entities.AgentTriggerRule, error) {
	var rules []entities.AgentTriggerRule
	q := s.db.WithContext(ctx).Where("enabled = ?", true)
	if product != "" {
		q = q.Where("product = ?", product)
	}
	if err := q.Order("team_id asc, id asc").Find(&rules).Error; err != nil {
		return nil, err
	}
	for i := range rules {
		rules[i].TriggerType = NormalizeTriggerType(rules[i].Product, rules[i].TriggerType)
	}
	return rules, nil
}

func (s *serviceImpl) CreateTriggerRule(ctx context.Context, rule *entities.AgentTriggerRule) (*entities.AgentTriggerRule, error) {
	rule.TriggerType = NormalizeTriggerType(rule.Product, rule.TriggerType)
	if rule.Product == entities.ProductSchedule || strings.HasPrefix(rule.TriggerType, "schedule.") {
		rule.Product = entities.ProductSchedule
		if strings.TrimSpace(rule.ScheduleCron) == "" {
			rule.ScheduleCron = "0 8 * * *"
		}
		if err := ValidateCronExpression(rule.ScheduleCron); err != nil {
			return nil, err
		}
	}
	if rule.WindowSeconds <= 0 {
		rule.WindowSeconds = 300
	}
	if rule.CooldownMinutes < 0 {
		rule.CooldownMinutes = 15
	}
	if err := s.db.WithContext(ctx).Create(rule).Error; err != nil {
		return nil, err
	}
	return rule, nil
}

func (s *serviceImpl) UpdateTriggerRule(ctx context.Context, teamID uint, ruleID uint, incoming *entities.AgentTriggerRule) (*entities.AgentTriggerRule, error) {
	var existing entities.AgentTriggerRule
	if err := s.db.WithContext(ctx).Where("id = ? AND team_id = ?", ruleID, teamID).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if incoming.Name != "" {
		existing.Name = incoming.Name
	}
	if incoming.TriggerType != "" {
		existing.TriggerType = NormalizeTriggerType(existing.Product, incoming.TriggerType)
	}
	existing.Description = incoming.Description
	existing.Enabled = incoming.Enabled
	existing.ServiceFilter = incoming.ServiceFilter
	existing.Threshold = incoming.Threshold
	if incoming.WindowSeconds > 0 {
		existing.WindowSeconds = incoming.WindowSeconds
	}
	existing.Pattern = incoming.Pattern
	if incoming.ScheduleCron != "" || existing.Product == entities.ProductSchedule {
		if strings.TrimSpace(incoming.ScheduleCron) != "" {
			if err := ValidateCronExpression(incoming.ScheduleCron); err != nil {
				return nil, err
			}
			existing.ScheduleCron = strings.TrimSpace(incoming.ScheduleCron)
		}
	}
	existing.CustomPrompt = incoming.CustomPrompt
	if incoming.CooldownMinutes >= 0 {
		existing.CooldownMinutes = incoming.CooldownMinutes
	}
	existing.CreateIncident = incoming.CreateIncident
	existing.RemediationLevelOverride = incoming.RemediationLevelOverride

	if err := s.db.WithContext(ctx).Save(&existing).Error; err != nil {
		return nil, err
	}
	return &existing, nil
}

func (s *serviceImpl) DeleteTriggerRule(ctx context.Context, teamID uint, ruleID uint) error {
	return s.db.WithContext(ctx).Where("id = ? AND team_id = ?", ruleID, teamID).Delete(&entities.AgentTriggerRule{}).Error
}

func (s *serviceImpl) TriggerFromEvent(ctx context.Context, req AgentEventRequest) (*entities.IncidentInvestigation, error) {
	if req.TeamID == 0 {
		return nil, errors.New("teamId is required")
	}
	if req.Product == "" {
		req.Product = entities.ProductWebhook
	}
	req.TriggerType = NormalizeTriggerType(req.Product, req.TriggerType)

	serviceName := strings.TrimSpace(req.ServiceName)
	if serviceName == "" {
		serviceName = "unknown-service"
	}

	agentCfg, err := s.GetAgentConfig(ctx, req.TeamID)
	if err != nil {
		return nil, err
	}
	if !agentCfg.Enabled && !req.Force {
		return nil, nil
	}

	// Suppress non-forced automated triggers during active team-wide maintenance windows
	if !req.Force && req.TriggerType != "monitoring.maintenance_completed" && s.isUnderActiveMaintenance(ctx, req.TeamID, nil) {
		return nil, nil
	}

	// Load matched rule by ID or auto-resolve by (team_id, product, trigger_type, service_filter)
	var rule *entities.AgentTriggerRule
	if req.TriggerRuleID != nil && *req.TriggerRuleID > 0 {
		var r entities.AgentTriggerRule
		if err := s.db.WithContext(ctx).Where("id = ? AND team_id = ?", *req.TriggerRuleID, req.TeamID).First(&r).Error; err == nil {
			rule = &r
			if !r.Enabled && !req.Force {
				return nil, nil
			}
			if !req.Force && !MatchesServiceFilter(r.ServiceFilter, serviceName) {
				return nil, nil
			}
		}
	} else {
		var candidateRules []entities.AgentTriggerRule
		_ = s.db.WithContext(ctx).
			Where("team_id = ? AND trigger_type = ?", req.TeamID, req.TriggerType).
			Order("id asc").
			Find(&candidateRules).Error
		if len(candidateRules) > 0 {
			for i := range candidateRules {
				if candidateRules[i].Enabled && MatchesServiceFilter(candidateRules[i].ServiceFilter, serviceName) {
					rule = &candidateRules[i]
					idCopy := candidateRules[i].ID
					req.TriggerRuleID = &idCopy
					break
				}
			}
			// If rules exist for this triggerType and none are enabled/matching, respect the user's configuration
			if rule == nil && !req.Force {
				return nil, nil
			}
		} else if !req.Force {
			// Opt-in trigger types that should not auto-fire unless a rule is enabled or Force is set
			switch req.TriggerType {
			case "platform.quota_spike", "monitoring.maintenance_completed", "monitoring.changelog_published", "monitoring.ssl_expiry":
				return nil, nil
			}
		}
	}

	// Gatekeeper for log_search events when no explicit rule override
	if req.Product == entities.ProductLogSearch && !agentCfg.AutoTriggerOnLogSpike && !req.Force {
		return nil, nil
	}

	// Deduplicate in-flight investigations for same team + product + service
	if !req.Force {
		var inFlight int64
		s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
			Where("team_id = ? AND source_product = ? AND service_name = ? AND status IN ?",
				req.TeamID, string(req.Product), serviceName,
				[]entities.InvestigationStatus{entities.InvestigationStatusQueued, entities.InvestigationStatusRunning},
			).Count(&inFlight)
		if inFlight > 0 {
			return nil, nil
		}

		cooldownMins := agentCfg.CooldownMinutes
		if rule != nil && rule.CooldownMinutes >= 0 {
			cooldownMins = rule.CooldownMinutes
		}
		if cooldownMins > 0 {
			cutoff := time.Now().Add(-time.Duration(cooldownMins) * time.Minute)
			var recent int64
			q := s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
				Where("team_id = ? AND source_product = ? AND service_name = ? AND created_at > ?",
					req.TeamID, string(req.Product), serviceName, cutoff)
			if req.TriggerType != "" {
				q = q.Where("trigger_type = ?", req.TriggerType)
			}
			q.Count(&recent)
			if recent > 0 {
				return nil, nil
			}
		}
	}

	// Check & increment managed_agent quota atomically (never bypassable via req.Force)
	effectiveMode, quotaErr := s.reserveManagedQuotaOrFallback(ctx, req.TeamID, agentCfg)
	if quotaErr != nil {
		return nil, quotaErr
	}

	ctxPayload, _ := json.Marshal(map[string]interface{}{
		"product":     req.Product,
		"triggerType": req.TriggerType,
		"title":       req.Title,
		"summary":     req.Summary,
		"serviceName": serviceName,
		"metadata":    req.Metadata,
	})

	triggerSource := strings.TrimSpace(req.TriggerSource)
	if triggerSource == "" {
		switch req.Product {
		case entities.ProductLogSearch:
			triggerSource = "LOG_SPIKE"
		case entities.ProductPantomath:
			triggerSource = "PANTOMATH_DEPLOY"
		case entities.ProductMonitoring:
			triggerSource = "AUTOMATIC"
		case entities.ProductSchedule:
			triggerSource = "SCHEDULED"
		case entities.ProductPlatform:
			triggerSource = "QUOTA_GUARD"
		default:
			triggerSource = "WEBHOOK"
		}
	}

	// Apply per-rule remediation override & effective execution mode
	effectiveCfg := *agentCfg
	effectiveCfg.ExecutionMode = effectiveMode
	if rule != nil && rule.RemediationLevelOverride != "" {
		effectiveCfg.RemediationLevel = rule.RemediationLevelOverride
	}

	startedAt := time.Now().UTC()
	initialStatus := entities.InvestigationStatusQueued
	if req.Sync {
		initialStatus = entities.InvestigationStatusRunning
	}

	var promptParts []string
	if strings.TrimSpace(req.Summary) != "" {
		promptParts = append(promptParts, strings.TrimSpace(req.Summary))
	}
	if strings.TrimSpace(req.UserPrompt) != "" {
		promptParts = append(promptParts, strings.TrimSpace(req.UserPrompt))
	}
	if rule != nil && strings.TrimSpace(rule.CustomPrompt) != "" && strings.TrimSpace(rule.CustomPrompt) != strings.TrimSpace(req.Summary) {
		promptParts = append(promptParts, "Rule Instructions: "+strings.TrimSpace(rule.CustomPrompt))
	}
	var promptHint *string
	if len(promptParts) > 0 {
		combined := strings.Join(promptParts, "\n\n")
		if len(combined) > 4000 {
			combined = combined[:4000]
		}
		promptHint = &combined
	}

	inv := &entities.IncidentInvestigation{
		UUID:               "inv_" + strings.ReplaceAll(uuid.New().String(), "-", "")[:16],
		TeamID:             req.TeamID,
		SourceProduct:      string(req.Product),
		TriggerType:        req.TriggerType,
		TriggerRuleID:      req.TriggerRuleID,
		TriggerContextJSON: string(ctxPayload),
		ServiceName:        serviceName,
		TriggerSource:      triggerSource,
		ExecutionMode:      effectiveCfg.ExecutionMode,
		Status:             initialStatus,
		UserPrompt:         promptHint,
		StartedAt:          startedAt,
	}

	// Persist inv BEFORE creating the optional Incident so rcaWorker's in-flight check sees it immediately.
	if err := s.db.WithContext(ctx).Create(inv).Error; err != nil {
		return nil, err
	}

	if rule != nil {
		_ = s.db.WithContext(ctx).Model(&entities.AgentTriggerRule{}).
			Where("id = ?", rule.ID).
			Update("last_triggered_at", startedAt).Error
	}

	// Optionally create a real Incident if rule or request asks for it
	var linkedIncident *entities.Incident
	shouldCreateIncident := req.CreateIncident || (rule != nil && rule.CreateIncident)
	if shouldCreateIncident && s.incidentService != nil {
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = fmt.Sprintf("[%s] %s on %s", strings.ToUpper(string(req.Product)), req.TriggerType, serviceName)
		}
		desc := strings.TrimSpace(req.Summary)
		incList := []entities.Incident{{
			TeamID:      req.TeamID,
			Title:       title,
			Description: &desc,
			Occurrences: 1,
		}}
		if err := s.incidentService.Create(ctx, &incList); err == nil && len(incList) > 0 && incList[0].ID != 0 {
			linkedIncident = &incList[0]
			idCopy := incList[0].ID
			inv.IncidentID = &idCopy
			_ = s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
				Where("id = ?", inv.ID).
				Update("incident_id", idCopy).Error
		}
	}

	run := func(runCtx context.Context) {
		if effectiveCfg.ExecutionMode == entities.AgentModeByoaWebhook && effectiveCfg.ByoaWebhookURL != nil && *effectiveCfg.ByoaWebhookURL != "" {
			s.executeByoaWebhookFlow(runCtx, inv, linkedIncident, nil, &effectiveCfg)
			return
		}
		s.executeManagedAgentFlow(runCtx, inv, linkedIncident, nil, &effectiveCfg)
	}

	if req.Sync {
		run(ctx)
		var completed entities.IncidentInvestigation
		_ = s.db.WithContext(ctx).
			Preload("Steps", func(db *gorm.DB) *gorm.DB {
				return db.Order("step_index asc")
			}).
			Preload("RemediationActions").
			First(&completed, inv.ID).Error
		return &completed, nil
	}

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), queueWaitTimeout+investigationTimeout)
		defer cancel()
		run(bgCtx)
	}()

	return inv, nil
}
