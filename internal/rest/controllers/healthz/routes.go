package healthz

import (
	"context"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// Register exposes a fast liveness probe (/healthz) and a dependency-aware readiness probe
// (/readyz) that pings Postgres and Redis so Kubernetes stops routing traffic to replicas
// that cannot serve requests.
func Register(e *echo.Group, logger *logrus.Entry, db *gorm.DB, rdb *redis.Client) {
	e.GET("/healthz", func(c echo.Context) error {
		logger.Debug("healthz check")

		return c.JSON(http.StatusOK, map[string]string{
			"status": "ok",
		})
	})

	e.GET("/readyz", func(c echo.Context) error {
		ctx, cancel := context.WithTimeout(c.Request().Context(), 3*time.Second)
		defer cancel()

		if db != nil {
			sqlDB, err := db.DB()
			if err != nil || sqlDB.PingContext(ctx) != nil {
				logger.Warn("readyz: postgres unavailable")
				return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": "not_ready", "dependency": "postgres"})
			}
		}
		if rdb != nil {
			if err := rdb.Ping(ctx).Err(); err != nil {
				logger.WithError(err).Warn("readyz: redis unavailable")
				return c.JSON(http.StatusServiceUnavailable, map[string]string{"status": "not_ready", "dependency": "redis"})
			}
		}

		return c.JSON(http.StatusOK, map[string]string{"status": "ready"})
	})
}
