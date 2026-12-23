package monitoringproxy

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"
)

// RegisterHeartbeatPings forwards legacy Hub heartbeat ping URLs
// (/v1/teams/:teamId/heartbeats/:heartbeatId/ping) to the Monitoring API,
// which owns heartbeats since the Monitoring split.
func RegisterHeartbeatPings(e *echo.Group, logger *logrus.Entry, monitoringURL string) {
	target, err := url.Parse(strings.TrimRight(strings.TrimSpace(monitoringURL), "/"))
	if err != nil || target.Host == "" {
		logger.WithField("monitoring_url", monitoringURL).Warn("monitoring URL not configured; legacy heartbeat pings will return 503")
		unavailable := func(c echo.Context) error { return echo.ErrServiceUnavailable }
		e.GET("/teams/:teamId/heartbeats/:heartbeatId/ping", unavailable)
		e.POST("/teams/:teamId/heartbeats/:heartbeatId/ping", unavailable)
		return
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		logger.WithError(err).Warn("failed to forward heartbeat ping to monitoring")
		w.WriteHeader(http.StatusBadGateway)
	}
	baseDirector := proxy.Director
	proxy.Director = func(r *http.Request) {
		baseDirector(r)
		r.Host = target.Host
	}

	forward := func(c echo.Context) error {
		proxy.ServeHTTP(c.Response(), c.Request())
		return nil
	}
	e.GET("/teams/:teamId/heartbeats/:heartbeatId/ping", forward)
	e.POST("/teams/:teamId/heartbeats/:heartbeatId/ping", forward)
}
