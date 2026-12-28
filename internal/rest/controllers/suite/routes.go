package suite

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/catalog"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/entitlement"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/notification/pager"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest/handlers"
	mw "github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/usage"
	"github.com/opsway-io/backend/internal/user"
	"github.com/sirupsen/logrus"
)

type Handlers struct {
	EntitlementService entitlement.Service
	CatalogService     catalog.Service
	TeamService        team.Service
	UserService        user.Service
	EmailSender        email.Sender
	LifecyclePublisher hubcontrol.LifecyclePublisher
	MCPGateway         mcp.Gateway
	DataPlaneRouter    mcp.DataPlaneRouter
	BYOCTokenMinter    mcp.TokenMinter
	ApiKeyService      apikey.Service
	UsageService       usage.Service
	UsageGuard         *usage.Guard
	// InternalAgentKey is the legacy shared internal key, accepted inbound
	// until every product has its own key.
	InternalAgentKey string
	// Products locates product services and their internal keys.
	Products *products.Registry
	// TelegramBotToken and Pager deliver the Telegram and SMS/voice channels.
	TelegramBotToken string
	Pager            pager.Pager
	Logger           *logrus.Entry
	httpClient       *http.Client
}

func Register(
	root *echo.Group,
	teamGroup *echo.Group,
	logger *logrus.Entry,
	entitlementService entitlement.Service,
	catalogService catalog.Service,
	teamService team.Service,
	userService user.Service,
	emailSender email.Sender,
	lifecyclePublisher hubcontrol.LifecyclePublisher,
	mcpGateway mcp.Gateway,
	apiKeyService apikey.Service,
	usageService usage.Service,
	usageGuard *usage.Guard,
	internalAgentKey string,
	productRegistry *products.Registry,
	productGuard func(entities.ProductSlug) func(echo.HandlerFunc) echo.HandlerFunc,
	sessionMiddlewares ...echo.MiddlewareFunc,
) *Handlers {
	h := &Handlers{
		EntitlementService: entitlementService,
		CatalogService:     catalogService,
		TeamService:        teamService,
		UserService:        userService,
		EmailSender:        emailSender,
		LifecyclePublisher: lifecyclePublisher,
		MCPGateway:         mcpGateway,
		ApiKeyService:      apiKeyService,
		UsageService:       usageService,
		UsageGuard:         usageGuard,
		InternalAgentKey:   internalAgentKey,
		Products:           productRegistry,
		Logger:             logger,
	}

	AuthHandler := handlers.AuthenticatedHandlerFactory(logger)
	AllowedRoles := mw.RoleGuardFactory(logger, teamService)
	adminOnly := AllowedRoles(mw.UserRoleOwner, mw.UserRoleAdmin)
	withAdmin := func(extra ...echo.MiddlewareFunc) []echo.MiddlewareFunc {
		out := make([]echo.MiddlewareFunc, 0, 1+len(extra))
		out = append(out, adminOnly)
		out = append(out, extra...)
		return out
	}

	// Unified MCP Gateway endpoint (supports API Key or Internal Agent Key)
	root.POST("/mcp", h.PostMCPGateway)
	mcpToolsSession := AuthHandler(h.GetMCPToolsAuthenticated)
	if len(sessionMiddlewares) > 0 {
		mcpToolsSession = sessionMiddlewares[0](mcpToolsSession)
	}
	root.GET("/mcp/tools", h.GetMCPToolsWithApiKeyOrSession(mcpToolsSession))

	// Attach productGuard as route-level middleware instead of teamGroup.Group("", ...)
	// because Echo's empty-prefix Group registers NotFoundHandler on /v1/teams/:teamId,
	// overwriting GET/PUT/DELETE /v1/teams/:teamId.
	withProduct := func(p entities.ProductSlug) []echo.MiddlewareFunc {
		if productGuard == nil {
			return nil
		}
		return []echo.MiddlewareFunc{productGuard(p)}
	}
	pantomathMW := withProduct(entities.ProductPantomath)
	agentMW := withProduct(entities.ProductManagedAgent)
	logSearchMW := withProduct(entities.ProductLogSearch)

	// Modular Product Entitlements & Usage Monitoring
	teamGroup.GET("/entitlements", AuthHandler(h.GetEntitlements))
	teamGroup.PUT("/entitlements", AuthHandler(h.PutEntitlement), adminOnly)
	teamGroup.GET("/usage", AuthHandler(h.GetTeamUsage))
	teamGroup.PUT("/overage-settings", AuthHandler(h.PutOverageSettings), adminOnly)
	teamGroup.GET("/retention-settings", AuthHandler(h.GetRetentionSettings))
	teamGroup.PUT("/retention-settings", AuthHandler(h.PutRetentionSettings), adminOnly)
	teamGroup.GET("/log-settings", AuthHandler(h.GetLogSettings), logSearchMW...)
	teamGroup.PUT("/log-settings", AuthHandler(h.PutLogSettings), withAdmin(logSearchMW...)...)
	teamGroup.PUT("/pantomath/active-product", AuthHandler(h.PutActivePantomathProduct), withAdmin(pantomathMW...)...)
	teamGroup.POST("/pantomath/query", AuthHandler(h.PostPantomathQuery), pantomathMW...)
	teamGroup.POST("/pantomath/products", AuthHandler(h.PostCreatePantomathProduct), withAdmin(pantomathMW...)...)
	teamGroup.DELETE("/pantomath/products/:product", AuthHandler(h.DeletePantomathProduct), withAdmin(pantomathMW...)...)
	teamGroup.POST("/pantomath/products/:product/sync", AuthHandler(h.PostSyncPantomathProduct), withAdmin(pantomathMW...)...)
	teamGroup.POST("/pantomath/products/:product/repos", AuthHandler(h.PostAddPantomathProductRepos), withAdmin(pantomathMW...)...)
	teamGroup.GET("/pantomath/products/:product/repos", AuthHandler(h.GetPantomathProductRepos), pantomathMW...)
	teamGroup.DELETE("/pantomath/products/:product/repos", AuthHandler(h.DeletePantomathProductRepo), withAdmin(pantomathMW...)...)

	// Cross-Product Service Catalog
	teamGroup.GET("/service-catalog", AuthHandler(h.GetServiceCatalog))
	teamGroup.GET("/service-catalog/resources", AuthHandler(h.GetServiceCatalogResources))
	teamGroup.POST("/service-catalog", AuthHandler(h.PostServiceCatalogItem), adminOnly)
	teamGroup.PUT("/service-catalog/:serviceId", AuthHandler(h.PutServiceCatalogItem), adminOnly)
	teamGroup.DELETE("/service-catalog/:serviceId", AuthHandler(h.DeleteServiceCatalogItem), adminOnly)

	// Autonomous Agents (owned by the agents product; forwarded with Hub guards applied)
	teamGroup.GET("/agent-config", AuthHandler(h.ForwardTeamToAgents), agentMW...)
	teamGroup.PUT("/agent-config", AuthHandler(h.ForwardTeamToAgents), withAdmin(agentMW...)...)
	teamGroup.POST("/agent-config/test-notification", AuthHandler(h.ForwardTeamToAgents), withAdmin(agentMW...)...)
	teamGroup.GET("/agent-triggers", AuthHandler(h.ForwardTeamToAgents), agentMW...)
	teamGroup.POST("/agent-triggers", AuthHandler(h.ForwardTeamToAgents), withAdmin(agentMW...)...)
	teamGroup.PUT("/agent-triggers/:ruleId", AuthHandler(h.ForwardTeamToAgents), withAdmin(agentMW...)...)
	teamGroup.DELETE("/agent-triggers/:ruleId", AuthHandler(h.ForwardTeamToAgents), withAdmin(agentMW...)...)

	// Allow both scoped Team API Keys ("Bearer opsway_...") and authenticated user sessions on /agent-events
	if len(sessionMiddlewares) > 0 {
		wrappedSession := AuthHandler(h.ForwardTeamToAgents)
		for i := len(agentMW) - 1; i >= 0; i-- {
			wrappedSession = agentMW[i](wrappedSession)
		}
		for i := len(sessionMiddlewares) - 1; i >= 0; i-- {
			wrappedSession = sessionMiddlewares[i](wrappedSession)
		}
		root.POST("/teams/:teamId/agent-events", h.PostTeamAgentEventWithApiKeyOrSession(wrappedSession))
	} else {
		teamGroup.POST("/agent-events", AuthHandler(h.ForwardTeamToAgents), agentMW...)
	}

	// Hub Suite Overview (aggregates Hub-owned metadata & usage without coupling UI to Monitoring endpoints)
	teamGroup.GET("/hub/overview", AuthHandler(h.GetHubOverview))

	// Internal Product Hooks (Log-Search Evaluator, Pantomath Deploy Webhooks, Quota & Hub Control Plane)
	root.GET("/internal/agent-triggers", h.GetInternalAgentTriggers)
	root.POST("/internal/agent-events", h.PostInternalAgentEvent)
	root.GET("/internal/quota-state", h.GetInternalQuotaState)
	root.POST("/internal/validate-api-key", h.PostInternalValidateAPIKey)
	root.POST("/internal/usage/ingest", h.PostInternalUsageIngest)
	root.POST("/internal/notifications/dispatch", h.PostInternalNotificationsDispatch)
	root.GET("/internal/teams/:teamId/members", h.GetInternalTeamMembers)
	root.GET("/internal/teams/:teamId/integrations", h.GetInternalTeamIntegrations)

	// Incident Investigations & Remediation Actions
	teamGroup.GET("/investigations", AuthHandler(h.ForwardTeamToAgents), agentMW...)
	teamGroup.GET("/incidents/:incidentId/investigations", AuthHandler(h.ForwardTeamToAgents), agentMW...)
	teamGroup.POST("/incidents/:incidentId/investigations", AuthHandler(h.ForwardTeamToAgents), agentMW...)
	teamGroup.POST("/investigations/:investigationId/remediations/:actionId/approve", AuthHandler(h.ForwardTeamToAgents), withAdmin(agentMW...)...)
	teamGroup.POST("/investigations/:investigationId/remediations/:actionId/reject", AuthHandler(h.ForwardTeamToAgents), withAdmin(agentMW...)...)

	// Log-Search Federation Proxy for Dashboard / Service Auto-Discovery
	teamGroup.GET("/logs/services", AuthHandler(h.GetLogSearchServices), logSearchMW...)

	return h
}
