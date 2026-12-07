package apikeys

import (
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

	for _, basePath := range []string{"/teams/:teamId/apikeys", "/teams/:teamId/api-keys"} {
		apikeysGroup := e.Group(
			basePath,
			TeamGuard(),
		)

		apikeysGroup.GET("", AuthHandler(h.GetApiKeys))
		apikeysGroup.POST("", AuthHandler(h.PostApiKey), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
		apikeysGroup.DELETE("/:keyId", AuthHandler(h.DeleteApiKey), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	}
}
