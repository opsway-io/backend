package authentication

import (
	"fmt"
	"net/http"

	"github.com/labstack/echo/v4"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
)

type PostActiveTeamRequest struct {
	TeamID uint `json:"teamId" validate:"required,gt=0"`
}

type PostProductSessionRequest struct {
	TeamID uint `json:"teamId"`
}

func (h *Handlers) GetJWKS(c echo.Context) error {
	jwks, err := h.AuthenticationService.GetJWKS(c.Request().Context())
	if err != nil {
		return echo.ErrInternalServerError
	}
	c.Response().Header().Set("Cache-Control", "public, max-age=300")
	return c.JSON(http.StatusOK, jwks)
}

func (h *Handlers) PostActiveTeam(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostActiveTeamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}

	role, err := h.TeamService.GetUserRole(c.Request().Context(), req.TeamID, c.UserID)
	if err != nil || role == nil {
		return echo.ErrForbidden
	}

	_ = h.CookieService.SetActiveTeamID(c, req.TeamID)
	return c.JSON(http.StatusOK, map[string]interface{}{
		"teamId":   req.TeamID,
		"tenantId": fmt.Sprintf("team_%d", req.TeamID),
		"role":     string(*role),
	})
}

func (h *Handlers) PostProductSession(c hs.AuthenticatedContext) error {
	var req PostProductSessionRequest
	_ = c.Bind(&req)

	teamID := req.TeamID
	if teamID == 0 {
		if cookieTeamID, ok := h.CookieService.GetActiveTeamID(c); ok {
			teamID = cookieTeamID
		}
	}

	ctx := c.Request().Context()
	u, err := h.UserService.GetUserAndTeamsByUserID(ctx, c.UserID)
	if err != nil || u == nil {
		return echo.ErrUnauthorized
	}

	if teamID == 0 && len(u.Teams) > 0 {
		teamID = u.Teams[0].ID
	}
	if teamID == 0 {
		return echo.NewHTTPError(http.StatusConflict, "user has no active team")
	}

	role, err := h.TeamService.GetUserRole(ctx, teamID, c.UserID)
	if err != nil || role == nil {
		// Fall back to first team if cookie referenced a team the user no longer belongs to.
		if len(u.Teams) == 0 {
			return echo.ErrForbidden
		}
		teamID = u.Teams[0].ID
		role, err = h.TeamService.GetUserRole(ctx, teamID, c.UserID)
		if err != nil || role == nil {
			return echo.ErrForbidden
		}
	}

	teamEntity, err := h.TeamService.GetByID(ctx, teamID)
	if err != nil || teamEntity == nil {
		return echo.ErrNotFound
	}

	entitlementMap := map[string]auth.ProductEntitlementClaim{}
	if h.EntitlementService != nil {
		if list, entErr := h.EntitlementService.GetEntitlements(ctx, teamID); entErr == nil {
			for _, item := range list {
				entitlementMap[string(item.Product)] = auth.ProductEntitlementClaim{
					Enabled: item.Enabled,
					Tier:    string(entities.NormalizeTier(string(item.Tier))),
				}
			}
		}
	}

	platformVisible := []string{}
	isPlatformOwner := u.IsPlatformOwner
	if h.PlatformService != nil {
		tid := teamID
		if owner, vis, visErr := h.PlatformService.GetUserProductVisibility(ctx, c.UserID, &tid); visErr == nil {
			isPlatformOwner = owner
			for slug, visible := range vis {
				if visible {
					platformVisible = append(platformVisible, string(slug))
				}
			}
		}
	}

	tenantID := fmt.Sprintf("team_%d", teamID)
	plan := string(entities.NormalizePaymentPlan(teamEntity.PaymentPlan))
	claims := auth.ProductSessionClaims{
		UserID:          c.UserID,
		TeamID:          teamID,
		TenantID:        tenantID,
		Role:            string(*role),
		Plan:            plan,
		IsPlatformOwner: isPlatformOwner,
		Entitlements:    entitlementMap,
		PlatformVisible: platformVisible,
	}

	tokenStr, ttl, err := h.AuthenticationService.GenerateProductSessionToken(ctx, claims)
	if err != nil {
		c.Log.WithError(err).Error("failed to generate RS256 product session token")
		return echo.ErrInternalServerError
	}

	_ = h.CookieService.SetActiveTeamID(c, teamID)

	return c.JSON(http.StatusOK, map[string]interface{}{
		"token":           tokenStr,
		"expiresIn":       int(ttl.Seconds()),
		"userId":          c.UserID,
		"teamId":          teamID,
		"tenantId":        tenantID,
		"role":            claims.Role,
		"plan":            claims.Plan,
		"isPlatformOwner": claims.IsPlatformOwner,
		"entitlements":    claims.Entitlements,
		"platformVisible": claims.PlatformVisible,
	})
}
