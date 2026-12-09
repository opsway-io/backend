package suite

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/investigation"
	"github.com/opsway-io/backend/internal/mcp"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/usage"
)

type mcpRateWindow struct {
	minute int64
	count  int
}

var (
	mcpRateMu      sync.Mutex
	mcpRateWindows = map[uint]*mcpRateWindow{}
)

func allowMCPRate(teamID uint, limitPerMin int) bool {
	if limitPerMin <= 0 {
		return true
	}
	nowMin := time.Now().UTC().Unix() / 60
	mcpRateMu.Lock()
	defer mcpRateMu.Unlock()
	w, ok := mcpRateWindows[teamID]
	if !ok || w.minute != nowMin {
		mcpRateWindows[teamID] = &mcpRateWindow{minute: nowMin, count: 1}
		return true
	}
	if w.count >= limitPerMin {
		return false
	}
	w.count++
	return true
}

func hasMCPScope(scopes []string) bool {
	if len(scopes) == 0 {
		return true
	}
	for _, raw := range scopes {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "all", "admin", "mcp":
			return true
		}
	}
	return false
}

func (h *Handlers) PostMCPGateway(c echo.Context) error {
	var rpcReq mcp.JSONRPCRequest
	if err := json.NewDecoder(c.Request().Body).Decode(&rpcReq); err != nil {
		return c.JSON(http.StatusBadRequest, mcp.JSONRPCResponse{
			JSONRPC: "2.0",
			Error: &mcp.JSONRPCError{
				Code:    -32700,
				Message: "Parse error",
			},
		})
	}

	// Authenticate caller and derive teamID strictly from validated API key or internal agent key.
	// Never trust X-Opsway-Team-ID from unauthenticated callers.
	var teamID uint
	authHeader := strings.TrimSpace(c.Request().Header.Get("Authorization"))
	if !strings.HasPrefix(authHeader, "Bearer ") {
		return c.JSON(http.StatusUnauthorized, mcp.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      rpcReq.ID,
			Error:   &mcp.JSONRPCError{Code: -32001, Message: "Authorization: Bearer <api_key> header is required"},
		})
	}
	rawKey := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	if rawKey == "" {
		return c.JSON(http.StatusUnauthorized, mcp.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      rpcReq.ID,
			Error:   &mcp.JSONRPCError{Code: -32001, Message: "Empty bearer token"},
		})
	}

	expectedInternal := strings.TrimSpace(h.InternalAgentKey)
	if expectedInternal != "" && subtle.ConstantTimeCompare([]byte(rawKey), []byte(expectedInternal)) == 1 {
		teamID = 1
		if tHeader := c.Request().Header.Get("X-Opsway-Team-ID"); tHeader != "" {
			if parsed, err := strconv.ParseUint(tHeader, 10, 64); err == nil && parsed > 0 {
				teamID = uint(parsed)
			}
		}
	} else if h.ApiKeyService != nil {
		apiKey, err := h.ApiKeyService.GetByPlaintext(c.Request().Context(), rawKey)
		if err != nil || apiKey == nil || apiKey.TeamID == 0 {
			return c.JSON(http.StatusUnauthorized, mcp.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      rpcReq.ID,
				Error:   &mcp.JSONRPCError{Code: -32001, Message: "Invalid API key"},
			})
		}
		if !hasMCPScope(apiKey.Scopes) {
			return c.JSON(http.StatusForbidden, mcp.JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      rpcReq.ID,
				Error:   &mcp.JSONRPCError{Code: -32003, Message: "API key requires 'mcp', 'admin', or 'all' scope"},
			})
		}
		teamID = apiKey.TeamID
	} else {
		return c.JSON(http.StatusUnauthorized, mcp.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      rpcReq.ID,
			Error:   &mcp.JSONRPCError{Code: -32001, Message: "MCP authentication unavailable"},
		})
	}

	// Enforce per-tier MCP Gateway rate limit (60 Free / 300 Team / 1000 Enterprise req/min)
	mcpLimit := 60
	if h.UsageGuard != nil {
		mcpLimit = h.UsageGuard.GetTeamMCPRateLimit(c.Request().Context(), teamID)
	}
	if !allowMCPRate(teamID, mcpLimit) {
		return c.JSON(http.StatusTooManyRequests, mcp.JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      rpcReq.ID,
			Error: &mcp.JSONRPCError{
				Code:    -32029,
				Message: "MCP Gateway rate limit exceeded for your plan. Upgrade in Opsway Settings -> Billing for higher throughput.",
			},
		})
	}

	resp := h.MCPGateway.HandleJSONRPC(c.Request().Context(), teamID, rpcReq)
	if h.UsageService != nil {
		if err := h.UsageService.IncrementCounter(c.Request().Context(), teamID, entities.ProductManagedAgent, "mcp_calls", 1); err != nil {
			h.Logger.WithError(err).Warn("failed to record MCP usage counter")
		}
		if rpcReq.Method == "tools/call" && strings.Contains(string(rpcReq.Params), "pantomath") {
			_ = h.UsageService.IncrementCounter(c.Request().Context(), teamID, entities.ProductPantomath, "mcp_calls", 1)
		}
	}
	if rpcReq.ID == nil {
		return c.NoContent(http.StatusNoContent)
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *Handlers) respondMCPTools(c echo.Context, teamID uint) error {
	tools := h.MCPGateway.ListTools(c.Request().Context(), teamID)
	return c.JSON(http.StatusOK, map[string]interface{}{
		"protocolVersion": mcp.ProtocolVersion,
		"gatewayUrl":      "https://api.opsway.eu/v1/mcp",
		"logSearchMcpUrl": "https://logs.opsway.eu/mcp",
		"tools":           tools,
	})
}

func (h *Handlers) GetMCPToolsAuthenticated(c hs.AuthenticatedContext) error {
	ctx := c.Request().Context()
	var teamID uint
	if q := strings.TrimSpace(c.QueryParam("teamId")); q != "" {
		parsed, err := strconv.ParseUint(q, 10, 64)
		if err != nil || parsed == 0 {
			return echo.ErrBadRequest
		}
		teamID = uint(parsed)
		if h.TeamService == nil {
			return echo.ErrForbidden
		}
		role, err := h.TeamService.GetUserRole(ctx, teamID, c.UserID)
		if err != nil || role == nil {
			return echo.ErrForbidden
		}
	} else if h.UserService != nil {
		u, err := h.UserService.GetUserAndTeamsByUserID(ctx, c.UserID)
		if err != nil || u == nil || len(u.Teams) == 0 {
			return echo.ErrForbidden
		}
		teamID = u.Teams[0].ID
	} else {
		return echo.ErrBadRequest
	}
	return h.respondMCPTools(c, teamID)
}

func (h *Handlers) GetMCPToolsWithApiKeyOrSession(sessionHandler echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		authHeader := strings.TrimSpace(c.Request().Header.Get("Authorization"))
		if strings.HasPrefix(authHeader, "Bearer ") {
			rawKey := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			expectedInternal := strings.TrimSpace(h.InternalAgentKey)
			if expectedInternal != "" && subtle.ConstantTimeCompare([]byte(rawKey), []byte(expectedInternal)) == 1 {
				teamID := uint(1)
				if tHeader := strings.TrimSpace(c.Request().Header.Get("X-Opsway-Team-ID")); tHeader != "" {
					if parsed, err := strconv.ParseUint(tHeader, 10, 64); err == nil && parsed > 0 {
						teamID = uint(parsed)
					}
				} else if q := strings.TrimSpace(c.QueryParam("teamId")); q != "" {
					if parsed, err := strconv.ParseUint(q, 10, 64); err == nil && parsed > 0 {
						teamID = uint(parsed)
					}
				}
				return h.respondMCPTools(c, teamID)
			}
			if strings.HasPrefix(rawKey, "opsway_") {
				if h.ApiKeyService == nil {
					return echo.ErrUnauthorized
				}
				apiKey, err := h.ApiKeyService.GetByPlaintext(c.Request().Context(), rawKey)
				if err != nil || apiKey == nil || apiKey.TeamID == 0 {
					return echo.ErrUnauthorized
				}
				if !hasMCPScope(apiKey.Scopes) {
					return echo.NewHTTPError(http.StatusForbidden, "API key requires 'mcp', 'admin', or 'all' scope")
				}
				return h.respondMCPTools(c, apiKey.TeamID)
			}
		}
		if sessionHandler == nil {
			return echo.ErrUnauthorized
		}
		return sessionHandler(c)
	}
}

type TeamParamRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=0"`
}

func (h *Handlers) GetEntitlements(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	var entitlements []entities.TeamEntitlement
	if h.EntitlementService != nil {
		entitlements, err = h.EntitlementService.GetEntitlements(c.Request().Context(), req.TeamID)
	} else {
		entitlements, err = h.InvestigationService.GetEntitlements(c.Request().Context(), req.TeamID)
	}
	if err != nil {
		c.Log.WithError(err).Error("failed to get team entitlements")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"entitlements": entitlements,
	})
}

type PutEntitlementRequest struct {
	TeamID  uint                     `param:"teamId" validate:"required,numeric,gte=0"`
	Product entities.ProductSlug     `json:"product" validate:"required"`
	Tier    entities.EntitlementTier `json:"tier"`
	Enabled bool                     `json:"enabled"`
}

func (h *Handlers) PutEntitlement(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutEntitlementRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if !entities.IsValidProduct(req.Product) {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid product")
	}

	// Prevent self-upgrade bypass: PUT /entitlements can only toggle enabled state,
	// never escalate tier above the team's active Stripe-verified entitlement.
	currentTier := entities.EntitlementTierFree
	var existing []entities.TeamEntitlement
	if h.EntitlementService != nil {
		existing, err = h.EntitlementService.GetEntitlements(c.Request().Context(), req.TeamID)
	} else {
		existing, err = h.InvestigationService.GetEntitlements(c.Request().Context(), req.TeamID)
	}
	if err == nil {
		for _, item := range existing {
			if item.Product == req.Product {
				currentTier = entities.NormalizeTier(string(item.Tier))
				break
			}
		}
	}
	if req.Tier != "" && entities.TierRank(req.Tier) > entities.TierRank(currentTier) {
		return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
			"code":       "UPGRADE_REQUIRED",
			"message":    "Cannot enable a higher entitlement tier than your active subscription plan.",
			"upgradeUrl": "/billing",
		})
	}
	if h.UsageGuard != nil && req.Tier != "" {
		limits := h.UsageGuard.GetTeamPlanLimits(c.Request().Context(), req.TeamID)
		if maxTier, ok := limits["maxEntitlementTier"].(entities.EntitlementTier); ok {
			if entities.EntitlementTierRank(req.Tier) > entities.EntitlementTierRank(maxTier) {
				return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
					"code":       "UPGRADE_REQUIRED",
					"message":    "Cannot enable a higher entitlement tier than your active subscription plan.",
					"upgradeUrl": "/billing",
				})
			}
		}
	}

	var ent *entities.TeamEntitlement
	if h.EntitlementService != nil {
		ent, err = h.EntitlementService.UpdateEntitlement(c.Request().Context(), req.TeamID, req.Product, currentTier, req.Enabled)
	} else {
		ent, err = h.InvestigationService.UpdateEntitlement(c.Request().Context(), req.TeamID, req.Product, currentTier, req.Enabled)
	}
	if err != nil {
		c.Log.WithError(err).Error("failed to update entitlement")
		return echo.ErrInternalServerError
	}
	if h.LifecyclePublisher != nil {
		_ = h.LifecyclePublisher.PublishEntitlementChanged(c.Request().Context(), req.TeamID, string(req.Product), string(currentTier), req.Enabled)
	}
	return c.JSON(http.StatusOK, ent)
}

func (h *Handlers) GetServiceCatalog(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	var items []entities.ServiceCatalogItem
	if h.CatalogService != nil {
		items, err = h.CatalogService.ListServiceCatalog(c.Request().Context(), req.TeamID)
	} else {
		items, err = h.InvestigationService.ListServiceCatalog(c.Request().Context(), req.TeamID)
	}
	if err != nil {
		c.Log.WithError(err).Error("failed to list service catalog")
		return echo.ErrInternalServerError
	}
	resp := map[string]interface{}{
		"services": items,
	}
	if h.CatalogService != nil {
		if monResources, dErr := h.CatalogService.DiscoverMonitoringResources(c.Request().Context(), req.TeamID); dErr == nil {
			resp["discoveredResources"] = map[string]interface{}{
				"monitoring": monResources,
			}
		}
	}
	return c.JSON(http.StatusOK, resp)
}

func (h *Handlers) GetServiceCatalogResources(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.CatalogService == nil {
		return c.JSON(http.StatusOK, map[string]interface{}{
			"teamId":     req.TeamID,
			"monitoring": []interface{}{},
			"resources":  []interface{}{},
		})
	}
	monResources, err := h.CatalogService.DiscoverMonitoringResources(c.Request().Context(), req.TeamID)
	if err != nil {
		c.Log.WithError(err).Warn("failed to discover monitoring catalog resources")
		monResources = nil
	}
	if monResources == nil {
		return c.JSON(http.StatusOK, map[string]interface{}{
			"teamId":     req.TeamID,
			"monitoring": []interface{}{},
			"resources":  []interface{}{},
		})
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"teamId":     req.TeamID,
		"monitoring": monResources,
		"resources":  monResources,
	})
}

type UpsertServiceCatalogRequest struct {
	TeamID            uint              `param:"teamId" validate:"required,numeric,gte=0"`
	ServiceID         uint              `param:"serviceId"`
	Slug              string            `json:"slug" validate:"required"`
	Name              string            `json:"name" validate:"required"`
	Description       string            `json:"description"`
	LogSearchServices []string          `json:"logSearchServices"`
	MonitorIDs        []uint            `json:"monitorIds"`
	RepositoryURL     *string           `json:"repositoryUrl"`
	PantomathProduct  *string           `json:"pantomathProduct"`
	EnvironmentLabels map[string]string `json:"environmentLabels"`
}

func (h *Handlers) PostServiceCatalogItem(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[UpsertServiceCatalogRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	item := &entities.ServiceCatalogItem{
		TeamID:            req.TeamID,
		Slug:              req.Slug,
		Name:              req.Name,
		Description:       req.Description,
		LogSearchServices: req.LogSearchServices,
		MonitorIDs:        req.MonitorIDs,
		RepositoryURL:     req.RepositoryURL,
		PantomathProduct:  req.PantomathProduct,
		EnvironmentLabels: req.EnvironmentLabels,
	}
	created, err := h.InvestigationService.UpsertServiceCatalogItem(c.Request().Context(), item)
	if err != nil {
		c.Log.WithError(err).Error("failed to create service catalog item")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusCreated, created)
}

func (h *Handlers) PutServiceCatalogItem(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[UpsertServiceCatalogRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	item := &entities.ServiceCatalogItem{
		ID:                req.ServiceID,
		TeamID:            req.TeamID,
		Slug:              req.Slug,
		Name:              req.Name,
		Description:       req.Description,
		LogSearchServices: req.LogSearchServices,
		MonitorIDs:        req.MonitorIDs,
		RepositoryURL:     req.RepositoryURL,
		PantomathProduct:  req.PantomathProduct,
		EnvironmentLabels: req.EnvironmentLabels,
	}
	updated, err := h.InvestigationService.UpsertServiceCatalogItem(c.Request().Context(), item)
	if err != nil {
		c.Log.WithError(err).Error("failed to update service catalog item")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, updated)
}

type DeleteServiceCatalogRequest struct {
	TeamID    uint `param:"teamId" validate:"required,numeric,gte=0"`
	ServiceID uint `param:"serviceId" validate:"required,numeric,gte=0"`
}

func (h *Handlers) DeleteServiceCatalogItem(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[DeleteServiceCatalogRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if err := h.InvestigationService.DeleteServiceCatalogItem(c.Request().Context(), req.TeamID, req.ServiceID); err != nil {
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusNoContent)
}

func maskAgentSecrets(cfg *entities.AgentConfig) *entities.AgentConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	if out.ByoaWebhookSecret != nil && *out.ByoaWebhookSecret != "" {
		masked := "********"
		out.ByoaWebhookSecret = &masked
	}
	if out.CustomLLMAPIKey != nil && *out.CustomLLMAPIKey != "" {
		masked := "********"
		out.CustomLLMAPIKey = &masked
	}
	return &out
}

func (h *Handlers) GetAgentConfig(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	cfg, err := h.InvestigationService.GetAgentConfig(c.Request().Context(), req.TeamID)
	if err != nil {
		c.Log.WithError(err).Error("failed to get agent config")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, maskAgentSecrets(cfg))
}

type PutAgentConfigRequest struct {
	TeamID                     uint                                 `param:"teamId" validate:"required,numeric,gte=0"`
	Enabled                    *bool                                `json:"enabled"`
	ExecutionMode              entities.AgentExecutionMode          `json:"executionMode"`
	AutoTriggerOnConsensus     bool                                 `json:"autoTriggerOnConsensus"`
	AutoTriggerOnAnomaly       bool                                 `json:"autoTriggerOnAnomaly"`
	AutoTriggerOnLogSpike      bool                                 `json:"autoTriggerOnLogSpike"`
	MinOccurrences             *int                                 `json:"minOccurrences"`
	CooldownMinutes            *int                                 `json:"cooldownMinutes"`
	RemediationLevel           entities.RemediationAutonomyLevel    `json:"remediationLevel"`
	ActionNotificationEnabled  *bool                                `json:"actionNotificationEnabled"`
	ActionNotificationChannels []string                             `json:"actionNotificationChannels"`
	ByoaWebhookURL             *string                              `json:"byoaWebhookUrl"`
	ByoaWebhookSecret          *string                              `json:"byoaWebhookSecret"`
	CustomLLMProvider          *string                              `json:"customLlmProvider"`
	CustomLLMBaseURL           *string                              `json:"customLlmBaseUrl"`
	CustomLLMModel             *string                              `json:"customLlmModel"`
	CustomLLMAPIKey            *string                              `json:"customLlmApiKey"`
	ExternalMCPServers         []entities.ExternalMCPServerConfig   `json:"externalMcpServers"`
	RemediationPlaybooks       []entities.RemediationPlaybookConfig `json:"remediationPlaybooks"`
}

func resolveAgentOptionalString(incoming *string, existing *string) *string {
	if incoming == nil {
		return existing
	}
	trimmed := strings.TrimSpace(*incoming)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func (h *Handlers) PutAgentConfig(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutAgentConfigRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	existing, _ := h.InvestigationService.GetAgentConfig(c.Request().Context(), req.TeamID)
	enabled := true
	actionNotifEnabled := true
	minOccurrences := 1
	cooldownMinutes := 30
	var existingByoaURL, existingProvider, existingBaseURL, existingModel *string
	var existingMCP []entities.ExternalMCPServerConfig
	var existingPlaybooks []entities.RemediationPlaybookConfig
	if existing != nil {
		enabled = existing.Enabled
		actionNotifEnabled = existing.ActionNotificationEnabled
		if existing.MinOccurrences > 0 {
			minOccurrences = existing.MinOccurrences
		}
		cooldownMinutes = existing.CooldownMinutes
		existingByoaURL = existing.ByoaWebhookURL
		existingProvider = existing.CustomLLMProvider
		existingBaseURL = existing.CustomLLMBaseURL
		existingModel = existing.CustomLLMModel
		existingMCP = existing.ExternalMCPServers
		existingPlaybooks = existing.RemediationPlaybooks
	}
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.ActionNotificationEnabled != nil {
		actionNotifEnabled = *req.ActionNotificationEnabled
	}
	if req.MinOccurrences != nil && *req.MinOccurrences > 0 {
		minOccurrences = *req.MinOccurrences
	}
	if req.CooldownMinutes != nil && *req.CooldownMinutes >= 0 {
		cooldownMinutes = *req.CooldownMinutes
	}
	externalMCP := req.ExternalMCPServers
	if externalMCP == nil {
		externalMCP = existingMCP
	}
	playbooks := req.RemediationPlaybooks
	if playbooks == nil {
		playbooks = existingPlaybooks
	}
	cfg := &entities.AgentConfig{
		TeamID:                     req.TeamID,
		Enabled:                    enabled,
		ExecutionMode:              req.ExecutionMode,
		AutoTriggerOnConsensus:     req.AutoTriggerOnConsensus,
		AutoTriggerOnAnomaly:       req.AutoTriggerOnAnomaly,
		AutoTriggerOnLogSpike:      req.AutoTriggerOnLogSpike,
		MinOccurrences:             minOccurrences,
		CooldownMinutes:            cooldownMinutes,
		RemediationLevel:           req.RemediationLevel,
		ActionNotificationEnabled:  actionNotifEnabled,
		ActionNotificationChannels: req.ActionNotificationChannels,
		ByoaWebhookURL:             resolveAgentOptionalString(req.ByoaWebhookURL, existingByoaURL),
		ByoaWebhookSecret:          req.ByoaWebhookSecret,
		CustomLLMProvider:          resolveAgentOptionalString(req.CustomLLMProvider, existingProvider),
		CustomLLMBaseURL:           resolveAgentOptionalString(req.CustomLLMBaseURL, existingBaseURL),
		CustomLLMModel:             resolveAgentOptionalString(req.CustomLLMModel, existingModel),
		CustomLLMAPIKey:            req.CustomLLMAPIKey,
		ExternalMCPServers:         externalMCP,
		RemediationPlaybooks:       playbooks,
	}
	updated, err := h.InvestigationService.UpdateAgentConfig(c.Request().Context(), req.TeamID, cfg)
	if err != nil {
		c.Log.WithError(err).Error("failed to update agent config")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, maskAgentSecrets(updated))
}

type PostTestAgentNotificationRequest struct {
	TeamID   uint     `param:"teamId" validate:"required,numeric,gte=0"`
	Channels []string `json:"channels"`
}

func (h *Handlers) PostTestAgentNotification(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostTestAgentNotificationRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	channels, err := h.InvestigationService.SendTestActionNotification(c.Request().Context(), req.TeamID, req.Channels)
	if err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"message": err.Error()})
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"status":   "queued",
		"channels": channels,
	})
}

func (h *Handlers) GetTeamInvestigations(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	list, err := h.InvestigationService.ListInvestigationsByTeam(c.Request().Context(), req.TeamID, 30)
	if err != nil {
		c.Log.WithError(err).Error("failed to list investigations")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"investigations": list,
	})
}

type IncidentParamRequest struct {
	TeamID     uint `param:"teamId" validate:"required,numeric,gte=0"`
	IncidentID uint `param:"incidentId" validate:"required,numeric,gte=0"`
}

func (h *Handlers) GetIncidentInvestigations(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[IncidentParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	list, err := h.InvestigationService.GetInvestigationsByIncident(c.Request().Context(), req.TeamID, req.IncidentID)
	if err != nil {
		c.Log.WithError(err).Error("failed to get incident investigations")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"investigations": list,
	})
}

type PostTriggerInvestigationRequest struct {
	TeamID        uint    `param:"teamId" validate:"required,numeric,gte=0"`
	IncidentID    uint    `param:"incidentId" validate:"required,numeric,gte=0"`
	UserPrompt    *string `json:"userPrompt"`
	TriggerSource string  `json:"triggerSource"`
}

func (h *Handlers) PostTriggerInvestigation(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostTriggerInvestigationRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	source := req.TriggerSource
	if source == "" {
		source = "MANUAL_UI"
	}
	inv, err := h.InvestigationService.TriggerInvestigation(c.Request().Context(), investigation.TriggerRequest{
		TeamID:        req.TeamID,
		IncidentID:    req.IncidentID,
		TriggerSource: source,
		UserPrompt:    req.UserPrompt,
		Force:         false,
	})
	if err != nil {
		if errors.Is(err, investigation.ErrQuotaExceeded) {
			return echo.NewHTTPError(http.StatusPaymentRequired, err.Error())
		}
		if errors.Is(err, investigation.ErrNotFound) {
			return echo.ErrNotFound
		}
		c.Log.WithError(err).Error("failed to trigger investigation")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusCreated, inv)
}

type ByoaCallbackRequest struct {
	TeamID     uint   `param:"teamId" validate:"required,numeric,gte=0"`
	IncidentID uint   `param:"incidentId" validate:"required,numeric,gte=0"`
	UUID       string `param:"uuid" validate:"required"`
}

func (h *Handlers) PostByoaCallback(c echo.Context) error {
	req, err := helpers.Bind[ByoaCallbackRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	var payload investigation.ByoaCallbackPayload
	if err := json.NewDecoder(c.Request().Body).Decode(&payload); err != nil {
		return echo.ErrBadRequest
	}
	inv, err := h.InvestigationService.HandleByoaCallback(c.Request().Context(), req.TeamID, req.IncidentID, req.UUID, payload)
	if err != nil {
		return echo.ErrNotFound
	}
	return c.JSON(http.StatusOK, inv)
}

type RemediationActionRequest struct {
	TeamID          uint `param:"teamId" validate:"required,numeric,gte=0"`
	InvestigationID uint `param:"investigationId" validate:"required,numeric,gte=0"`
	ActionID        uint `param:"actionId" validate:"required,numeric,gte=0"`
}

func (h *Handlers) PostApproveRemediation(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[RemediationActionRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	userID := c.UserID
	inv, err := h.InvestigationService.ApproveRemediationAction(c.Request().Context(), req.TeamID, req.InvestigationID, req.ActionID, &userID)
	if err != nil {
		if errors.Is(err, investigation.ErrNotFound) {
			return echo.ErrNotFound
		}
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, inv)
}

func (h *Handlers) PostRejectRemediation(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[RemediationActionRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	inv, err := h.InvestigationService.RejectRemediationAction(c.Request().Context(), req.TeamID, req.InvestigationID, req.ActionID)
	if err != nil {
		if errors.Is(err, investigation.ErrNotFound) {
			return echo.ErrNotFound
		}
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, inv)
}

func (h *Handlers) GetLogSearchServices(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	res, _ := h.MCPGateway.CallTool(c.Request().Context(), req.TeamID, "logs.list_services", map[string]interface{}{})
	services := []string{}
	if res != nil && !res.IsError && len(res.Content) > 0 {
		var parsed struct {
			Services []string `json:"services"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].Text), &parsed); err == nil && len(parsed.Services) > 0 {
			services = parsed.Services
		}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"services": services,
	})
}

func parseUsageTime(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func (h *Handlers) GetTeamUsage(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.UsageService == nil {
		return echo.ErrServiceUnavailable
	}

	now := time.Now().UTC()
	var from, to time.Time

	switch c.QueryParam("range") {
	case "7d":
		from = now.AddDate(0, 0, -6)
		to = now
	case "30d":
		from = now.AddDate(0, 0, -29)
		to = now
	case "90d":
		from = now.AddDate(0, 0, -89)
		to = now
	default:
		// current_cycle or explicit from/to
		if parsedFrom, ok := parseUsageTime(c.QueryParam("from")); ok {
			from = parsedFrom
		}
		if parsedTo, ok := parseUsageTime(c.QueryParam("to")); ok {
			to = parsedTo
		}
	}

	res, err := h.UsageService.GetTeamUsage(c.Request().Context(), req.TeamID, from, to)
	if err != nil {
		c.Log.WithError(err).Error("failed to get team usage")
		return echo.ErrInternalServerError
	}

	return c.JSON(http.StatusOK, res)
}

type PutOverageSettingsRequest struct {
	TeamID               uint `param:"teamId" validate:"required,numeric,gte=0"`
	AllowOverage         bool `json:"allowOverage"`
	OverageSpendCapCents *int `json:"overageSpendCapCents"`
}

func (h *Handlers) PutOverageSettings(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutOverageSettingsRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.UsageService == nil {
		return echo.ErrServiceUnavailable
	}
	settings, err := h.UsageService.UpdateOverageSettings(c.Request().Context(), req.TeamID, req.AllowOverage, req.OverageSpendCapCents)
	if err != nil {
		if strings.Contains(err.Error(), "require a Team or Enterprise plan") {
			return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
				"code":       "UPGRADE_REQUIRED",
				"message":    err.Error(),
				"upgradeUrl": "/settings/billing",
			})
		}
		c.Log.WithError(err).Error("failed to update overage settings")
		return echo.ErrInternalServerError
	}
	if h.UsageGuard != nil {
		go h.UsageGuard.EvaluateTeam(c.Request().Context(), req.TeamID)
	}
	return c.JSON(http.StatusOK, settings)
}

func (h *Handlers) GetInternalQuotaState(c echo.Context) error {
	if !h.requireInternalControlAuth(c) {
		return echo.ErrUnauthorized
	}

	tenant := strings.TrimSpace(c.QueryParam("tenant"))
	product := entities.ProductSlug(strings.TrimSpace(c.QueryParam("product")))
	if product == "" {
		product = entities.ProductLogSearch
	}

	teamID := uint(1)
	if strings.HasPrefix(tenant, "team_") {
		if parsed, err := strconv.ParseUint(strings.TrimPrefix(tenant, "team_"), 10, 64); err == nil && parsed > 0 {
			teamID = uint(parsed)
		}
	} else if parsed, err := strconv.ParseUint(tenant, 10, 64); err == nil && parsed > 0 {
		teamID = uint(parsed)
	}

	state := entities.QuotaStateNormal
	var limits map[string]interface{}
	var allowedProducts []string
	var scheduledDeleteProducts []string
	if h.UsageGuard != nil {
		state = h.UsageGuard.GetProductEnforcementState(c.Request().Context(), teamID, product)
		limits = h.UsageGuard.GetTeamPlanLimits(c.Request().Context(), teamID)
		if product == entities.ProductPantomath {
			allowedProducts, scheduledDeleteProducts = h.UsageGuard.GetPantomathAllowedProducts(c.Request().Context(), teamID)
		}
	}

	var logSettings *usage.LogSettings
	if h.UsageService != nil {
		logSettings, _ = h.UsageService.GetLogSettings(c.Request().Context(), teamID)
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"teamId":                  teamID,
		"tenant":                  tenant,
		"product":                 product,
		"state":                   state,
		"limits":                  limits,
		"allowedProducts":         allowedProducts,
		"scheduledDeleteProducts": scheduledDeleteProducts,
		"logSettings":             logSettings,
	})
}

func (h *Handlers) GetLogSettings(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.UsageService == nil {
		return echo.ErrServiceUnavailable
	}
	res, err := h.UsageService.GetLogSettings(c.Request().Context(), req.TeamID)
	if err != nil {
		c.Log.WithError(err).Error("failed to get log settings")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, res)
}

type PutLogSettingsRequest struct {
	TeamID               uint      `param:"teamId" validate:"required,numeric,gte=0"`
	RetentionDays        *int      `json:"retentionDays"`
	ColdRetentionDays    *int      `json:"coldRetentionDays"`
	RedactPII            *bool     `json:"redactPii"`
	RedactCustomPatterns *[]string `json:"redactCustomPatterns"`
	DropDebug            *bool     `json:"dropDebug"`
	DropHealthchecks     *bool     `json:"dropHealthchecks"`
}

func (h *Handlers) PutLogSettings(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutLogSettingsRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.UsageService == nil {
		return echo.ErrServiceUnavailable
	}
	res, err := h.UsageService.UpdateLogSettings(c.Request().Context(), req.TeamID, usage.UpdateLogSettingsInput{
		RetentionDays:        req.RetentionDays,
		ColdRetentionDays:    req.ColdRetentionDays,
		RedactPII:            req.RedactPII,
		RedactCustomPatterns: req.RedactCustomPatterns,
		DropDebug:            req.DropDebug,
		DropHealthchecks:     req.DropHealthchecks,
	})
	if err != nil {
		if strings.Contains(err.Error(), "exceeds your") {
			return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
				"code":       "UPGRADE_REQUIRED",
				"message":    err.Error(),
				"upgradeUrl": "/billing",
			})
		}
		c.Log.WithError(err).Error("failed to update log settings")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, res)
}

func (h *Handlers) GetRetentionSettings(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamParamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.UsageService == nil {
		return echo.ErrServiceUnavailable
	}
	res, err := h.UsageService.GetRetentionSettings(c.Request().Context(), req.TeamID)
	if err != nil {
		c.Log.WithError(err).Error("failed to get retention settings")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, res)
}

type PutRetentionSettingsRequest struct {
	TeamID                  uint `param:"teamId" validate:"required,numeric,gte=0"`
	MonitoringRetentionDays *int `json:"monitoringRetentionDays"`
	LogRetentionDays        *int `json:"logRetentionDays"`
	LogColdRetentionDays    *int `json:"logColdRetentionDays"`
	AgentRetentionDays      *int `json:"agentRetentionDays"`
}

func (h *Handlers) PutRetentionSettings(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutRetentionSettingsRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.UsageService == nil {
		return echo.ErrServiceUnavailable
	}
	res, err := h.UsageService.UpdateRetentionSettings(c.Request().Context(), req.TeamID, usage.UpdateRetentionSettingsInput{
		MonitoringRetentionDays: req.MonitoringRetentionDays,
		LogRetentionDays:        req.LogRetentionDays,
		LogColdRetentionDays:    req.LogColdRetentionDays,
		AgentRetentionDays:      req.AgentRetentionDays,
	})
	if err != nil {
		if strings.Contains(err.Error(), "exceeds your") {
			return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
				"code":       "UPGRADE_REQUIRED",
				"message":    err.Error(),
				"upgradeUrl": "/billing",
			})
		}
		c.Log.WithError(err).Error("failed to update retention settings")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, res)
}

type ValidateAPIKeyInternalRequest struct {
	APIKey string `json:"apiKey"`
}

func (h *Handlers) PostInternalValidateAPIKey(c echo.Context) error {
	if !h.requireInternalControlAuth(c) {
		return echo.ErrUnauthorized
	}

	var req ValidateAPIKeyInternalRequest
	if err := json.NewDecoder(c.Request().Body).Decode(&req); err != nil {
		return echo.ErrBadRequest
	}
	rawKey := strings.TrimSpace(req.APIKey)
	if rawKey == "" || h.ApiKeyService == nil {
		return c.JSON(http.StatusUnauthorized, map[string]interface{}{"valid": false})
	}
	apiKey, err := h.ApiKeyService.GetByPlaintext(c.Request().Context(), rawKey)
	if err != nil || apiKey == nil || apiKey.TeamID == 0 {
		return c.JSON(http.StatusUnauthorized, map[string]interface{}{"valid": false})
	}
	scopes := apiKey.Scopes
	if len(scopes) == 0 {
		scopes = []string{"all"}
	}
	entMap := map[string]map[string]interface{}{}
	if h.EntitlementService != nil {
		if ents, entErr := h.EntitlementService.GetEntitlements(c.Request().Context(), apiKey.TeamID); entErr == nil {
			for _, e := range ents {
				entMap[string(e.Product)] = map[string]interface{}{
					"enabled": e.Enabled,
					"tier":    string(entities.NormalizeTier(string(e.Tier))),
				}
			}
		}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"valid":        true,
		"teamId":       apiKey.TeamID,
		"tenant":       fmt.Sprintf("team_%d", apiKey.TeamID),
		"scopes":       scopes,
		"entitlements": entMap,
	})
}

type PutActivePantomathProductRequest struct {
	TeamID  uint   `param:"teamId" validate:"required,numeric,gte=0"`
	Product string `json:"product" validate:"required"`
}

func (h *Handlers) PutActivePantomathProduct(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutActivePantomathProductRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.UsageGuard == nil {
		return echo.ErrServiceUnavailable
	}
	if err := h.UsageGuard.SetActivePantomathProduct(c.Request().Context(), req.TeamID, req.Product); err != nil {
		c.Log.WithError(err).Error("failed to set active pantomath product")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"product": req.Product,
		"status":  "ACTIVE",
	})
}

type PostPantomathQueryRequest struct {
	TeamID      uint   `param:"teamId" validate:"required,numeric,gte=0"`
	Query       string `json:"query" validate:"required"`
	Product     string `json:"product"`
	Synthesize  *bool  `json:"synthesize"`
	AgenticLoop *bool  `json:"agenticLoop"`
	TopK        int    `json:"topK"`
	MaxHops     int    `json:"maxHops"`
}

func (h *Handlers) PostPantomathQuery(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostPantomathQueryRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.MCPGateway == nil {
		return echo.ErrServiceUnavailable
	}

	args := map[string]interface{}{
		"query": req.Query,
	}
	if strings.TrimSpace(req.Product) != "" {
		args["product"] = strings.TrimSpace(req.Product)
	}
	if req.Synthesize != nil {
		args["synthesize"] = *req.Synthesize
	}
	if req.AgenticLoop != nil {
		args["agentic_loop"] = *req.AgenticLoop
	}
	if req.TopK > 0 {
		args["top_k"] = req.TopK
	}
	if req.MaxHops >= 0 {
		args["max_hops"] = req.MaxHops
	}

	start := time.Now()
	result, err := h.MCPGateway.CallTool(c.Request().Context(), req.TeamID, "pantomath.ask_codebase", args)
	durationMs := time.Since(start).Milliseconds()
	if err != nil {
		c.Log.WithError(err).Error("pantomath query failed")
		return c.JSON(http.StatusBadGateway, map[string]interface{}{
			"error": err.Error(),
		})
	}
	if h.UsageService != nil {
		_ = h.UsageService.IncrementCounter(c.Request().Context(), req.TeamID, entities.ProductPantomath, "mcp_calls", 1)
	}

	var markdown string
	if result != nil && len(result.Content) > 0 {
		parts := make([]string, 0, len(result.Content))
		for _, item := range result.Content {
			if item.Text != "" {
				parts = append(parts, item.Text)
			}
		}
		markdown = strings.Join(parts, "\n\n")
	}

	return c.JSON(http.StatusOK, map[string]interface{}{
		"markdown":   markdown,
		"product":    req.Product,
		"durationMs": durationMs,
		"isError":    result != nil && result.IsError,
	})
}

type GetPantomathProductReposRequest struct {
	TeamID  uint   `param:"teamId" validate:"required,numeric,gte=0"`
	Product string `param:"product" validate:"required"`
}

func (h *Handlers) GetPantomathProductRepos(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[GetPantomathProductReposRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if h.MCPGateway == nil {
		return echo.ErrServiceUnavailable
	}

	result, err := h.MCPGateway.CallTool(c.Request().Context(), req.TeamID, "pantomath.list_repos", map[string]interface{}{
		"product": req.Product,
	})
	if err != nil {
		c.Log.WithError(err).WithField("product", req.Product).Error("pantomath list_repos failed")
		return c.JSON(http.StatusBadGateway, map[string]interface{}{
			"error": err.Error(),
		})
	}

	var rawText string
	if result != nil && len(result.Content) > 0 {
		rawText = result.Content[0].Text
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(rawText), &parsed); err != nil {
		return c.JSON(http.StatusOK, map[string]interface{}{
			"product": req.Product,
			"repos":   []string{},
			"count":   0,
			"source":  "unknown",
			"raw":     rawText,
		})
	}
	if parsed["repos"] == nil {
		parsed["repos"] = []string{}
	}
	return c.JSON(http.StatusOK, parsed)
}

var pantomathSlugSanitizer = regexp.MustCompile(`[^a-z0-9_]+`)

func normalizePantomathProductSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = pantomathSlugSanitizer.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

type PantomathIndexingOptions struct {
	Branch          string   `json:"branch"`
	ExcludePatterns []string `json:"excludePatterns"`
	GithubToken     string   `json:"githubToken"`
}

type CreatePantomathProductRequest struct {
	TeamID          uint     `param:"teamId" validate:"required,numeric,gte=0"`
	Product         string   `json:"product" validate:"required"`
	Repos           []string `json:"repos"`
	Branch          string   `json:"branch"`
	ExcludePatterns []string `json:"excludePatterns"`
	GithubToken     string   `json:"githubToken"`
}

func (h *Handlers) resolvePantomathMaxChunks(ctx echo.Context, teamID uint) int {
	maxChunks := 25000
	if h.UsageGuard != nil {
		limits := h.UsageGuard.GetTeamPlanLimits(ctx.Request().Context(), teamID)
		if v, ok := limits["maxVectorChunks"].(int); ok {
			if v < 0 {
				maxChunks = 1000000
			} else if v > 0 {
				maxChunks = v
			}
		}
	}
	return maxChunks
}

func (h *Handlers) doPantomathRequest(
	ctx context.Context,
	teamID uint,
	method string,
	path string,
	rawQuery string,
	payloadBytes []byte,
) (int, []byte, error) {
	tenant := fmt.Sprintf("team_%d", teamID)

	if h.DataPlaneRouter != nil {
		if enabled, err := h.DataPlaneRouter.IsBYOCEnabled(ctx, teamID, entities.ProductPantomath); err == nil && enabled {
			hdrs := http.Header{
				"Content-Type":       {"application/json"},
				"X-Opsway-Tenant-ID": {tenant},
			}
			// Never send Opsway internal shared secrets over customer BYOC tunnels;
			// authenticate with a short-lived team-scoped RS256 product-session JWT.
			if h.BYOCTokenMinter != nil {
				jwtTok, mintErr := h.BYOCTokenMinter(ctx, teamID)
				if mintErr != nil {
					return 0, nil, fmt.Errorf("failed to mint BYOC session token: %w", mintErr)
				}
				if trimmed := strings.TrimSpace(jwtTok); trimmed != "" {
					hdrs.Set("Authorization", "Bearer "+trimmed)
				}
			}
			resp, proxyErr := h.DataPlaneRouter.ProxyHTTP(ctx, teamID, entities.ProductPantomath, method, path, rawQuery, hdrs, payloadBytes)
			if proxyErr != nil {
				return 0, nil, fmt.Errorf("BYOC Agent Context data plane unreachable: %w", proxyErr)
			}
			return resp.Status, resp.Body, nil
		}
	}

	pantoURL := strings.TrimRight(h.PantomathURL, "/")
	if pantoURL == "" {
		pantoURL = "http://pantomath.pantomath.svc.cluster.local:8000"
	}
	targetURL := fmt.Sprintf("%s%s", pantoURL, path)
	if rawQuery != "" {
		targetURL = fmt.Sprintf("%s?%s", targetURL, rawQuery)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, targetURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return 0, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Opsway-Tenant-ID", tenant)
	if key := strings.TrimSpace(h.InternalAgentKey); key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, respBytes, nil
}

func (h *Handlers) createOrIndexPantomathProduct(c hs.AuthenticatedContext, teamID uint, rawProduct string, repos []string, opts PantomathIndexingOptions) error {
	product := normalizePantomathProductSlug(rawProduct)
	if product == "" {
		return c.JSON(http.StatusBadRequest, map[string]interface{}{
			"error": "Product name must contain alphanumeric characters.",
		})
	}

	if h.UsageGuard != nil {
		allowed, currentCount, maxProducts := h.UsageGuard.CanAddPantomathProduct(c.Request().Context(), teamID, product)
		if !allowed {
			return c.JSON(http.StatusPaymentRequired, map[string]interface{}{
				"code":       "UPGRADE_REQUIRED",
				"error":      fmt.Sprintf("Your plan allows up to %d Agent Context product(s) (%d currently active). Upgrade in Usage & Billing to add more.", maxProducts, currentCount),
				"upgradeUrl": "/billing",
			})
		}
	}

	tenant := fmt.Sprintf("team_%d", teamID)
	payloadMap := map[string]interface{}{
		"product":   product,
		"repos":     repos,
		"tenant":    tenant,
		"maxChunks": h.resolvePantomathMaxChunks(c, teamID),
	}
	if strings.TrimSpace(opts.Branch) != "" {
		payloadMap["branch"] = strings.TrimSpace(opts.Branch)
	}
	if opts.ExcludePatterns != nil {
		payloadMap["excludePatterns"] = opts.ExcludePatterns
	}
	if strings.TrimSpace(opts.GithubToken) != "" {
		payloadMap["githubToken"] = strings.TrimSpace(opts.GithubToken)
	}
	payloadBytes, _ := json.Marshal(payloadMap)

	statusCode, respBytes, err := h.doPantomathRequest(
		c.Request().Context(),
		teamID,
		http.MethodPost,
		"/v1/products",
		fmt.Sprintf("tenant=%s", tenant),
		payloadBytes,
	)
	if err != nil {
		c.Log.WithError(err).WithField("product", product).Error("failed to call pantomath create product")
		return c.JSON(http.StatusBadGateway, map[string]interface{}{
			"error": "Agent Context service is currently unreachable.",
		})
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		parsed = map[string]interface{}{"raw": string(respBytes)}
	}

	if statusCode >= 400 {
		return c.JSON(statusCode, parsed)
	}

	if h.UsageGuard != nil {
		if err := h.UsageGuard.RegisterPantomathProduct(c.Request().Context(), teamID, product); err != nil {
			c.Log.WithError(err).WithField("product", product).Warn("failed to register pantomath product lifecycle")
		}
	}

	return c.JSON(http.StatusAccepted, parsed)
}

func (h *Handlers) PostCreatePantomathProduct(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[CreatePantomathProductRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	return h.createOrIndexPantomathProduct(c, req.TeamID, req.Product, req.Repos, PantomathIndexingOptions{
		Branch:          req.Branch,
		ExcludePatterns: req.ExcludePatterns,
		GithubToken:     req.GithubToken,
	})
}

type AddPantomathProductReposRequest struct {
	TeamID          uint     `param:"teamId" validate:"required,numeric,gte=0"`
	Product         string   `param:"product" validate:"required"`
	Repos           []string `json:"repos" validate:"required"`
	Branch          string   `json:"branch"`
	ExcludePatterns []string `json:"excludePatterns"`
	GithubToken     string   `json:"githubToken"`
}

func (h *Handlers) PostAddPantomathProductRepos(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[AddPantomathProductReposRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	return h.createOrIndexPantomathProduct(c, req.TeamID, req.Product, req.Repos, PantomathIndexingOptions{
		Branch:          req.Branch,
		ExcludePatterns: req.ExcludePatterns,
		GithubToken:     req.GithubToken,
	})
}

func (h *Handlers) DeletePantomathProduct(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[GetPantomathProductReposRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	product := normalizePantomathProductSlug(req.Product)
	if product == "" {
		return echo.ErrBadRequest
	}
	if h.UsageGuard != nil {
		if err := h.UsageGuard.DeletePantomathProduct(c.Request().Context(), req.TeamID, product); err != nil {
			c.Log.WithError(err).WithField("product", product).Error("failed to delete pantomath product")
			return echo.ErrInternalServerError
		}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"status":  "deleted",
		"product": product,
	})
}

type SyncPantomathProductRequest struct {
	TeamID          uint     `param:"teamId" validate:"required,numeric,gte=0"`
	Product         string   `param:"product" validate:"required"`
	Branch          string   `json:"branch"`
	ExcludePatterns []string `json:"excludePatterns"`
	GithubToken     string   `json:"githubToken"`
}

func (h *Handlers) PostSyncPantomathProduct(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[SyncPantomathProductRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	product := normalizePantomathProductSlug(req.Product)
	if product == "" {
		return echo.ErrBadRequest
	}
	tenant := fmt.Sprintf("team_%d", req.TeamID)
	payloadMap := map[string]interface{}{
		"maxChunks": h.resolvePantomathMaxChunks(c, req.TeamID),
	}
	if strings.TrimSpace(req.Branch) != "" {
		payloadMap["branch"] = strings.TrimSpace(req.Branch)
	}
	if req.ExcludePatterns != nil {
		payloadMap["excludePatterns"] = req.ExcludePatterns
	}
	if strings.TrimSpace(req.GithubToken) != "" {
		payloadMap["githubToken"] = strings.TrimSpace(req.GithubToken)
	}
	payloadBytes, _ := json.Marshal(payloadMap)

	statusCode, respBytes, err := h.doPantomathRequest(
		c.Request().Context(),
		req.TeamID,
		http.MethodPost,
		fmt.Sprintf("/v1/products/%s/sync", product),
		fmt.Sprintf("tenant=%s", tenant),
		payloadBytes,
	)
	if err != nil {
		return c.JSON(http.StatusBadGateway, map[string]interface{}{"error": "Agent Context service is currently unreachable."})
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		parsed = map[string]interface{}{"raw": string(respBytes)}
	}
	return c.JSON(statusCode, parsed)
}

type DeletePantomathProductRepoRequest struct {
	TeamID  uint   `param:"teamId" validate:"required,numeric,gte=0"`
	Product string `param:"product" validate:"required"`
	Repo    string `json:"repo" query:"repo" validate:"required"`
}

func (h *Handlers) DeletePantomathProductRepo(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[DeletePantomathProductRepoRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	product := normalizePantomathProductSlug(req.Product)
	repo := strings.TrimSpace(req.Repo)
	if product == "" || repo == "" {
		return echo.ErrBadRequest
	}
	tenant := fmt.Sprintf("team_%d", req.TeamID)
	payloadBytes, _ := json.Marshal(map[string]string{"repo": repo})

	statusCode, respBytes, err := h.doPantomathRequest(
		c.Request().Context(),
		req.TeamID,
		http.MethodDelete,
		fmt.Sprintf("/v1/products/%s/repos", product),
		fmt.Sprintf("tenant=%s", tenant),
		payloadBytes,
	)
	if err != nil {
		return c.JSON(http.StatusBadGateway, map[string]interface{}{"error": "Agent Context service is currently unreachable."})
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		parsed = map[string]interface{}{"raw": string(respBytes)}
	}
	return c.JSON(statusCode, parsed)
}
