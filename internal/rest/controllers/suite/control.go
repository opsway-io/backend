package suite

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/netutil"
	"github.com/opsway-io/backend/internal/notification/pager"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
)

type asyncNotificationJob struct {
	handlers   *Handlers
	teamEntity *entities.Team
	teamID     uint
	req        InternalNotificationDispatchRequest
}

var (
	notifQueueOnce sync.Once
	notifQueue     chan asyncNotificationJob
)

func getNotifQueue() chan asyncNotificationJob {
	notifQueueOnce.Do(func() {
		notifQueue = make(chan asyncNotificationJob, 256)
		for i := 0; i < 4; i++ {
			go func() {
				for job := range notifQueue {
					job.handlers.executeNotificationDispatch(context.Background(), job.teamEntity, job.teamID, job.req)
				}
			}()
		}
	})
	return notifQueue
}

type InternalUsageIngestRequest struct {
	TeamID  uint             `json:"teamId"`
	Tenant  string           `json:"tenant"`
	Product string           `json:"product"`
	Metrics map[string]int64 `json:"metrics"`
}

func (h *Handlers) requireInternalControlAuth(c echo.Context) bool {
	authHeader := strings.TrimSpace(c.Request().Header.Get("Authorization"))
	if !strings.HasPrefix(authHeader, "Bearer ") {
		return false
	}
	return h.isInternalKey(strings.TrimPrefix(authHeader, "Bearer "))
}

// isInternalKey accepts any product's own internal key, plus the legacy
// shared key while products migrate to per-product keys.
func (h *Handlers) isInternalKey(token string) bool {
	return h.Products.IsInternalKey(token, h.InternalAgentKey)
}

func parseTenantOrTeamID(teamID uint, tenant string) uint {
	if teamID > 0 {
		return teamID
	}
	t := strings.TrimSpace(tenant)
	if strings.HasPrefix(t, "team_") {
		if parsed, err := strconv.ParseUint(strings.TrimPrefix(t, "team_"), 10, 64); err == nil && parsed > 0 {
			return uint(parsed)
		}
	} else if parsed, err := strconv.ParseUint(t, 10, 64); err == nil && parsed > 0 {
		return uint(parsed)
	}
	return 0
}

// PostInternalUsageIngest receives batched usage increments from standalone product services
// (Monitoring, Log Search, Agent Context, Autonomous Agents) and records them into
// usage_daily_counters so Hub's UsageGuard can evaluate quotas without querying product DBs.
func (h *Handlers) PostInternalUsageIngest(c echo.Context) error {
	if !h.requireInternalControlAuth(c) {
		return echo.ErrUnauthorized
	}
	if h.UsageService == nil {
		return echo.ErrServiceUnavailable
	}

	var req InternalUsageIngestRequest
	if err := json.NewDecoder(c.Request().Body).Decode(&req); err != nil {
		return echo.ErrBadRequest
	}
	teamID := parseTenantOrTeamID(req.TeamID, req.Tenant)
	product := entities.ProductSlug(strings.TrimSpace(req.Product))
	if teamID == 0 || !entities.IsValidProduct(product) || len(req.Metrics) == 0 {
		return echo.ErrBadRequest
	}

	recorded := 0
	for metricKey, delta := range req.Metrics {
		key := strings.TrimSpace(metricKey)
		if key == "" || delta == 0 {
			continue
		}
		if err := h.UsageService.IncrementCounter(c.Request().Context(), teamID, product, key, delta); err != nil {
			h.Logger.WithError(err).WithFields(map[string]interface{}{
				"teamId":  teamID,
				"product": product,
				"metric":  key,
			}).Warn("failed to ingest internal usage metric")
			continue
		}
		recorded++
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"teamId":   teamID,
		"product":  product,
		"recorded": recorded,
	})
}

type InternalNotificationDispatchRequest struct {
	TeamID              uint   `json:"teamId"`
	Tenant              string `json:"tenant"`
	Product             string `json:"product"`
	EventType           string `json:"eventType"`
	Severity            string `json:"severity"`
	Title               string `json:"title"`
	Body                string `json:"body"`
	URL                 string `json:"url"`
	UseTeamIntegrations bool   `json:"useTeamIntegrations"`
	TargetUserIDs       []uint `json:"targetUserIds"`
	// TargetChannels for TargetUserIDs: "email", "sms", "voice". Default email.
	TargetChannels []string               `json:"targetChannels"`
	Metadata       map[string]interface{} `json:"metadata"`
}

type simpleEmailTemplate struct {
	subject string
	plain   string
	html    string
}

func (t simpleEmailTemplate) Subject() string   { return t.subject }
func (t simpleEmailTemplate) PlainText() string { return t.plain }
func (t simpleEmailTemplate) HTML() string      { return t.html }

func isSafeControlWebhookURL(raw string) bool {
	return netutil.ValidateWebhookURL(raw, false) == nil
}

// PostInternalNotificationsDispatch is Hub's centralized notification delivery endpoint.
// Product services emit structured notification envelopes here so Hub delivers across the
// team's 7 configured Workspace Integrations and user email preferences without exposing
// webhook secrets or user contact tables to product services.
// Delivery runs asynchronously via a bounded worker pool with retries so callers never
// time out waiting on slow third-party webhooks.
func (h *Handlers) PostInternalNotificationsDispatch(c echo.Context) error {
	if !h.requireInternalControlAuth(c) {
		return echo.ErrUnauthorized
	}

	var req InternalNotificationDispatchRequest
	if err := json.NewDecoder(c.Request().Body).Decode(&req); err != nil {
		return echo.ErrBadRequest
	}
	teamID := parseTenantOrTeamID(req.TeamID, req.Tenant)
	if teamID == 0 || strings.TrimSpace(req.Title) == "" {
		return echo.ErrBadRequest
	}
	if h.TeamService == nil {
		return echo.ErrServiceUnavailable
	}

	ctx := c.Request().Context()
	teamEntity, err := h.TeamService.GetByID(ctx, teamID)
	if err != nil || teamEntity == nil {
		return echo.ErrNotFound
	}

	teamCopy := *teamEntity
	job := asyncNotificationJob{
		handlers:   h,
		teamEntity: &teamCopy,
		teamID:     teamID,
		req:        req,
	}

	select {
	case getNotifQueue() <- job:
		return c.JSON(http.StatusAccepted, map[string]interface{}{
			"teamId": teamID,
			"queued": true,
		})
	default:
		go h.executeNotificationDispatch(context.Background(), &teamCopy, teamID, req)
		return c.JSON(http.StatusAccepted, map[string]interface{}{
			"teamId": teamID,
			"queued": true,
		})
	}
}

func (h *Handlers) executeNotificationDispatch(ctx context.Context, teamEntity *entities.Team, teamID uint, req InternalNotificationDispatchRequest) ([]string, []string) {
	dispatched := []string{}
	failed := []string{}
	httpClient := netutil.NewSSRFSafeClient(8 * time.Second)

	postJSON := func(channelName string, targetURL string, payload interface{}) {
		if !isSafeControlWebhookURL(targetURL) {
			failed = append(failed, channelName)
			return
		}
		raw, _ := json.Marshal(payload)
		var lastErr error
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				time.Sleep(time.Duration(attempt*attempt) * 500 * time.Millisecond)
			}
			reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			httpReq, reqErr := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(raw))
			if reqErr != nil {
				cancel()
				lastErr = reqErr
				break
			}
			httpReq.Header.Set("Content-Type", "application/json")
			resp, doErr := httpClient.Do(httpReq)
			if doErr != nil {
				cancel()
				lastErr = doErr
				continue
			}
			_ = resp.Body.Close()
			cancel()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				dispatched = append(dispatched, channelName)
				return
			}
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
			if resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				break
			}
		}
		if lastErr != nil && h.Logger != nil {
			h.Logger.WithError(lastErr).WithFields(map[string]interface{}{
				"teamId":  teamID,
				"channel": channelName,
			}).Warn("notification webhook dispatch failed")
		}
		failed = append(failed, channelName)
	}

	summaryText := fmt.Sprintf("[%s] %s\n%s", strings.ToUpper(req.Product), req.Title, req.Body)
	if req.URL != "" {
		summaryText += "\n" + req.URL
	}

	if req.UseTeamIntegrations {
		if teamEntity.SlackWebhookURL != nil && strings.TrimSpace(*teamEntity.SlackWebhookURL) != "" {
			postJSON("slack", *teamEntity.SlackWebhookURL, map[string]interface{}{"text": summaryText})
		}
		if teamEntity.DiscordWebhookURL != nil && strings.TrimSpace(*teamEntity.DiscordWebhookURL) != "" {
			postJSON("discord", *teamEntity.DiscordWebhookURL, map[string]interface{}{"content": summaryText})
		}
		if teamEntity.MicrosoftTeamsWebhookURL != nil && strings.TrimSpace(*teamEntity.MicrosoftTeamsWebhookURL) != "" {
			postJSON("microsoft_teams", *teamEntity.MicrosoftTeamsWebhookURL, map[string]interface{}{
				"title": req.Title,
				"text":  summaryText,
			})
		}
		if teamEntity.WebhookURL != nil && strings.TrimSpace(*teamEntity.WebhookURL) != "" {
			postJSON("webhook", *teamEntity.WebhookURL, map[string]interface{}{
				"teamId":    teamID,
				"product":   req.Product,
				"eventType": req.EventType,
				"severity":  req.Severity,
				"title":     req.Title,
				"body":      req.Body,
				"url":       req.URL,
				"metadata":  req.Metadata,
			})
		}
		if teamEntity.DatadogWebhookURL != nil && strings.TrimSpace(*teamEntity.DatadogWebhookURL) != "" {
			postJSON("datadog", *teamEntity.DatadogWebhookURL, map[string]interface{}{
				"title":      req.Title,
				"text":       summaryText,
				"alert_type": strings.ToLower(req.Severity),
				"tags":       []string{"source:opsway", "product:" + req.Product},
			})
		}
		if teamEntity.NewRelicWebhookURL != nil && strings.TrimSpace(*teamEntity.NewRelicWebhookURL) != "" {
			postJSON("new_relic", *teamEntity.NewRelicWebhookURL, map[string]interface{}{
				"eventType": "OpswayNotification",
				"product":   req.Product,
				"severity":  req.Severity,
				"title":     req.Title,
				"body":      req.Body,
				"url":       req.URL,
			})
		}
		if teamEntity.TelegramChatID != nil && strings.TrimSpace(*teamEntity.TelegramChatID) != "" {
			botToken := strings.TrimSpace(h.TelegramBotToken)
			if botToken == "" {
				botToken = strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
			}
			if botToken != "" {
				tgURL := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
				postJSON("telegram", tgURL, map[string]interface{}{
					"chat_id": strings.TrimSpace(*teamEntity.TelegramChatID),
					"text":    summaryText,
				})
			} else {
				failed = append(failed, "telegram")
			}
		}
	}

	if h.UserService != nil && len(req.TargetUserIDs) > 0 {
		safeTitle := html.EscapeString(req.Title)
		safeBody := strings.ReplaceAll(html.EscapeString(req.Body), "\n", "<br/>")
		channels := req.TargetChannels
		if len(channels) == 0 {
			channels = []string{"email"}
		}
		for _, uid := range req.TargetUserIDs {
			if h.TeamService != nil {
				if role, roleErr := h.TeamService.GetUserRole(ctx, teamID, uid); roleErr != nil || role == nil {
					continue
				}
			}
			u, uErr := h.UserService.GetUserByID(ctx, uid)
			if uErr != nil || u == nil {
				continue
			}
			phone := ""
			if u.PhoneNumber != nil {
				phone = strings.TrimSpace(*u.PhoneNumber)
			}
			for _, ch := range channels {
				label := fmt.Sprintf("%s:%d", ch, uid)
				var sendErr error
				switch ch {
				case "email":
					if h.EmailSender == nil || strings.TrimSpace(u.Email) == "" {
						continue
					}
					sendErr = h.EmailSender.Send(ctx, u.Name, u.Email, simpleEmailTemplate{
						subject: fmt.Sprintf("[Opsway %s] %s", req.Product, req.Title),
						plain:   summaryText,
						html:    fmt.Sprintf("<h3>%s</h3><p>%s</p>", safeTitle, safeBody),
					})
				case "sms", "voice":
					if phone == "" {
						sendErr = fmt.Errorf("no phone number")
					} else if h.Pager == nil {
						sendErr = pager.ErrNotConfigured
					} else if ch == "sms" {
						sendErr = h.Pager.SendSMS(ctx, phone, summaryText)
					} else {
						sendErr = h.Pager.Call(ctx, phone, fmt.Sprintf("Opsway alert. %s. %s", req.Title, req.Body))
					}
				default:
					sendErr = fmt.Errorf("unsupported channel")
				}
				if sendErr == nil {
					dispatched = append(dispatched, label)
				} else {
					failed = append(failed, label)
				}
			}
		}
	}

	if h.UsageService != nil && len(dispatched) > 0 {
		prod := entities.ProductSlug(req.Product)
		if !entities.IsValidProduct(prod) {
			prod = entities.ProductMonitoring
		}
		_ = h.UsageService.IncrementCounter(context.Background(), teamID, prod, "notifications_sent", int64(len(dispatched)))
	}
	return dispatched, failed
}

type InternalTeamMembersRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=1"`
}

// GetInternalTeamMembers returns team membership and contact metadata for internal product
// engines (such as Monitoring's on-call escalation resolver) without direct DB coupling.
func (h *Handlers) GetInternalTeamMembers(c echo.Context) error {
	if !h.requireInternalControlAuth(c) {
		return echo.ErrUnauthorized
	}
	if h.TeamService == nil {
		return echo.ErrServiceUnavailable
	}

	teamID, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
	if err != nil || teamID == 0 {
		return echo.ErrBadRequest
	}

	offset := 0
	limit := 200
	usersPtr, err := h.TeamService.GetUsersByID(c.Request().Context(), uint(teamID), &offset, &limit, nil, nil)
	if err != nil {
		return echo.ErrInternalServerError
	}

	members := make([]map[string]interface{}, 0)
	if usersPtr != nil {
		for _, u := range *usersPtr {
			rules := []map[string]interface{}{}
			if h.UserService != nil {
				if list, err := h.UserService.GetNotificationRules(c.Request().Context(), u.ID); err == nil {
					for _, r := range list {
						rules = append(rules, map[string]interface{}{"channel": string(r.Channel), "delay": r.Delay})
					}
				}
			}
			members = append(members, map[string]interface{}{
				"id":                u.ID,
				"name":              u.Name,
				"displayName":       u.DisplayName,
				"email":             u.Email,
				"phoneNumber":       u.PhoneNumber,
				"role":              string(u.Role),
				"notificationRules": rules,
			})
		}
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"teamId":  teamID,
		"members": members,
	})
}

// GetInternalTeamIntegrations exposes a team's configured workspace integration credentials
// over internal control-plane auth so standalone product services (e.g. Monitoring's
// GitHub/Jira incident issue export) can read them without direct Hub DB access.
func (h *Handlers) GetInternalTeamIntegrations(c echo.Context) error {
	if !h.requireInternalControlAuth(c) {
		return echo.ErrUnauthorized
	}
	teamID := parseTenantOrTeamID(0, c.Param("teamId"))
	if teamID == 0 {
		return echo.ErrBadRequest
	}
	if h.TeamService == nil {
		return echo.ErrServiceUnavailable
	}
	t, err := h.TeamService.GetByID(c.Request().Context(), teamID)
	if err != nil || t == nil {
		return echo.ErrNotFound
	}
	strOrEmpty := func(p *string) string {
		if p == nil {
			return ""
		}
		return strings.TrimSpace(*p)
	}
	teamName := t.Name
	if t.DisplayName != nil && strings.TrimSpace(*t.DisplayName) != "" {
		teamName = strings.TrimSpace(*t.DisplayName)
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"teamId":                   t.ID,
		"teamName":                 teamName,
		"slackWebhookUrl":          strOrEmpty(t.SlackWebhookURL),
		"discordWebhookUrl":        strOrEmpty(t.DiscordWebhookURL),
		"microsoftTeamsWebhookUrl": strOrEmpty(t.MicrosoftTeamsWebhookURL),
		"webhookUrl":               strOrEmpty(t.WebhookURL),
		"telegramChatId":           strOrEmpty(t.TelegramChatID),
		"datadogWebhookUrl":        strOrEmpty(t.DatadogWebhookURL),
		"newRelicWebhookUrl":       strOrEmpty(t.NewRelicWebhookURL),
		"githubOwner":              strings.TrimSpace(os.Getenv("GITHUB_ISSUE_OWNER")),
		"githubRepo":               strings.TrimSpace(os.Getenv("GITHUB_ISSUE_REPO")),
		"githubToken":              strings.TrimSpace(os.Getenv("GITHUB_TOKEN")),
		"jiraBaseUrl":              strings.TrimSpace(os.Getenv("JIRA_BASE_URL")),
		"jiraEmail":                strings.TrimSpace(os.Getenv("JIRA_EMAIL")),
		"jiraApiToken":             strings.TrimSpace(os.Getenv("JIRA_API_TOKEN")),
		"jiraProjectKey":           strings.TrimSpace(os.Getenv("JIRA_PROJECT_KEY")),
	})
}

// GetHubOverview returns a cross-product Suite Overview summary owned exclusively by Hub,
// so apps/hub does not need to directly call Monitoring's /monitors or /incidents endpoints.
func (h *Handlers) GetHubOverview(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	ctx := c.Request().Context()

	var teamSummary map[string]interface{}
	var memberCount int64
	if h.TeamService != nil {
		if t, tErr := h.TeamService.GetByID(ctx, req.TeamID); tErr == nil && t != nil {
			teamSummary = map[string]interface{}{
				"id":          t.ID,
				"name":        t.Name,
				"displayName": t.DisplayName,
				"plan":        entities.NormalizePaymentPlan(t.PaymentPlan),
			}
		}
		if total, uErr := h.TeamService.GetTeamUserCount(ctx, req.TeamID); uErr == nil {
			memberCount = total
		}
	}

	var entitlements []entities.TeamEntitlement
	if h.EntitlementService != nil {
		entitlements, _ = h.EntitlementService.GetEntitlements(ctx, req.TeamID)
	}

	var catalogCount int
	if h.CatalogService != nil {
		if items, cErr := h.CatalogService.ListServiceCatalog(ctx, req.TeamID); cErr == nil {
			catalogCount = len(items)
		}
	}

	var usageOverview interface{}
	if h.UsageService != nil {
		now := time.Now().UTC()
		if uResp, uErr := h.UsageService.GetTeamUsage(ctx, req.TeamID, now.AddDate(0, 0, -29), now); uErr == nil && uResp != nil {
			usageOverview = map[string]interface{}{
				"plan":        uResp.Plan,
				"enforcement": uResp.Enforcement,
				"platform":    uResp.Platform,
				"products":    uResp.Products,
			}
		}
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"teamId":              req.TeamID,
		"team":                teamSummary,
		"memberCount":         memberCount,
		"serviceCatalogCount": catalogCount,
		"entitlements":        entitlements,
		"usage":               usageOverview,
	})
}
