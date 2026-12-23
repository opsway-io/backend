package rest

import (
	"context"
	"fmt"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/opsway-io/backend/internal/apikey"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/check"
	"github.com/opsway-io/backend/internal/escalation"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/llm"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/opsway-io/backend/internal/monitor"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/rest/controllers"
	"github.com/opsway-io/backend/internal/rest/controllers/authentication"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/pkg/errors"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

type Config struct {
	Port                 uint32 `default:"8001"`
	GZIPCompressionLevel int    `default:"5"`
}

type Server struct {
	echo   *echo.Echo
	config Config
}

func NewServer(
	conf Config,
	oauthConfig *authentication.OAuthConfig,
	authConfig *auth.Config,
	logger *logrus.Logger,
	authenticationService auth.Service,
	userService user.Service,
	teamService team.Service,
	monitorService monitor.Service,
	checkService check.Service,
	billingService billing.Service,
	incidentService incident.Service,
	escalationService escalation.Service,
	eventService event.Service,
	apiKeyService apikey.Service,
	emailSender email.Sender,
	db *gorm.DB,
	ch *gorm.DB,
	redisClient *redis.Client,
	agentLLMClient llm.Client,
	mcpGatewayCfg mcp.GatewayConfig,
) (*Server, error) {
	cookieService := helpers.NewCookieService(authConfig)

	e := echo.New()

	e.HideBanner = true
	e.HidePort = true
	e.Validator = helpers.NewValidator()

	e.Use(
		middleware.Recover(),
		TracingMiddleware("opsway-hub-api", mcpGatewayCfg.TracesURL, mcpGatewayCfg.MonitoringAPIKey),
		middleware.Logger(),
		middleware.CORSWithConfig(middleware.CORSConfig{
			AllowOrigins: []string{
				"http://localhost:3000",
				"http://localhost:5173",
				"http://localhost:5174",
				"https://app.opsway.eu",
				"https://opsway.eu",
				"https://my.opsway.eu",
				"https://monitoring.opsway.eu",
				"https://logs.opsway.eu",
				"https://agent-context.opsway.eu",
				"https://pantomath.opsway.eu",
				"https://agents.opsway.eu",
				"https://traces.opsway.eu",
				"https://incidents.opsway.eu",
				"https://runbooks.opsway.eu",
				"https://changes.opsway.eu",
				"https://clusters.opsway.eu",
				"https://llm.opsway.eu",
				"https://finops.opsway.eu",
				"https://security.opsway.eu",
			},
			AllowCredentials: true,
		}),
		middleware.SecureWithConfig(middleware.SecureConfig{
			XSSProtection:         "1; mode=block",
			ContentTypeNosniff:    "nosniff",
			XFrameOptions:         "DENY",
			HSTSMaxAge:            31536000,
			ContentSecurityPolicy: "default-src 'self'",
		}),
		middleware.BodyLimit("2M"),
		middleware.GzipWithConfig(middleware.GzipConfig{
			Level: conf.GZIPCompressionLevel,
			Skipper: func(c echo.Context) bool {
				if strings.EqualFold(c.Request().Header.Get("Upgrade"), "websocket") {
					return true
				}
				if strings.Contains(strings.ToLower(c.Request().Header.Get("Accept")), "text/event-stream") {
					return true
				}
				path := c.Request().URL.Path
				if strings.Contains(path, "/data-planes/") || strings.HasSuffix(path, "/mcp") {
					return true
				}
				return middleware.DefaultGzipConfig.Skipper(c)
			},
		}),
	)

	controllers.Register(
		e,
		logger.WithField("module", "rest_controllers"),
		oauthConfig,
		authConfig,
		cookieService,
		authenticationService,
		userService,
		teamService,
		monitorService,
		checkService,
		billingService,
		incidentService,
		escalationService,
		eventService,
		apiKeyService,
		emailSender,
		db,
		ch,
		redisClient,
		agentLLMClient,
		mcpGatewayCfg,
	)

	return &Server{
		echo:   e,
		config: conf,
	}, nil
}

func (s *Server) Start() error {
	return errors.Wrap(s.echo.Start(fmt.Sprintf(":%d", s.config.Port)), "Failed to start server")
}

func (s *Server) Shutdown(ctx context.Context) error {
	return errors.Wrap(s.echo.Shutdown(ctx), "Failed to shutdown server")
}
