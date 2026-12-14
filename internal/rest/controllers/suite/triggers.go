package suite

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/investigation"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
)

type AgentTriggerRulePayload struct {
	TeamID                   uint                              `param:"teamId" validate:"required,numeric,gte=0"`
	RuleID                   uint                              `param:"ruleId" validate:"omitempty,numeric,gte=0"`
	Product                  entities.ProductSlug              `json:"product"`
	TriggerType              string                            `json:"triggerType"`
	Name                     string                            `json:"name"`
	Description              string                            `json:"description"`
	Enabled                  bool                              `json:"enabled"`
	ServiceFilter            string                            `json:"serviceFilter"`
	Threshold                float64                           `json:"threshold"`
	WindowSeconds            int                               `json:"windowSeconds"`
	Pattern                  string                            `json:"pattern"`
	ScheduleCron             string                            `json:"scheduleCron"`
	CustomPrompt             string                            `json:"customPrompt"`
	CooldownMinutes          int                               `json:"cooldownMinutes"`
	CreateIncident           bool                              `json:"createIncident"`
	RemediationLevelOverride entities.RemediationAutonomyLevel `json:"remediationLevelOverride"`
}

type DeleteTriggerRuleRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=0"`
	RuleID uint `param:"ruleId" validate:"required,numeric,gte=0"`
}

func countEnabledTriggerRules(rules []entities.AgentTriggerRule, excludeRuleID uint) int {
	count := 0
	for _, r := range rules {
		if r.ID != excludeRuleID && r.Enabled {
			count++
		}
	}
	return count
}

func hasIngestOrAdminScope(scopes []string) bool {
	if len(scopes) == 0 {
		return true
	}
	for _, raw := range scopes {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "all", "ingest", "admin":
			return true
		}
	}
	return false
}

func (h *Handlers) GetAgentTriggers(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	rules, err := h.InvestigationService.ListTriggerRules(c.Request().Context(), req.TeamID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"triggers": rules,
		"catalog":  investigation.GetTriggerCatalog(),
	})
}

func (h *Handlers) PostAgentTrigger(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[AgentTriggerRulePayload](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if req.Product == "" || req.TriggerType == "" || req.Name == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "product, triggerType, and name are required")
	}
	if req.Enabled && h.UsageGuard != nil {
		limit := h.UsageGuard.GetTeamTriggerRuleLimit(c.Request().Context(), req.TeamID)
		if limit >= 0 {
			existing, err := h.InvestigationService.ListTriggerRules(c.Request().Context(), req.TeamID)
			activeCount := countEnabledTriggerRules(existing, 0)
			if err == nil && activeCount >= limit {
				return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
					"code":       "QUOTA_EXCEEDED",
					"product":    entities.ProductManagedAgent,
					"quotaKey":   "trigger_rules",
					"used":       activeCount,
					"limit":      limit,
					"message":    "Active trigger rule limit reached for your plan.",
					"upgradeUrl": "/billing",
				})
			}
		}
	}
	rule, err := h.InvestigationService.CreateTriggerRule(c.Request().Context(), &entities.AgentTriggerRule{
		TeamID:                   req.TeamID,
		Product:                  req.Product,
		TriggerType:              req.TriggerType,
		Name:                     req.Name,
		Description:              req.Description,
		Enabled:                  req.Enabled,
		ServiceFilter:            req.ServiceFilter,
		Threshold:                req.Threshold,
		WindowSeconds:            req.WindowSeconds,
		Pattern:                  req.Pattern,
		ScheduleCron:             req.ScheduleCron,
		CustomPrompt:             req.CustomPrompt,
		CooldownMinutes:          req.CooldownMinutes,
		CreateIncident:           req.CreateIncident,
		RemediationLevelOverride: req.RemediationLevelOverride,
	})
	if err != nil {
		if strings.Contains(err.Error(), "cron") || strings.Contains(err.Error(), "@every") {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusCreated, rule)
}

func (h *Handlers) PutAgentTrigger(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[AgentTriggerRulePayload](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if req.Enabled && h.UsageGuard != nil {
		limit := h.UsageGuard.GetTeamTriggerRuleLimit(c.Request().Context(), req.TeamID)
		if limit >= 0 {
			existing, err := h.InvestigationService.ListTriggerRules(c.Request().Context(), req.TeamID)
			if err == nil {
				wasAlreadyEnabled := false
				for _, r := range existing {
					if r.ID == req.RuleID && r.Enabled {
						wasAlreadyEnabled = true
						break
					}
				}
				activeCount := countEnabledTriggerRules(existing, req.RuleID)
				if !wasAlreadyEnabled && activeCount >= limit {
					return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
						"code":       "QUOTA_EXCEEDED",
						"product":    entities.ProductManagedAgent,
						"quotaKey":   "trigger_rules",
						"used":       activeCount,
						"limit":      limit,
						"message":    "Active trigger rule limit reached for your plan.",
						"upgradeUrl": "/billing",
					})
				}
			}
		}
	}
	updated, err := h.InvestigationService.UpdateTriggerRule(c.Request().Context(), req.TeamID, req.RuleID, &entities.AgentTriggerRule{
		TriggerType:              req.TriggerType,
		Name:                     req.Name,
		Description:              req.Description,
		Enabled:                  req.Enabled,
		ServiceFilter:            req.ServiceFilter,
		Threshold:                req.Threshold,
		WindowSeconds:            req.WindowSeconds,
		Pattern:                  req.Pattern,
		ScheduleCron:             req.ScheduleCron,
		CustomPrompt:             req.CustomPrompt,
		CooldownMinutes:          req.CooldownMinutes,
		CreateIncident:           req.CreateIncident,
		RemediationLevelOverride: req.RemediationLevelOverride,
	})
	if err != nil {
		if errors.Is(err, investigation.ErrNotFound) {
			return echo.ErrNotFound
		}
		if strings.Contains(err.Error(), "cron") || strings.Contains(err.Error(), "@every") {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, updated)
}

func (h *Handlers) DeleteAgentTrigger(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[DeleteTriggerRuleRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if err := h.InvestigationService.DeleteTriggerRule(c.Request().Context(), req.TeamID, req.RuleID); err != nil {
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) dispatchTeamAgentEvent(c echo.Context, teamID uint) error {
	var payload investigation.AgentEventRequest
	if err := json.NewDecoder(c.Request().Body).Decode(&payload); err != nil {
		return echo.ErrBadRequest
	}
	payload.TeamID = teamID
	if payload.Product == "" {
		payload.Product = entities.ProductWebhook
	}
	if payload.TriggerType == "" {
		payload.TriggerType = "webhook.custom_alert"
	}

	inv, err := h.InvestigationService.TriggerFromEvent(c.Request().Context(), payload)
	if err != nil {
		if errors.Is(err, investigation.ErrQuotaExceeded) {
			return echo.NewHTTPError(http.StatusPaymentRequired, err.Error())
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if inv == nil {
		return c.JSON(http.StatusAccepted, map[string]interface{}{
			"skipped": true,
			"reason":  "deduplicated or disabled by agent policy",
		})
	}
	return c.JSON(http.StatusCreated, inv)
}

func (h *Handlers) PostTeamAgentEvent(c hs.AuthenticatedContext) error {
	teamReq, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	return h.dispatchTeamAgentEvent(c, teamReq.TeamID)
}

// PostTeamAgentEventWithApiKeyOrSession accepts either a scoped Team API Key ("Bearer opsway_...")
// or delegates to the authenticated user session middleware chain.
func (h *Handlers) PostTeamAgentEventWithApiKeyOrSession(sessionHandler echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		authHeader := strings.TrimSpace(c.Request().Header.Get("Authorization"))
		if strings.HasPrefix(authHeader, "Bearer opsway_") && h.ApiKeyService != nil {
			rawKey := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			teamID64, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
			if err != nil || teamID64 == 0 {
				return echo.ErrBadRequest
			}
			apiKey, err := h.ApiKeyService.GetByPlaintext(c.Request().Context(), rawKey)
			if err != nil || apiKey == nil || apiKey.TeamID != uint(teamID64) {
				return echo.ErrUnauthorized
			}
			if !hasIngestOrAdminScope(apiKey.Scopes) {
				return echo.NewHTTPError(http.StatusForbidden, "API key requires 'ingest', 'admin', or 'all' scope")
			}
			return h.dispatchTeamAgentEvent(c, apiKey.TeamID)
		}
		return sessionHandler(c)
	}
}

func (h *Handlers) checkInternalAuth(c echo.Context) bool {
	return h.requireInternalControlAuth(c)
}

func (h *Handlers) agentsHTTPClient() *http.Client {
	if h.httpClient != nil {
		return h.httpClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// proxyToAgents forwards an internal control-plane request to the standalone Autonomous Agents
// service, preserving method, query, body, and tenant header and authenticating with the
// internal key. Returns handled=false when no AgentsURL is configured.
func (h *Handlers) proxyToAgents(c echo.Context, method, path string, body []byte) (bool, error) {
	base := strings.TrimRight(strings.TrimSpace(h.AgentsURL), "/")
	if base == "" {
		return false, nil
	}
	target := base + path
	if raw := c.Request().URL.RawQuery; raw != "" {
		target += "?" + raw
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(c.Request().Context(), method, target, reader)
	if err != nil {
		return true, echo.ErrInternalServerError
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(h.InternalAgentKey))
	if tenant := c.Request().Header.Get("X-Opsway-Tenant-ID"); tenant != "" {
		req.Header.Set("X-Opsway-Tenant-ID", tenant)
	}
	resp, err := h.agentsHTTPClient().Do(req)
	if err != nil {
		if h.Logger != nil {
			h.Logger.WithError(err).WithField("path", path).Warn("failed proxying to standalone agents service")
		}
		return true, echo.NewHTTPError(http.StatusBadGateway, "autonomous agents service unavailable")
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	return true, c.Blob(resp.StatusCode, ct, respBody)
}

func (h *Handlers) GetInternalAgentTriggers(c echo.Context) error {
	if !h.checkInternalAuth(c) {
		return echo.ErrUnauthorized
	}
	if handled, err := h.proxyToAgents(c, http.MethodGet, "/v1/internal/triggers", nil); handled {
		return err
	}
	product := entities.ProductSlug(strings.TrimSpace(c.QueryParam("product")))
	rules, err := h.InvestigationService.ListActiveTriggerRulesByProduct(c.Request().Context(), product)
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"triggers": rules,
	})
}

func (h *Handlers) PostInternalAgentEvent(c echo.Context) error {
	if !h.checkInternalAuth(c) {
		return echo.ErrUnauthorized
	}
	rawBody, err := io.ReadAll(io.LimitReader(c.Request().Body, 1<<20))
	if err != nil {
		return echo.ErrBadRequest
	}
	var payload investigation.AgentEventRequest
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		return echo.ErrBadRequest
	}
	if payload.TeamID == 0 || payload.Product == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "teamId and product are required")
	}
	if handled, perr := h.proxyToAgents(c, http.MethodPost, "/v1/internal/events", rawBody); handled {
		return perr
	}

	inv, err := h.InvestigationService.TriggerFromEvent(c.Request().Context(), payload)
	if err != nil {
		if errors.Is(err, investigation.ErrQuotaExceeded) {
			return echo.NewHTTPError(http.StatusPaymentRequired, err.Error())
		}
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	if inv == nil {
		return c.JSON(http.StatusAccepted, map[string]interface{}{
			"skipped": true,
			"reason":  "deduplicated or disabled by policy",
		})
	}
	return c.JSON(http.StatusCreated, inv)
}
