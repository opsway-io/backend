package apikeys

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/rest/handlers"
	mw "github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/team"
	"github.com/sirupsen/logrus"
)

type Handlers struct {
	ApiKeyService      apikey.Service
	LifecyclePublisher hubcontrol.LifecyclePublisher
}

func Register(
	e *echo.Group,
	logger *logrus.Entry,
	teamService team.Service,
	apiKeyService apikey.Service,
	lifecyclePublisher ...hubcontrol.LifecyclePublisher,
) {
	RegisterWithKeyAuth(e, nil, nil, logger, teamService, apiKeyService, lifecyclePublisher...)
}

// RegisterWithKeyAuth mounts API key management on root. Requests with a user
// session go through sessionMiddleware (auth guard, audit) and the team and role
// guards. Requests authenticated with an "opsway_" key that has the admin
// scope and belongs to the path's team are let through as well, so tools like
// the Terraform provider can manage keys; they still pass auditMiddleware.
// With nil sessionMiddleware, e is assumed to be authenticated already and
// key auth is disabled.
func RegisterWithKeyAuth(
	e *echo.Group,
	sessionMiddleware []echo.MiddlewareFunc,
	auditMiddleware echo.MiddlewareFunc,
	logger *logrus.Entry,
	teamService team.Service,
	apiKeyService apikey.Service,
	lifecyclePublisher ...hubcontrol.LifecyclePublisher,
) {
	var pub hubcontrol.LifecyclePublisher
	if len(lifecyclePublisher) > 0 {
		pub = lifecyclePublisher[0]
	}
	h := &Handlers{
		ApiKeyService:      apiKeyService,
		LifecyclePublisher: pub,
	}

	TeamGuard := mw.TeamGuardFactory(logger, teamService)
	AllowedRoles := mw.RoleGuardFactory(logger, teamService)
	AuthHandler := handlers.AuthenticatedHandlerFactory(logger)
	keyAuth := sessionMiddleware != nil

	route := func(handler handlers.AuthenticatedHandlerFunc, adminOnly bool) echo.HandlerFunc {
		guards := []echo.MiddlewareFunc{TeamGuard()}
		if adminOnly {
			guards = append(guards, AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
		}
		if keyAuth {
			guards = append(append([]echo.MiddlewareFunc{}, sessionMiddleware...), guards...)
		}
		session := chain(AuthHandler(handler), guards...)
		if !keyAuth {
			return session
		}
		viaKey := func(c echo.Context) error {
			return handler(handlers.AuthenticatedContext{Context: c, Log: logger.WithField("auth", "api_key")})
		}
		if auditMiddleware != nil {
			viaKey = auditMiddleware(viaKey)
		}
		return func(c echo.Context) error {
			raw, isKey := bearerAPIKey(c)
			if !isKey {
				return session(c)
			}
			key, err := apiKeyService.GetByPlaintext(c.Request().Context(), raw)
			if err != nil || key == nil {
				return echo.ErrUnauthorized
			}
			if !hasAdminScope(key.Scopes) {
				return echo.NewHTTPError(http.StatusForbidden, "API key requires the 'admin' scope")
			}
			if teamID, perr := strconv.ParseUint(c.Param("teamId"), 10, 64); perr != nil || uint(teamID) != key.TeamID {
				return echo.ErrForbidden
			}
			return viaKey(c)
		}
	}

	for _, basePath := range []string{"/teams/:teamId/apikeys", "/teams/:teamId/api-keys"} {
		g := e.Group(basePath)
		g.GET("", route(h.GetApiKeys, false))
		g.POST("", route(h.PostApiKey, true))
		g.DELETE("/:keyId", route(h.DeleteApiKey, true))
	}
}

func chain(h echo.HandlerFunc, m ...echo.MiddlewareFunc) echo.HandlerFunc {
	for i := len(m) - 1; i >= 0; i-- {
		h = m[i](h)
	}
	return h
}

// bearerAPIKey returns the team API key from the Authorization header. A
// session cookie always wins, so browsers are never treated as key clients.
func bearerAPIKey(c echo.Context) (string, bool) {
	if ck, err := c.Cookie("access_token"); err == nil && ck.Value != "" {
		return "", false
	}
	typ, tok, ok := strings.Cut(c.Request().Header.Get("Authorization"), " ")
	if !ok || typ != "Bearer" || !strings.HasPrefix(tok, "opsway_") {
		return "", false
	}
	return tok, true
}

func hasAdminScope(scopes []string) bool {
	for _, s := range scopes {
		if s == "admin" {
			return true
		}
	}
	return false
}
