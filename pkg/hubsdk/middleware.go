package hubsdk

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
)

const identityContextKey = "opsway_hub_identity"

func GetIdentity(c echo.Context) (*Identity, bool) {
	v := c.Get(identityContextKey)
	if v == nil {
		return nil, false
	}
	id, ok := v.(*Identity)
	return id, ok && id != nil
}

// AuthMiddleware authenticates requests to any standalone Opsway product API using:
// 1. Internal service token (Bearer <internalKey> + X-Opsway-Tenant-ID)
// 2. Scoped Team API key (Bearer opsway_...) validated via Hub /v1/internal/validate-api-key
// 3. Hub-issued RS256 Product Session JWT verified statelessly via Hub /.well-known/jwks.json
func (c *Client) AuthMiddleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx echo.Context) error {
			authHeader := strings.TrimSpace(ctx.Request().Header.Get("Authorization"))
			if !strings.HasPrefix(authHeader, "Bearer ") {
				return echo.ErrUnauthorized
			}
			token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			if token == "" {
				return echo.ErrUnauthorized
			}

			// 1. Internal service-to-service token
			if c.internalKey != "" && subtle.ConstantTimeCompare([]byte(token), []byte(c.internalKey)) == 1 {
				tenant := strings.TrimSpace(ctx.Request().Header.Get("X-Opsway-Tenant-ID"))
				teamID := parseTeamFromTenant(tenant)
				if teamID == 0 {
					if rawTeam := strings.TrimSpace(ctx.Param("teamId")); rawTeam != "" {
						if parsed, err := strconv.ParseUint(rawTeam, 10, 64); err == nil {
							teamID = uint(parsed)
							tenant = fmt.Sprintf("team_%d", teamID)
						}
					}
				}
				ctx.Set(identityContextKey, &Identity{
					AuthMethod: "internal",
					TeamID:     teamID,
					TenantID:   tenant,
					Role:       "OWNER",
					Scopes:     []string{"all"},
				})
				return next(ctx)
			}

			// 2. Scoped Team API Key (opsway_...)
			if strings.HasPrefix(token, "opsway_") {
				validated, err := c.ValidateAPIKey(ctx.Request().Context(), token)
				if err != nil || validated == nil || !validated.Valid {
					return echo.ErrUnauthorized
				}
				// Publishable client keys are write-only and restricted to ClientIngestMiddleware routes.
				if validated.IsClientIngestOnly() {
					return echo.ErrForbidden
				}
				role := "MEMBER"
				for _, s := range validated.Scopes {
					if s == "all" || s == "admin" {
						role = "ADMIN"
						break
					}
				}
				ctx.Set(identityContextKey, &Identity{
					AuthMethod:     "api_key",
					TeamID:         validated.TeamID,
					TenantID:       validated.Tenant,
					Role:           role,
					Scopes:         validated.Scopes,
					AppID:          validated.AppID,
					AllowedOrigins: validated.AllowedOrigins,
					Entitlements:   validated.Entitlements,
				})
				return next(ctx)
			}

			// 3. Hub RS256 Product Session JWT
			claims, err := c.JWKS.Verify(ctx.Request().Context(), token)
			if err != nil || claims == nil {
				return echo.ErrUnauthorized
			}
			ctx.Set(identityContextKey, &Identity{
				AuthMethod:      "jwt",
				UserID:          claims.UserID,
				TeamID:          claims.TeamID,
				TenantID:        claims.TenantID,
				Role:            claims.Role,
				Plan:            claims.Plan,
				IsPlatformOwner: claims.IsPlatformOwner,
				Entitlements:    claims.Entitlements,
				PlatformVisible: claims.PlatformVisible,
			})
			return next(ctx)
		}
	}
}

// RequireProduct ensures the authenticated team has the specified product enabled and,
// if a :teamId path parameter is present, enforces strict tenant boundary isolation.
func RequireProduct(product string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx echo.Context) error {
			id, ok := GetIdentity(ctx)
			if !ok {
				return echo.ErrUnauthorized
			}
			if paramTeam := strings.TrimSpace(ctx.Param("teamId")); paramTeam != "" {
				parsed, err := strconv.ParseUint(paramTeam, 10, 64)
				if err != nil {
					return echo.ErrBadRequest
				}
				if id.AuthMethod != "internal" && id.TeamID != 0 && uint(parsed) != id.TeamID {
					return echo.ErrForbidden
				}
			}
			if !id.HasProductAccess(product) {
				return ctx.JSON(http.StatusForbidden, map[string]interface{}{
					"code":    "PRODUCT_DISABLED",
					"product": product,
					"message": "This product is not enabled for your team. Manage entitlements in Opsway Hub.",
					"hubUrl":  "https://my.opsway.eu/billing?product=" + product,
				})
			}
			return next(ctx)
		}
	}
}

func roleRank(role string) int {
	switch strings.ToUpper(strings.TrimSpace(role)) {
	case "OWNER":
		return 3
	case "ADMIN":
		return 2
	case "MEMBER":
		return 1
	default:
		return 0
	}
}

// RequireScope ensures API-key callers hold the required scope (JWT/internal pass through).
func RequireScope(scope string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx echo.Context) error {
			id, ok := GetIdentity(ctx)
			if !ok {
				return echo.ErrUnauthorized
			}
			if !id.HasScope(scope) {
				return echo.ErrForbidden
			}
			return next(ctx)
		}
	}
}

// RequireRole enforces minimum team RBAC role (MEMBER < ADMIN < OWNER).
func RequireRole(minRole string) echo.MiddlewareFunc {
	required := roleRank(minRole)
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx echo.Context) error {
			id, ok := GetIdentity(ctx)
			if !ok {
				return echo.ErrUnauthorized
			}
			if id.AuthMethod == "internal" || id.IsPlatformOwner {
				return next(ctx)
			}
			if roleRank(id.Role) < required {
				return echo.ErrForbidden
			}
			return next(ctx)
		}
	}
}

func parseTeamFromTenant(tenant string) uint {
	t := strings.TrimSpace(tenant)
	if strings.HasPrefix(t, "team_") {
		if parsed, err := strconv.ParseUint(strings.TrimPrefix(t, "team_"), 10, 64); err == nil {
			return uint(parsed)
		}
	} else if parsed, err := strconv.ParseUint(t, 10, 64); err == nil {
		return uint(parsed)
	}
	return 0
}
