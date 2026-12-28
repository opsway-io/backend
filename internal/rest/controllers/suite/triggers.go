package suite

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
)

// Autonomous Agents owns agent configuration, trigger rules, agent events,
// investigations and remediations. Hub keeps the historical
// /v1/teams/:teamId/... URLs for existing clients and forwards them to the
// agents product after applying its own session, product and role guards.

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

func (h *Handlers) checkInternalAuth(c echo.Context) bool {
	return h.requireInternalControlAuth(c)
}

func (h *Handlers) agentsHTTPClient() *http.Client {
	if h.httpClient != nil {
		return h.httpClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// forwardToAgents relays the request to path on the agents product,
// authenticated with the agents internal key and scoped to teamID (0 keeps
// any tenant header the caller sent). userID, when known, is passed on for
// audit trails such as remediation approvals.
func (h *Handlers) forwardToAgents(c echo.Context, path string, teamID, userID uint) error {
	ep, ok := h.Products.Endpoint(string(entities.ProductManagedAgent))
	if !ok {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "autonomous agents service is not configured")
	}
	body, err := io.ReadAll(io.LimitReader(c.Request().Body, 1<<20))
	if err != nil {
		return echo.ErrBadRequest
	}
	target := ep.URL + path
	if raw := c.Request().URL.RawQuery; raw != "" {
		target += "?" + raw
	}
	req, err := http.NewRequestWithContext(c.Request().Context(), c.Request().Method, target, bytes.NewReader(body))
	if err != nil {
		return echo.ErrInternalServerError
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ep.InternalKey)
	if teamID > 0 {
		req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
	} else if tenant := c.Request().Header.Get("X-Opsway-Tenant-ID"); tenant != "" {
		req.Header.Set("X-Opsway-Tenant-ID", tenant)
	}
	if userID > 0 {
		req.Header.Set("X-Opsway-User-Id", strconv.FormatUint(uint64(userID), 10))
	}

	resp, err := h.agentsHTTPClient().Do(req)
	if err != nil {
		if h.Logger != nil {
			h.Logger.WithError(err).WithField("path", path).Warn("failed forwarding to autonomous agents service")
		}
		return echo.NewHTTPError(http.StatusBadGateway, "autonomous agents service unavailable")
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	return c.Blob(resp.StatusCode, ct, respBody)
}

// ForwardTeamToAgents forwards a team-scoped route under the same path.
func (h *Handlers) ForwardTeamToAgents(c hs.AuthenticatedContext) error {
	teamID, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
	if err != nil || teamID == 0 {
		return echo.ErrBadRequest
	}
	return h.forwardToAgents(c, c.Request().URL.Path, uint(teamID), c.UserID)
}

// PostTeamAgentEventWithApiKeyOrSession accepts either a scoped Team API Key
// ("Bearer opsway_...") with ingest scope or the user session chain.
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
			return h.forwardToAgents(c, c.Request().URL.Path, apiKey.TeamID, 0)
		}
		return sessionHandler(c)
	}
}

// GetInternalAgentTriggers serves the log-search evaluator's trigger rules.
func (h *Handlers) GetInternalAgentTriggers(c echo.Context) error {
	if !h.checkInternalAuth(c) {
		return echo.ErrUnauthorized
	}
	return h.forwardToAgents(c, "/v1/internal/triggers", 0, 0)
}

// PostInternalAgentEvent accepts product events (log-search, monitoring)
// that may start an investigation.
func (h *Handlers) PostInternalAgentEvent(c echo.Context) error {
	if !h.checkInternalAuth(c) {
		return echo.ErrUnauthorized
	}
	return h.forwardToAgents(c, "/v1/internal/events", 0, 0)
}
