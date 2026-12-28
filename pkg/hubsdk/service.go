package hubsdk

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/sirupsen/logrus"
)

// DefaultAllowOrigins are the browser origins every product API accepts:
// local Vite dev servers plus the Hub UI. ServiceConfig.Origins adds the
// product's own sub-site(s).
var DefaultAllowOrigins = []string{
	"http://localhost:3000",
	"http://localhost:5173",
	"http://localhost:5174",
	"http://localhost:5175",
	"http://localhost:5176",
	"https://my.opsway.eu",
}

// ServiceConfig describes a standalone product API for NewEcho.
type ServiceConfig struct {
	// Name is the service name used for tracing and logs, e.g. "opsway-incidents".
	Name string
	// Origins are extra CORS origins, usually "https://<product>.opsway.eu".
	Origins []string
	// BodyLimit defaults to "4M".
	BodyLimit string
	// DisableTracing skips TracingMiddleware. The traces product sets it so
	// it does not export spans about its own ingestion back to itself.
	DisableTracing bool
}

// NewEcho returns an Echo instance with the middleware stack shared by every
// product API: recover, tracing (unless disabled), request logging, gzip request bodies, CORS,
// security headers and a body limit.
func NewEcho(cfg ServiceConfig) *echo.Echo {
	bodyLimit := cfg.BodyLimit
	if bodyLimit == "" {
		bodyLimit = "4M"
	}
	origins := append(append([]string{}, DefaultAllowOrigins...), cfg.Origins...)

	e := echo.New()
	e.HideBanner = true
	e.HidePort = true
	e.Use(middleware.Recover())
	if !cfg.DisableTracing {
		e.Use(TracingMiddleware(cfg.Name))
	}
	e.Use(
		middleware.Logger(),
		middleware.Decompress(),
		middleware.CORSWithConfig(middleware.CORSConfig{
			AllowOrigins:     origins,
			AllowCredentials: true,
		}),
		middleware.SecureWithConfig(middleware.SecureConfig{
			XSSProtection:         "1; mode=block",
			ContentTypeNosniff:    "nosniff",
			XFrameOptions:         "DENY",
			HSTSMaxAge:            31536000,
			ContentSecurityPolicy: "default-src 'self'",
		}),
		middleware.BodyLimit(bodyLimit),
	)
	return e
}

// RegisterHealth adds GET /health (liveness) and GET /readyz (readiness).
// Each ready check must return nil for the service to report ready.
func RegisterHealth(e *echo.Echo, service string, ready ...func(ctx context.Context) error) {
	e.GET("/health", func(c echo.Context) error {
		return c.JSON(http.StatusOK, map[string]string{"status": "ok", "service": service})
	})
	e.GET("/readyz", func(c echo.Context) error {
		for _, check := range ready {
			if check == nil {
				continue
			}
			if err := check(c.Request().Context()); err != nil {
				return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			}
		}
		return c.JSON(http.StatusOK, map[string]string{"status": "ready"})
	})
}

func bearerToken(r *http.Request) string {
	return strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
}

// IsInternalRequest reports whether the request carries this service's Hub
// internal key. It fails closed when the key is unset.
func (c *Client) IsInternalRequest(r *http.Request) bool {
	if c == nil {
		return false
	}
	expected := strings.TrimSpace(c.InternalKey())
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(bearerToken(r))) == 1
}

// RequireInternal guards Hub-only endpoints (/v1/internal/*).
func (c *Client) RequireInternal() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx echo.Context) error {
			if !c.IsInternalRequest(ctx.Request()) {
				return echo.ErrUnauthorized
			}
			return next(ctx)
		}
	}
}

// ProductAuth is AuthMiddleware that also works on a nil client, where it
// rejects every request.
func (c *Client) ProductAuth() echo.MiddlewareFunc {
	if c == nil {
		return func(echo.HandlerFunc) echo.HandlerFunc {
			return func(echo.Context) error { return echo.ErrUnauthorized }
		}
	}
	return c.AuthMiddleware()
}

// RequireTeamMatch checks that the authenticated identity belongs to the
// team named by the :teamId path parameter.
func RequireTeamMatch(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		id, ok := GetIdentity(c)
		if !ok || id == nil {
			return echo.ErrUnauthorized
		}
		teamID, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
		if err != nil || teamID == 0 {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid teamId")
		}
		if uint64(id.TeamID) != teamID {
			return echo.NewHTTPError(http.StatusForbidden, "token team mismatch")
		}
		return next(c)
	}
}

// TeamIDParam returns the :teamId path parameter (0 when invalid).
func TeamIDParam(c echo.Context) uint {
	n, _ := strconv.ParseUint(c.Param("teamId"), 10, 64)
	return uint(n)
}

// ParseTenantID parses "team_<id>" or "<id>".
func ParseTenantID(raw string) (uint, error) {
	trimmed := strings.TrimPrefix(strings.TrimSpace(raw), "team_")
	n, err := strconv.ParseUint(trimmed, 10, 64)
	return uint(n), err
}

// TenantQueryParam reads and validates the ?tenant= query parameter used by
// /v1/internal/* endpoints.
func TenantQueryParam(c echo.Context) (uint, error) {
	teamID, err := ParseTenantID(c.QueryParam("tenant"))
	if err != nil || teamID == 0 {
		return 0, echo.NewHTTPError(http.StatusBadRequest, "invalid tenant")
	}
	return teamID, nil
}

// ResolveTeamID finds the calling team for endpoints that accept every
// credential type (such as /mcp): a Hub-federated call with the internal key
// plus a team header, a scoped opsway_... API key, or a Hub product JWT.
func (c *Client) ResolveTeamID(r *http.Request) (uint, error) {
	if c == nil {
		return 0, echo.ErrUnauthorized
	}
	if c.IsInternalRequest(r) {
		if raw := strings.TrimSpace(r.Header.Get("X-Opsway-Team-Id")); raw != "" {
			n, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || n == 0 {
				return 0, echo.ErrUnauthorized
			}
			return uint(n), nil
		}
		for _, h := range []string{"X-Opsway-Tenant-ID", "X-Opsway-Tenant"} {
			if raw := strings.TrimSpace(r.Header.Get(h)); raw != "" {
				id, err := ParseTenantID(raw)
				if err != nil || id == 0 {
					return 0, echo.ErrUnauthorized
				}
				return id, nil
			}
		}
	}
	token := bearerToken(r)
	switch {
	case token == "":
	case strings.HasPrefix(token, "opsway_"):
		if res, err := c.ValidateAPIKey(r.Context(), token); err == nil && res != nil && res.Valid && res.TeamID > 0 && !res.IsClientIngestOnly() {
			return res.TeamID, nil
		}
	default:
		if claims, err := c.JWKS.Verify(r.Context(), token); err == nil && claims != nil && claims.TeamID > 0 {
			return claims.TeamID, nil
		}
	}
	return 0, echo.ErrUnauthorized
}

// RateLimiter is a per-tenant fixed one-minute window limiter for ingestion
// endpoints.
type RateLimiter struct {
	mu      sync.Mutex
	windows map[uint]*rateWindow
}

type rateWindow struct {
	start time.Time
	count int
}

func NewRateLimiter() *RateLimiter {
	return &RateLimiter{windows: make(map[uint]*rateWindow)}
}

// Allow records one request for teamID. When the limit is exceeded it
// returns false and the seconds until the window resets.
func (l *RateLimiter) Allow(teamID uint, limitPerMin int) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now().UTC()
	w, ok := l.windows[teamID]
	if !ok || now.Sub(w.start) >= time.Minute {
		l.windows[teamID] = &rateWindow{start: now, count: 1}
		return true, 0
	}
	if w.count >= limitPerMin {
		retry := int(time.Until(w.start.Add(time.Minute)).Seconds())
		if retry < 1 {
			retry = 1
		}
		return false, retry
	}
	w.count++
	return true, 0
}

// TooManyRequests writes a 429 with Retry-After.
func TooManyRequests(c echo.Context, retryAfter int) error {
	c.Response().Header().Set("Retry-After", strconv.Itoa(retryAfter))
	return echo.NewHTTPError(http.StatusTooManyRequests, "ingestion rate limit exceeded")
}

// EnvOr returns the trimmed environment variable or fallback.
func EnvOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// NewClientFromEnv builds a Client from OPSWAY_HUB_URL and
// OPSWAY_HUB_INTERNAL_KEY (falling back to the legacy AGENT_API_KEY).
func NewClientFromEnv(logger logrus.FieldLogger) *Client {
	hubURL := EnvOr("OPSWAY_HUB_URL", "http://api.backend.svc.cluster.local:80")
	key := EnvOr("OPSWAY_HUB_INTERNAL_KEY", strings.TrimSpace(os.Getenv("AGENT_API_KEY")))
	if key == "" && logger != nil {
		logger.Warn("OPSWAY_HUB_INTERNAL_KEY is unset; internal control-plane endpoints will fail closed")
	}
	return NewClient(hubURL, key)
}

// Serve runs e on port until ctx is cancelled, then drains for up to 10s.
func Serve(ctx context.Context, e *echo.Echo, port int, logger logrus.FieldLogger) error {
	errCh := make(chan error, 1)
	go func() { errCh <- e.Start(fmt.Sprintf(":%d", port)) }()
	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		if logger != nil {
			logger.Info("received shutdown signal; draining HTTP server")
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return e.Shutdown(shutdownCtx)
	}
}
