package controllers

import (
	"context"
	"fmt"
	"strconv"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/auditlog"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/catalog"
	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/entitlement"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/notification/pager"
	"github.com/opsway-io/backend/internal/platform"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest/controllers/apikeys"
	"github.com/opsway-io/backend/internal/rest/controllers/authentication"
	"github.com/opsway-io/backend/internal/rest/controllers/dataplanes"
	"github.com/opsway-io/backend/internal/rest/controllers/healthz"
	platformController "github.com/opsway-io/backend/internal/rest/controllers/platform"
	"github.com/opsway-io/backend/internal/rest/controllers/prometheus"
	"github.com/opsway-io/backend/internal/rest/controllers/suite"
	"github.com/opsway-io/backend/internal/rest/controllers/teams"
	"github.com/opsway-io/backend/internal/rest/controllers/users"
	"github.com/opsway-io/backend/internal/rest/controllers/webhooks"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/usage"
	"github.com/opsway-io/backend/internal/user"
	"github.com/opsway-io/backend/pkg/hubsdk"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// Delivery holds credentials for notification channels Hub delivers itself.
type Delivery struct {
	TelegramBotToken string
	Pager            pager.Pager
}

func Register(
	e *echo.Echo,
	logger *logrus.Entry,
	oAuthConfig *authentication.OAuthConfig,
	authConfig *auth.Config,
	cookieService helpers.CookieService,
	authenticationService auth.Service,
	userService user.Service,
	teamService team.Service,
	billingService billing.Service,
	apiKeyService apikey.Service,
	emailSender email.Sender,
	db *gorm.DB,
	redisClient *redis.Client,
	productRegistry *products.Registry,
	pantomathEnabled bool,
	legacyInternalKey string,
	delivery Delivery,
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

	mcpGateway := mcp.NewGateway(mcp.GatewayConfig{
		Products:         productRegistry,
		PantomathEnabled: pantomathEnabled,
	}, db, logger)
	dataPlaneService := dataplane.NewService(db, logger)
	mcpGateway.SetDataPlaneRouter(dataPlaneService)
	mcpGateway.SetTokenMinter(mintBYOCTeamToken)
	usageService := usage.NewService(db, productRegistry, logger.WithField("module", "usage"))
	lifecyclePublisher := hubcontrol.NewLifecyclePublisher(redisClient, logger.WithField("module", "hub_lifecycle"))
	usageGuard := usage.NewGuard(
		db,
		usageService,
		billingService,
		emailSender,
		"https://my.opsway.eu",
		logger.WithField("module", "usage-guard"),
	)
	usageGuard.SetProducts(productRegistry)
	usageGuard.SetRedis(redisClient)
	usageGuard.SetLifecyclePublisher(lifecyclePublisher)
	usageGuard.Start(context.Background())

	// Webhooks

	webhookHandlers := webhooks.Register(
		root,
		logger.WithField("module", "webhooks"),
		billingService,
		teamService,
		apiKeyService,
		productRegistry,
		emailSender,
		usageGuard,
	)

	// Public Billing Catalog (shared by Dashboard & Marketing Website)
	// Public product catalog: suites and products shared by every frontend
	// (app switcher, /info pages, billing). Source: hubsdk.Products.
	root.GET("/platform/catalog", func(c echo.Context) error {
		c.Response().Header().Set("Cache-Control", "public, max-age=300")
		return c.JSON(200, map[string]interface{}{
			"suites":   hubsdk.Suites,
			"products": hubsdk.Products,
		})
	})

	root.GET("/billing/catalog", func(c echo.Context) error {
		return c.JSON(200, billingService.GetCatalog())
	})

	// Healthz

	healthz.Register(root, logger, db, redisClient)

	// Hub Control Plane services (decoupled from Monitoring & Autonomous Agents)
	catalogService := catalog.NewService(db, productRegistry)
	if redisClient != nil {
		dataPlaneService.Broker().SetRedis(context.Background(), redisClient)
	}
	webhookHandlers.LifecyclePublisher = lifecyclePublisher
	platformService := platform.NewService(db, logger.WithField("module", "platform"))
	ProductGuard := middleware.ProductGuardFactory(logger, platformService)

	// Authentication

	authentication.Register(root, authRoot, logger, cookieService, oAuthConfig, authConfig, authenticationService, teamService, userService, entitlementService, platformService)

	// Users

	users.Register(authRoot, logger, teamService, userService, lifecyclePublisher)

	// Teams

	AllowedRoles := middleware.RoleGuardFactory(logger, teamService)
	teamsGroup := teams.RegisterWithOptions(authRoot, logger, teamService, userService, billingService, dataPlaneService, lifecyclePublisher)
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

	// Prometheus Metrics
	prometheus.Register(e, logger, db)

	TeamGuard := middleware.TeamGuardFactory(logger, teamService)
	suiteHandlers := suite.Register(
		root,
		teamsGroup,
		logger.WithField("module", "suite"),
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
		legacyInternalKey,
		productRegistry,
		ProductGuard,
		AuthGuard(),
		TeamGuard(),
	)
	suiteHandlers.DataPlaneRouter = dataPlaneService
	suiteHandlers.TelegramBotToken = delivery.TelegramBotToken
	suiteHandlers.Pager = delivery.Pager
	suiteHandlers.BYOCTokenMinter = mintBYOCTeamToken
}
