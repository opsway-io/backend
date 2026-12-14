package dataplanes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
)

var relayUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 64 * 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

func parseTeamIDParam(c echo.Context) (uint, error) {
	raw := strings.TrimSpace(c.Param("teamId"))
	parsed, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || parsed == 0 {
		return 0, echo.ErrBadRequest
	}
	return uint(parsed), nil
}

func parseProductParam(c echo.Context) (entities.ProductSlug, error) {
	raw := strings.TrimSpace(c.Param("product"))
	slug := entities.ProductSlug(raw)
	if !entities.IsSupportedDataPlaneProduct(slug) {
		return "", echo.NewHTTPError(http.StatusBadRequest, "unsupported product slug for data plane")
	}
	return slug, nil
}

// GetTeamDataPlanes returns all Opsway product data plane configurations & live tunnel states for a team.
func (h *Handlers) GetTeamDataPlanes(c hs.AuthenticatedContext) error {
	teamID, err := parseTeamIDParam(c)
	if err != nil {
		return err
	}
	items, err := h.DataPlaneService.ListForTeam(c.Request().Context(), teamID)
	if err != nil {
		h.Logger.WithError(err).WithField("teamId", teamID).Error("failed to list team data planes")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"dataPlanes": items,
	})
}

// GetTeamProductDataPlane returns deployment mode and live reverse-tunnel status for a single product.
func (h *Handlers) GetTeamProductDataPlane(c hs.AuthenticatedContext) error {
	teamID, err := parseTeamIDParam(c)
	if err != nil {
		return err
	}
	product, err := parseProductParam(c)
	if err != nil {
		return err
	}
	item, err := h.DataPlaneService.GetForTeamProduct(c.Request().Context(), teamID, product)
	if err != nil {
		h.Logger.WithError(err).WithField("teamId", teamID).Error("failed to get product data plane")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, item)
}

type PutDataPlaneRequest struct {
	Mode        string `json:"mode"`
	DisplayName string `json:"displayName"`
	Region      string `json:"region"`
}

func (h *Handlers) requireEnterpriseBYOC(c hs.AuthenticatedContext, teamID uint) error {
	if h.BillingService == nil {
		return nil
	}
	ctx := c.Request().Context()
	isOwner := false
	if h.PlatformService != nil {
		isOwner, _ = h.PlatformService.IsPlatformOwner(ctx, c.UserID)
	}
	if !isOwner && !h.BillingService.HasEnterprisePlatform(ctx, teamID) {
		return echo.NewHTTPError(http.StatusPaymentRequired, "BYOC Data Plane requires the Enterprise Platform add-on")
	}
	return nil
}

// PutTeamProductDataPlane switches between Model 1 (managed_saas) and Model 2 (byoc_tunnel).
func (h *Handlers) PutTeamProductDataPlane(c hs.AuthenticatedContext) error {
	teamID, err := parseTeamIDParam(c)
	if err != nil {
		return err
	}
	product, err := parseProductParam(c)
	if err != nil {
		return err
	}
	var req PutDataPlaneRequest
	if err := c.Bind(&req); err != nil {
		return echo.ErrBadRequest
	}
	mode := entities.NormalizeDataPlaneMode(req.Mode)
	if mode == entities.DataPlaneModeBYOCTunnel {
		if err := h.requireEnterpriseBYOC(c, teamID); err != nil {
			return err
		}
	}
	res, err := h.DataPlaneService.Configure(c.Request().Context(), teamID, product, dataplane.ConfigureInput{
		Mode:        mode,
		DisplayName: req.DisplayName,
		Region:      req.Region,
	})
	if err != nil {
		h.Logger.WithError(err).WithFields(map[string]interface{}{
			"teamId":  teamID,
			"product": product,
		}).Error("failed to configure team data plane")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, res)
}

// PostRotateDataPlaneToken rotates the customer's opsway_dp_... relay token and kicks any stale session.
func (h *Handlers) PostRotateDataPlaneToken(c hs.AuthenticatedContext) error {
	teamID, err := parseTeamIDParam(c)
	if err != nil {
		return err
	}
	product, err := parseProductParam(c)
	if err != nil {
		return err
	}
	if err := h.requireEnterpriseBYOC(c, teamID); err != nil {
		return err
	}
	res, err := h.DataPlaneService.RotateToken(c.Request().Context(), teamID, product)
	if err != nil {
		h.Logger.WithError(err).WithFields(map[string]interface{}{
			"teamId":  teamID,
			"product": product,
		}).Error("failed to rotate data plane token")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, res)
}

// DeleteTeamProductDataPlane resets a product back to Model 1 (managed_saas) and disconnects the tunnel.
func (h *Handlers) DeleteTeamProductDataPlane(c hs.AuthenticatedContext) error {
	teamID, err := parseTeamIDParam(c)
	if err != nil {
		return err
	}
	product, err := parseProductParam(c)
	if err != nil {
		return err
	}
	if err := h.DataPlaneService.Delete(c.Request().Context(), teamID, product); err != nil {
		h.Logger.WithError(err).WithFields(map[string]interface{}{
			"teamId":  teamID,
			"product": product,
		}).Error("failed to delete team data plane")
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusNoContent)
}

// GetRelayConnect upgrades an authenticated `opsway-relay` customer agent to a persistent reverse tunnel.
func (h *Handlers) GetRelayConnect(c echo.Context) error {
	rawToken := strings.TrimSpace(c.Request().Header.Get("X-Opsway-Relay-Token"))
	if rawToken == "" {
		authHdr := strings.TrimSpace(c.Request().Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(authHdr), "bearer ") {
			rawToken = strings.TrimSpace(authHdr[7:])
		}
	}
	if rawToken == "" {
		return echo.NewHTTPError(http.StatusUnauthorized, "missing relay token (use Authorization: Bearer or X-Opsway-Relay-Token header)")
	}

	rec, err := h.DataPlaneService.AuthenticateRelayToken(c.Request().Context(), rawToken)
	if err != nil {
		h.Logger.WithError(err).Warn("rejected BYOC relay tunnel connection")
		return echo.NewHTTPError(http.StatusUnauthorized, "invalid or disabled relay token")
	}

	conn, err := relayUpgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		h.Logger.WithError(err).Warn("failed to upgrade BYOC relay websocket")
		return err
	}

	initialMeta := dataplane.HelloFrame{
		AgentVersion: strings.TrimSpace(c.Request().Header.Get("X-Opsway-Agent-Version")),
		Region:       strings.TrimSpace(c.Request().Header.Get("X-Opsway-Relay-Region")),
	}
	h.DataPlaneService.ServeTunnel(rec.TeamID, rec.Product, conn, initialMeta)
	return nil
}

func (h *Handlers) mintProxySessionToken(ctx context.Context, userID, teamID uint, teamRole *entities.TeamRole) (string, error) {
	if h.AuthenticationService == nil {
		return "", errors.New("authentication service unavailable")
	}

	roleStr := string(entities.TeamRoleMember)
	if teamRole != nil && *teamRole != "" {
		roleStr = string(*teamRole)
	} else if h.TeamService != nil && userID > 0 {
		if r, err := h.TeamService.GetUserRole(ctx, teamID, userID); err == nil && r != nil {
			roleStr = string(*r)
		}
	}

	plan := string(entities.PaymentPlanFree)
	if h.TeamService != nil {
		if t, err := h.TeamService.GetByID(ctx, teamID); err == nil && t != nil {
			plan = string(entities.NormalizePaymentPlan(t.PaymentPlan))
		}
	}

	entMap := map[string]auth.ProductEntitlementClaim{}
	if h.EntitlementService != nil {
		if list, err := h.EntitlementService.GetEntitlements(ctx, teamID); err == nil {
			for _, item := range list {
				entMap[string(item.Product)] = auth.ProductEntitlementClaim{
					Enabled: item.Enabled,
					Tier:    string(entities.NormalizeTier(string(item.Tier))),
				}
			}
		}
	}

	isPlatformOwner := false
	if h.PlatformService != nil && userID > 0 {
		isPlatformOwner, _ = h.PlatformService.IsPlatformOwner(ctx, userID)
	}

	tok, _, err := h.AuthenticationService.GenerateProductSessionToken(ctx, auth.ProductSessionClaims{
		UserID:          userID,
		TeamID:          teamID,
		TenantID:        fmt.Sprintf("team_%d", teamID),
		Role:            roleStr,
		Plan:            plan,
		IsPlatformOwner: isPlatformOwner,
		Entitlements:    entMap,
	})
	return tok, err
}

// ProxyToDataPlane forwards an authenticated browser/UI API request over the team's live BYOC reverse tunnel.
func (h *Handlers) ProxyToDataPlane(c hs.AuthenticatedContext) error {
	teamID, err := parseTeamIDParam(c)
	if err != nil {
		return err
	}
	product, err := parseProductParam(c)
	if err != nil {
		return err
	}

	subPath := "/" + strings.TrimLeft(c.Param("*"), "/")
	bodyBytes, err := io.ReadAll(io.LimitReader(c.Request().Body, 20*1024*1024))
	if err != nil {
		return echo.ErrBadRequest
	}

	headers := c.Request().Header.Clone()
	if strings.TrimSpace(headers.Get("Authorization")) == "" && h.AuthenticationService != nil {
		tok, mintErr := h.mintProxySessionToken(c.Request().Context(), c.UserID, teamID, c.TeamRole)
		if mintErr != nil {
			h.Logger.WithError(mintErr).WithFields(map[string]interface{}{
				"teamId":  teamID,
				"userId":  c.UserID,
				"product": product,
			}).Error("failed to mint RS256 product session token for BYOC proxy")
			return echo.ErrInternalServerError
		}
		if strings.TrimSpace(tok) != "" {
			headers.Set("Authorization", "Bearer "+strings.TrimSpace(tok))
		}
	}

	resp, err := h.DataPlaneService.ProxyHTTP(
		c.Request().Context(),
		teamID,
		product,
		c.Request().Method,
		subPath,
		c.Request().URL.RawQuery,
		headers,
		bodyBytes,
	)
	if err != nil {
		if errors.Is(err, dataplane.ErrTunnelNotConnected) || errors.Is(err, dataplane.ErrTunnelClosed) {
			return c.JSON(http.StatusBadGateway, map[string]interface{}{
				"error":   "byoc_tunnel_offline",
				"message": "Your BYOC data plane reverse tunnel is currently disconnected. Verify opsway-relay is running in your cluster.",
			})
		}
		if errors.Is(err, dataplane.ErrTunnelTimeout) {
			return c.JSON(http.StatusGatewayTimeout, map[string]interface{}{
				"error":   "byoc_tunnel_timeout",
				"message": "Timed out waiting for a response from your BYOC data plane.",
			})
		}
		return c.JSON(http.StatusBadGateway, map[string]interface{}{
			"error":   "byoc_proxy_error",
			"message": err.Error(),
		})
	}

	for k, vals := range resp.Headers {
		if isUnsafeProxyResponseHeader(k) {
			continue
		}
		for _, v := range vals {
			c.Response().Header().Add(k, v)
		}
	}
	contentType := resp.Headers.Get("Content-Type")
	if contentType == "" {
		contentType = echo.MIMEApplicationJSON
	}
	lowerCT := strings.ToLower(contentType)
	if strings.Contains(lowerCT, "text/html") || strings.Contains(lowerCT, "image/svg+xml") || strings.Contains(lowerCT, "application/xhtml") {
		contentType = "text/plain; charset=utf-8"
		c.Response().Header().Set("Content-Type", contentType)
	}
	return c.Blob(resp.Status, contentType, resp.Body)
}

func isUnsafeProxyResponseHeader(name string) bool {
	k := strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(k, "access-control-") {
		return true
	}
	switch k {
	case "set-cookie",
		"content-security-policy",
		"content-security-policy-report-only",
		"x-frame-options",
		"strict-transport-security",
		"content-length":
		return true
	}
	return false
}
