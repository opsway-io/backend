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
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest/controllers"
	"github.com/opsway-io/backend/internal/rest/controllers/authentication"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/opsway-io/backend/pkg/hubsdk"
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
	billingService billing.Service,
	apiKeyService apikey.Service,
	emailSender email.Sender,
	db *gorm.DB,
	redisClient *redis.Client,
	productRegistry *products.Registry,
	pantomathEnabled bool,
	legacyInternalKey string,
	delivery controllers.Delivery,
) (*Server, error) {
	cookieService := helpers.NewCookieService(authConfig)

	e := echo.New()

	e.HideBanner = true
	e.HidePort = true
	e.Validator = helpers.NewValidator()

	e.Use(
		middleware.Recover(),
		TracingMiddleware("opsway-hub-api", productRegistry.URL("traces"), tracesKey(productRegistry)),
		middleware.Logger(),
		middleware.CORSWithConfig(middleware.CORSConfig{
			AllowOrigins: allowedOrigins(),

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
		billingService,
		apiKeyService,
		emailSender,
		db,
		redisClient,
		productRegistry,
		pantomathEnabled,
		legacyInternalKey,
		delivery,
	)
	hubsdk.RegisterOpenAPI(e, "Opsway Hub API", "1.0.0")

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

// allowedOrigins lists local dev servers, the marketing site and every suite
// and product host in the catalog, so a new product needs no CORS edit.
func allowedOrigins() []string {
	origins := []string{
		"http://localhost:3000",
		"http://localhost:5173",
		"http://localhost:5174",
		"https://app.opsway.eu",
		"https://opsway.eu",
		"https://pantomath.opsway.eu",
	}
	seen := map[string]bool{}
	add := func(host string) {
		if o := "https://" + host; !seen[o] {
			seen[o] = true
			origins = append(origins, o)
		}
	}
	for _, s := range hubsdk.Suites {
		add(s.Host)
	}
	for _, p := range hubsdk.Products {
		add(p.Host)
	}
	return origins
}

func tracesKey(r *products.Registry) string {
	ep, _ := r.Endpoint("traces")
	return ep.InternalKey
}
