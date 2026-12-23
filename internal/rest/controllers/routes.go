package controllers

import (
	"context"
	"fmt"
	"strconv"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/alerting"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/auditlog"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/catalog"
	"github.com/opsway-io/backend/internal/changelog"
	"github.com/opsway-io/backend/internal/check"
	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entitlement"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/escalation"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/heartbeats"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/investigation"
	"github.com/opsway-io/backend/internal/llm"
	"github.com/opsway-io/backend/internal/maintenance"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/opsway-io/backend/internal/mfa"
	"github.com/opsway-io/backend/internal/monitor"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/passkey"
	"github.com/opsway-io/backend/internal/sso"
	"github.com/opsway-io/backend/internal/platform"
	proberService "github.com/opsway-io/backend/internal/prober"
	"github.com/opsway-io/backend/internal/report"
	alertingController "github.com/opsway-io/backend/internal/rest/controllers/alerting"
	"github.com/opsway-io/backend/internal/rest/controllers/apikeys"
	"github.com/opsway-io/backend/internal/rest/controllers/authentication"
	"github.com/opsway-io/backend/internal/rest/controllers/changelogs"
	"github.com/opsway-io/backend/internal/rest/controllers/dataplanes"
	"github.com/opsway-io/backend/internal/rest/controllers/healthz"
	heartbeatsController "github.com/opsway-io/backend/internal/rest/controllers/heartbeats"
	"github.com/opsway-io/backend/internal/rest/controllers/incidents"
	maintenanceController "github.com/opsway-io/backend/internal/rest/controllers/maintenance"
	"github.com/opsway-io/backend/internal/rest/controllers/metrics"
	"github.com/opsway-io/backend/internal/rest/controllers/monitors"
	platformController "github.com/opsway-io/backend/internal/rest/controllers/platform"
	"github.com/opsway-io/backend/internal/rest/controllers/prober"
	"github.com/opsway-io/backend/internal/rest/controllers/prometheus"
	ssoController "github.com/opsway-io/backend/internal/rest/controllers/sso"
	"github.com/opsway-io/backend/internal/rest/controllers/reports"
	"github.com/opsway-io/backend/internal/rest/controllers/statuspages"
	"github.com/opsway-io/backend/internal/rest/controllers/suite"
	"github.com/opsway-io/backend/internal/rest/controllers/teams"
	"github.com/opsway-io/backend/internal/rest/controllers/users"
	"github.com/opsway-io/backend/internal/rest/controllers/webhooks"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/statuspage"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/usage"
	"github.com/opsway-io/backend/internal/user"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

func Register(
	e *echo.Echo,
	logger *logrus.Entry,
	oAuthConfig *authentication.OAuthConfig,
	authConfig *auth.Config,
	cookieService helpers.CookieService,
	authenticationService auth.Service,
	userService user.Service,
	teamService team.Service,
	alertingService alerting.Service,
	monitorService monitor.Service,
	checkService check.Service,
	billingService billing.Service,
	changelogService changelog.Service,
	heartbeatService heartbeats.Service,
	incidentService incident.Service,
	maintenanceService maintenance.Service,
	reportsService report.Service,
	statusPageService statuspage.Service,
	escalationService escalation.Service,
	eventService event.Service,
	apiKeyService apikey.Service,
	emailSender email.Sender,
	proberService proberService.Service,
	db *gorm.DB,
	ch *gorm.DB,
	redisClient *redis.Client,
	statusPageBaseURL string,
	agentLLMClient llm.Client,
	mcpGatewayCfg mcp.GatewayConfig,
) {
	// Root-level RS256 JWKS discovery endpoint for all Opsway product backends
	e.GET("/.well-known/jwks.json", func(c echo.Context) error {
		jwks, err := authenticationService.GetJWKS(c.Request().Context())
		if err != nil {
			return echo.ErrInternalServerError
		}
		c.Response().Header().Set("Cache-Control", "public, max-age=300")
		return c.JSON(200, jwks)
	})

	AuthGuard := middleware.AuthGuardFactory(logger, authenticationService)

	auditLogService := auditlog.NewService(db)

	root := e.Group(
		"/v1",
	)

	authRoot := root.Group(
		"",
		AuthGuard(),
		auditLogService.Middleware(),
	)

	if mcpGatewayCfg.LogSearchURL == "" {
		mcpGatewayCfg.LogSearchURL = "http://log-search.log-search.svc.cluster.local:8080"
	}
	if mcpGatewayCfg.LogSearchPublicURL == "" {
		mcpGatewayCfg.LogSearchPublicURL = "https://logs.opsway.eu"
	}
	if mcpGatewayCfg.PantomathURL == "" {
		mcpGatewayCfg.PantomathURL = "http://pantomath.pantomath.svc.cluster.local:8000"
	}
	entitlementService := entitlement.NewService(db)
	mintBYOCTeamToken := func(ctx context.Context, teamID uint) (string, error) {
		if authenticationService == nil {
			return "", fmt.Errorf("authentication service unavailable")
		}
		plan := string(entities.PaymentPlanFree)
		if teamService != nil {
			if t, err := teamService.GetByID(ctx, teamID); err == nil && t != nil {
				plan = string(entities.NormalizePaymentPlan(t.PaymentPlan))
			}
		}
		entMap := map[string]auth.ProductEntitlementClaim{}
		if entitlementService != nil {
			if list, err := entitlementService.GetEntitlements(ctx, teamID); err == nil {
				for _, item := range list {
					entMap[string(item.Product)] = auth.ProductEntitlementClaim{
						Enabled: item.Enabled,
						Tier:    string(entities.NormalizeTier(string(item.Tier))),
					}
				}
			}
		}
		tok, _, err := authenticationService.GenerateProductSessionToken(ctx, auth.ProductSessionClaims{
			UserID:       0,
			TeamID:       teamID,
			TenantID:     fmt.Sprintf("team_%d", teamID),
			Role:         string(entities.TeamRoleAdmin),
			Plan:         plan,
			Entitlements: entMap,
		})
		return tok, err
	}

	mcpGateway := mcp.NewGateway(
		mcpGatewayCfg,
		db,
		monitorService,
		checkService,
		incidentService,
		logger,
	)
	dataPlaneService := dataplane.NewService(db, logger)
	mcpGateway.SetDataPlaneRouter(dataPlaneService)
	mcpGateway.SetTokenMinter(mintBYOCTeamToken)
	if agentLLMClient == nil {
		agentLLMClient = llm.NewClient("", "", "")
	}
	investigationService := investigation.NewService(
		db,
		mcpGateway,
		incidentService,
		monitorService,
		agentLLMClient,
		mcpGatewayCfg.LogSearchPublicURL,
		logger,
	)
	investigationService.SetEventService(eventService)
	usageService := usage.NewService(
		db,
		ch,
		investigationService,
		mcpGatewayCfg.LogSearchURL,
		mcpGatewayCfg.LogSearchAgentKey,
		mcpGatewayCfg.PantomathURL,
		logger.WithField("module", "usage"),
	)
	monitoringInternalKey := mcpGatewayCfg.MonitoringAPIKey
	if monitoringInternalKey == "" {
		monitoringInternalKey = mcpGatewayCfg.LogSearchAgentKey
	}
	if mcpGatewayCfg.MonitoringURL != "" {
		usageService.SetMonitoringConfig(mcpGatewayCfg.MonitoringURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.AgentsURL != "" {
		usageService.SetAgentsConfig(mcpGatewayCfg.AgentsURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.TracesURL != "" {
		usageService.SetTracesConfig(mcpGatewayCfg.TracesURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.IncidentsURL != "" {
		usageService.SetIncidentsConfig(mcpGatewayCfg.IncidentsURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.RunbooksURL != "" {
		usageService.SetRunbooksConfig(mcpGatewayCfg.RunbooksURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.ChangesURL != "" {
		usageService.SetChangesConfig(mcpGatewayCfg.ChangesURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.ClustersURL != "" {
		usageService.SetClustersConfig(mcpGatewayCfg.ClustersURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.LLMURL != "" {
		usageService.SetLLMConfig(mcpGatewayCfg.LLMURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.FinOpsURL != "" {
		usageService.SetFinOpsConfig(mcpGatewayCfg.FinOpsURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.SecurityURL != "" {
		usageService.SetSecurityConfig(mcpGatewayCfg.SecurityURL, monitoringInternalKey)
	}
	lifecyclePublisher := hubcontrol.NewLifecyclePublisher(redisClient, logger.WithField("module", "hub_lifecycle"))
	usageGuard := usage.NewGuard(
		db,
		usageService,
		billingService,
		emailSender,
		"https://my.opsway.eu",
		logger.WithField("module", "usage-guard"),
	)
	usageGuard.SetInvestigationService(investigationService)
	usageGuard.SetRedis(redisClient)
	usageGuard.SetLifecyclePublisher(lifecyclePublisher)
	usageGuard.Start(context.Background())
	investigationService.StartScheduler(context.Background())

	// Webhooks

	webhookHandlers := webhooks.Register(
		root,
		logger.WithField("module", "webhooks"),
		billingService,
		teamService,
		incidentService,
		emailSender,
		usageGuard,
	)
	webhookHandlers.InvestigationService = investigationService

	// Public Billing Catalog (shared by Dashboard & Marketing Website)
	root.GET("/billing/catalog", func(c echo.Context) error {
		return c.JSON(200, billingService.GetCatalog())
	})

	// Healthz

	healthz.Register(root, logger, db, redisClient)

	// Hub Control Plane services (decoupled from Monitoring & Autonomous Agents)
	catalogService := catalog.NewService(db)
	if mcpGatewayCfg.MonitoringURL != "" {
		catalogService.SetMonitoringConfig(mcpGatewayCfg.MonitoringURL, monitoringInternalKey)
	}
	if mcpGatewayCfg.LogSearchURL != "" {
		catalogService.SetProductConfig(entities.ProductLogSearch, mcpGatewayCfg.LogSearchURL, mcpGatewayCfg.LogSearchAgentKey)
	}
	if mcpGatewayCfg.PantomathURL != "" {
		catalogService.SetProductConfig(entities.ProductPantomath, mcpGatewayCfg.PantomathURL, mcpGatewayCfg.LogSearchAgentKey)
	}
	if mcpGatewayCfg.AgentsURL != "" {
		catalogService.SetProductConfig(entities.ProductManagedAgent, mcpGatewayCfg.AgentsURL, monitoringInternalKey)
	}
	if redisClient != nil {
		dataPlaneService.Broker().SetRedis(context.Background(), redisClient)
	}
	webhookHandlers.LifecyclePublisher = lifecyclePublisher
	platformService := platform.NewService(db, logger.WithField("module", "platform"))
	ProductGuard := middleware.ProductGuardFactory(logger, platformService)

	// Authentication

	var mfaService mfa.Service
	if authConfig != nil {
		if svc, err := mfa.NewService(db, redisClient, authConfig.Secret); err == nil {
			mfaService = svc
		} else {
			logger.WithError(err).Warn("two-factor authentication disabled")
		}
	}
	authOpts := []authentication.Option{authentication.WithMFA(mfaService)}
	var ssoService *sso.Service
	if authConfig != nil {
		if svc, err := sso.NewService(db, redisClient, userService, teamService, sso.Config{CallbackURL: authConfig.SSO.CallbackURL}, authConfig.Secret); err == nil {
			ssoService = svc
			authOpts = append(authOpts, authentication.WithLoginPolicy(svc))
		} else {
			logger.WithError(err).Warn("single sign-on disabled")
		}
	}
	authentication.Register(root, authRoot, logger, cookieService, oAuthConfig, authConfig, authenticationService, teamService, userService, entitlementService, platformService, authOpts...)
	if authConfig != nil {
		if svc, err := passkey.NewService(db, redisClient, passkey.Config(authConfig.Passkeys), authConfig.Secret); err == nil {
			authentication.RegisterPasskeys(root, authRoot, logger, cookieService, authenticationService, teamService, userService, svc, authOpts...)
		} else {
			logger.WithError(err).Info("passkeys disabled")
		}
	}
	if ssoService != nil {
		ssoController.Register(root, authRoot, logger.WithField("module", "sso"), teamService, authenticationService, cookieService, authConfig.SSO, ssoService)
	}

	// Users

	users.Register(authRoot, logger, teamService, userService, lifecyclePublisher)

	// Teams

	AllowedRoles := middleware.RoleGuardFactory(logger, teamService)
	teamsGroup := teams.RegisterWithOptions(authRoot, logger, teamService, userService, billingService, escalationService, dataPlaneService, lifecyclePublisher)
	teamsGroup.GET("/audit-logs", func(c echo.Context) error {
		teamID, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
		if err != nil || teamID == 0 {
			return echo.ErrBadRequest
		}
		offset, _ := strconv.Atoi(c.QueryParam("offset"))
		limit, _ := strconv.Atoi(c.QueryParam("limit"))
		logs, total, err := auditLogService.ListByTeam(c.Request().Context(), uint(teamID), offset, limit)
		if err != nil {
			return echo.ErrInternalServerError
		}
		return c.JSON(200, map[string]interface{}{
			"logs":  logs,
			"total": total,
		})
	}, AllowedRoles(middleware.UserRoleOwner, middleware.UserRoleAdmin))

	// BYOC Data Planes & Outbound Reverse-Tunnel Relay Broker
	dataplanes.Register(root, teamsGroup, logger.WithField("module", "dataplanes"), dataPlaneService, teamService, billingService, platformService, authenticationService, entitlementService)

	// API Keys

	apikeys.Register(authRoot, logger, teamService, apiKeyService, lifecyclePublisher)

	// Platform Feature Flags & Owners
	platformController.Register(authRoot, logger.WithField("module", "platform"), platformService)

	// Monitoring-gated routes
	monitoringAuthRoot := authRoot.Group("", ProductGuard(entities.ProductMonitoring))

	// Monitors

	monitors.Register(monitoringAuthRoot, logger, teamService, monitorService, checkService, maintenanceService)

	// Changelogs

	changelogs.Register(monitoringAuthRoot, logger, teamService, changelogService, investigationService)

	// Alerting
	alertingController.Register(monitoringAuthRoot, logger, teamService, alertingService, eventService)

	// Incidents
	incidents.Register(monitoringAuthRoot, logger, teamService, incidentService, eventService, alertingService, userService)

	// Heartbeats
	heartbeatsController.Register(monitoringAuthRoot, logger, teamService, heartbeatService)

	// Maintenance
	maintenanceController.Register(monitoringAuthRoot, logger, teamService, maintenanceService, monitorService)

	// Reports
	reports.Register(monitoringAuthRoot, logger, teamService, reportsService, checkService, eventService)

	statuspages.Register(monitoringAuthRoot, logger, teamService, statusPageService)
	statuspages.RegisterPublic(root, logger, statusPageBaseURL, statusPageService, incidentService, maintenanceService, checkService, emailSender)

	// Prober
	prober.Register(root, logger, proberService)

	// Prometheus Metrics
	prometheus.Register(e, logger, db, ch)

	// API Key Metrics
	metrics.Register(root, logger, checkService, apiKeyService, db)

	TeamGuard := middleware.TeamGuardFactory(logger, teamService)
	suiteHandlers := suite.Register(
		root,
		teamsGroup,
		logger.WithField("module", "suite"),
		investigationService,
		entitlementService,
		catalogService,
		teamService,
		userService,
		emailSender,
		lifecyclePublisher,
		mcpGateway,
		apiKeyService,
		usageService,
		usageGuard,
		mcpGatewayCfg.LogSearchAgentKey,
		mcpGatewayCfg.PantomathURL,
		ProductGuard,
		AuthGuard(),
		TeamGuard(),
	)
	suiteHandlers.DataPlaneRouter = dataPlaneService
	suiteHandlers.BYOCTokenMinter = mintBYOCTeamToken
	suiteHandlers.AgentsURL = mcpGatewayCfg.AgentsURL
}
