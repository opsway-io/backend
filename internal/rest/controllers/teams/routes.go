package teams

import (
	"context"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/escalation"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/rest/handlers"
	mw "github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/sirupsen/logrus"
)

type DataPlaneCleaner interface {
	DeleteAllForTeam(ctx context.Context, teamID uint) error
}

type Handlers struct {
	AuthenticationService authentication.Service
	TeamService           team.Service
	UserService           user.Service
	BillingService        billing.Service
	EscalationService     escalation.Service
	LifecyclePublisher    hubcontrol.LifecyclePublisher
	DataPlaneCleaner      DataPlaneCleaner
}

func Register(
	e *echo.Group,
	logger *logrus.Entry,
	teamService team.Service,
	userService user.Service,
	billingService billing.Service,
	escalationService escalation.Service,
	lifecyclePublisher ...hubcontrol.LifecyclePublisher,
) *echo.Group {
	return RegisterWithOptions(e, logger, teamService, userService, billingService, escalationService, nil, lifecyclePublisher...)
}

func RegisterWithOptions(
	e *echo.Group,
	logger *logrus.Entry,
	teamService team.Service,
	userService user.Service,
	billingService billing.Service,
	escalationService escalation.Service,
	dataPlaneCleaner DataPlaneCleaner,
	lifecyclePublisher ...hubcontrol.LifecyclePublisher,
) *echo.Group {
	var pub hubcontrol.LifecyclePublisher
	if len(lifecyclePublisher) > 0 {
		pub = lifecyclePublisher[0]
	}
	h := &Handlers{
		TeamService:        teamService,
		UserService:        userService,
		BillingService:     billingService,
		EscalationService:  escalationService,
		LifecyclePublisher: pub,
		DataPlaneCleaner:   dataPlaneCleaner,
	}

	TeamGuard := mw.TeamGuardFactory(logger, teamService)
	AllowedRoles := mw.RoleGuardFactory(logger, teamService)

	AuthHandler := handlers.AuthenticatedHandlerFactory(logger)

	e.POST("/teams", AuthHandler(h.PostTeam))
	e.POST("/teams/available", AuthHandler(h.PostTeamAvailable))
	e.POST("/teams/invites/accept", AuthHandler(h.PostTeamInvitesAccept))
	teamsGroup := e.Group(
		"/teams/:teamId",
		TeamGuard(),
	)

	teamsGroup.GET("", AuthHandler(h.GetTeam))
	teamsGroup.PUT("", AuthHandler(h.PutTeam), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.DELETE("", AuthHandler(h.DeleteTeam), AllowedRoles(mw.UserRoleOwner))
	teamsGroup.POST("/integrations/test", AuthHandler(h.PostTestTeamIntegration), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))

	teamsGroup.GET("/users", AuthHandler(h.GetTeamUsers))
	teamsGroup.DELETE("/users/:userId", AuthHandler(h.DeleteTeamUser), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.PUT("/users/:userId", AuthHandler(h.PutTeamUser), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))

	teamsGroup.GET("/users/invites", AuthHandler(h.GetTeamUsersInvites), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.POST("/users/invites", AuthHandler(h.PostTeamUsersInvites), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.DELETE("/users/invites/:email", AuthHandler(h.DeleteTeamUsersInvites), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))

	teamsGroup.PUT("/avatar", AuthHandler(h.PutTeamAvatar), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.DELETE("/avatar", AuthHandler(h.DeleteTeamAvatar), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))

	teamsGroup.GET("/config", AuthHandler(h.PostConfig), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.POST("/create-checkout-session", AuthHandler(h.PostCreateCheckoutSession), AllowedRoles(mw.UserRoleOwner))
	teamsGroup.GET("/checkout-session", AuthHandler(h.GetCheckoutSession), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.POST("/customer-portal", AuthHandler(h.PostCustomerPortal), AllowedRoles(mw.UserRoleOwner))
	teamsGroup.GET("/customer-session", AuthHandler(h.GetCustomerSession), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.GET("/products", AuthHandler(h.GetProducts), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.GET("/billing/summary", AuthHandler(h.GetBillingSummary))
	teamsGroup.POST("/billing/addons", AuthHandler(h.PostProductAddon), AllowedRoles(mw.UserRoleOwner))
	teamsGroup.POST("/billing/resume", AuthHandler(h.PostResumeSubscription), AllowedRoles(mw.UserRoleOwner))

	teamsGroup.GET("/escalation", AuthHandler(h.GetEscalationPolicy), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))
	teamsGroup.PUT("/escalation", AuthHandler(h.PutEscalationPolicy), AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin))

	return teamsGroup
}
