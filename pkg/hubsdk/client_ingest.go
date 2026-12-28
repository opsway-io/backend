package hubsdk

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
)

const (
	DefaultClientMaxBodyBytes   = 256 * 1024 // 256 KiB per mobile/browser beacon
	DefaultClientMaxPerIPPerMin = 120
	ipRateMapCap                = 10000
)

// ClientIngestConfig tunes untrusted client-side telemetry ingestion.
type ClientIngestConfig struct {
	// Product is the optional canonical product slug checked against team entitlements.
	Product string
	// MaxBodyBytes caps each request payload (defaults to 256 KiB).
	MaxBodyBytes int64
	// MaxPerIPPerMin caps requests per client IP per minute (defaults to 120).
	MaxPerIPPerMin int
}

type ipRateLimiter struct {
	mu      sync.Mutex
	windows map[string]*rateWindow
}

func newIPRateLimiter() *ipRateLimiter {
	return &ipRateLimiter{windows: make(map[string]*rateWindow)}
}

func (l *ipRateLimiter) allow(ip string, limit int) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now().UTC()
	if len(l.windows) >= ipRateMapCap {
		for k, w := range l.windows {
			if now.Sub(w.start) >= time.Minute {
				delete(l.windows, k)
			}
		}
		if len(l.windows) >= ipRateMapCap {
			l.windows = make(map[string]*rateWindow)
		}
	}
	w, ok := l.windows[ip]
	if !ok || now.Sub(w.start) >= time.Minute {
		l.windows[ip] = &rateWindow{start: now, count: 1}
		return true, 0
	}
	if w.count >= limit {
		retry := int(time.Until(w.start.Add(time.Minute)).Seconds())
		if retry < 1 {
			retry = 1
		}
		return false, retry
	}
	w.count++
	return true, 0
}

func extractClientIngestToken(c echo.Context) string {
	if k := strings.TrimSpace(c.Request().Header.Get("X-Opsway-Client-Key")); k != "" {
		return k
	}
	if auth := strings.TrimSpace(c.Request().Header.Get("Authorization")); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	// navigator.sendBeacon cannot attach custom headers; allow ?key= for publishable keys only.
	if q := strings.TrimSpace(c.QueryParam("key")); strings.HasPrefix(q, "opsway_pub_") {
		return q
	}
	return ""
}

func originAllowed(origin string, allowed []string) bool {
	if origin == "" || len(allowed) == 0 {
		return true
	}
	norm := strings.ToLower(strings.TrimRight(strings.TrimSpace(origin), "/"))
	for _, a := range allowed {
		cand := strings.ToLower(strings.TrimRight(strings.TrimSpace(a), "/"))
		if cand == "*" || cand == norm {
			return true
		}
	}
	return false
}

func setClientCORSHeaders(c echo.Context, origin string) {
	if origin == "" {
		return
	}
	h := c.Response().Header()
	h.Set("Access-Control-Allow-Origin", origin)
	h.Set("Vary", "Origin")
	h.Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Opsway-Client-Key, Content-Encoding")
	h.Set("Access-Control-Max-Age", "600")
}

// RegisterClientIngestPreflight adds an unauthenticated OPTIONS handler for
// browser RUM/error SDK CORS preflights on a client-ingest route.
func RegisterClientIngestPreflight(e *echo.Echo, path string) {
	e.OPTIONS(path, func(c echo.Context) error {
		origin := strings.TrimSpace(c.Request().Header.Get("Origin"))
		if origin != "" {
			setClientCORSHeaders(c, origin)
		}
		return c.NoContent(http.StatusNoContent)
	})
}

// ClientIngestMiddleware guards endpoints reachable directly from mobile, Wear OS,
// and browser apps using publishable write-only tokens (opsway_pub_...) or server ingest keys.
// It enforces per-IP rate limiting, strict payload size caps, and optional origin allowlists.
func (c *Client) ClientIngestMiddleware(cfg ClientIngestConfig) echo.MiddlewareFunc {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultClientMaxBodyBytes
	}
	if cfg.MaxPerIPPerMin <= 0 {
		cfg.MaxPerIPPerMin = DefaultClientMaxPerIPPerMin
	}
	ipLimiter := newIPRateLimiter()

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(ctx echo.Context) error {
			if c == nil {
				return echo.ErrUnauthorized
			}

			ip := strings.TrimSpace(ctx.RealIP())
			if ip == "" {
				ip = "unknown"
			}
			if ok, retry := ipLimiter.allow(ip, cfg.MaxPerIPPerMin); !ok {
				ctx.Response().Header().Set("Retry-After", strconv.Itoa(retry))
				return echo.NewHTTPError(http.StatusTooManyRequests, "client ingestion IP rate limit exceeded")
			}

			if ctx.Request().ContentLength > cfg.MaxBodyBytes {
				return echo.NewHTTPError(http.StatusRequestEntityTooLarge, "client telemetry payload exceeds size limit")
			}

			token := extractClientIngestToken(ctx)
			if token == "" || !strings.HasPrefix(token, "opsway_") {
				return echo.ErrUnauthorized
			}

			validated, err := c.ValidateAPIKey(ctx.Request().Context(), token)
			if err != nil || validated == nil || !validated.Valid {
				return echo.ErrUnauthorized
			}

			// Allow publishable client_ingest tokens or server keys with ingest/admin/all scope.
			id := &Identity{
				AuthMethod:     "api_key",
				TeamID:         validated.TeamID,
				TenantID:       validated.Tenant,
				Role:           "MEMBER",
				Scopes:         validated.Scopes,
				AppID:          validated.AppID,
				AllowedOrigins: validated.AllowedOrigins,
				Entitlements:   validated.Entitlements,
			}
			if !id.HasScope("client_ingest") && !id.HasScope("ingest") {
				return echo.NewHTTPError(http.StatusForbidden, "key requires 'client_ingest' or 'ingest' scope")
			}
			if cfg.Product != "" && len(id.Entitlements) > 0 && !id.HasProductAccess(cfg.Product) {
				return echo.NewHTTPError(http.StatusForbidden, "product is not enabled for this team")
			}

			origin := strings.TrimSpace(ctx.Request().Header.Get("Origin"))
			if !originAllowed(origin, validated.AllowedOrigins) {
				return echo.NewHTTPError(http.StatusForbidden, "origin is not allowed for this client key")
			}
			setClientCORSHeaders(ctx, origin)

			ctx.Request().Body = http.MaxBytesReader(ctx.Response().Writer, ctx.Request().Body, cfg.MaxBodyBytes)
			ctx.Set(identityContextKey, id)
			return next(ctx)
		}
	}
}
