package dataplanes

import (
	"github.com/labstack/echo/v4"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entitlement"
	"github.com/opsway-io/backend/internal/platform"
	"github.com/opsway-io/backend/internal/rest/handlers"
	mw "github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/team"
	"github.com/sirupsen/logrus"
)

type Handlers struct {
	DataPlaneService      dataplane.Service
	TeamService           team.Service
	BillingService        billing.Service
	PlatformService       platform.Service
	AuthenticationService auth.Service
	EntitlementService    entitlement.Service
	Logger                *logrus.Entry
}

func Register(
	root *echo.Group,
	teamGroup *echo.Group,
	logger *logrus.Entry,
	dataPlaneService dataplane.Service,
	teamService team.Service,
	billingService billing.Service,
	platformService platform.Service,
	authenticationService auth.Service,
	entitlementService entitlement.Service,
) {
	h := &Handlers{
		DataPlaneService:      dataPlaneService,
		TeamService:           teamService,
		BillingService:        billingService,
		PlatformService:       platformService,
		AuthenticationService: authenticationService,
		EntitlementService:    entitlementService,
		Logger:                logger,
	}

	AuthHandler := handlers.AuthenticatedHandlerFactory(logger)
	AllowedRoles := mw.RoleGuardFactory(logger, teamService)

	// Outbound reverse-tunnel endpoint for customer-hosted `opsway-relay` agents.
	// Authenticated via `Authorization: Bearer opsway_dp_...` or `X-Opsway-Relay-Token`.
	root.GET("/relay/connect", h.GetRelayConnect)

	// Team Data Plane management (read for all team members, mutate for Admin/Owner).
	teamGroup.GET("/data-planes", AuthHandler(h.GetTeamDataPlanes))
	teamGroup.GET("/data-planes/:product", AuthHandler(h.GetTeamProductDataPlane))
	teamGroup.PUT("/data-planes/:product", AuthHandler(h.PutTeamProductDataPlane), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamGroup.POST("/data-planes/:product/rotate-token", AuthHandler(h.PostRotateDataPlaneToken), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamGroup.DELETE("/data-planes/:product", AuthHandler(h.DeleteTeamProductDataPlane), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))

	// Authenticated HTTP proxy forwarding browser/UI API calls over the team's active BYOC reverse tunnel.
	teamGroup.Any("/data-planes/:product/proxy/*", AuthHandler(h.ProxyToDataPlane))
	teamGroup.Any("/data-planes/:product/proxy", AuthHandler(h.ProxyToDataPlane))
}
