package prometheus

import (
	"context"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// HubCollector exports counts of Hub-owned records. Product metrics are
// exported by each product service.
type HubCollector struct {
	db        *gorm.DB
	teamsDesc *prometheus.Desc
	usersDesc *prometheus.Desc
}

func NewHubCollector(db *gorm.DB) *HubCollector {
	return &HubCollector{
		db:        db,
		teamsDesc: prometheus.NewDesc("opsway_hub_teams_total", "Total number of teams.", nil, nil),
		usersDesc: prometheus.NewDesc("opsway_hub_users_total", "Total number of users.", nil, nil),
	}
}

func (c *HubCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.teamsDesc
	ch <- c.usersDesc
}

func (c *HubCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for table, desc := range map[string]*prometheus.Desc{"teams": c.teamsDesc, "users": c.usersDesc} {
		var n int64
		if err := c.db.WithContext(ctx).Table(table).Count(&n).Error; err == nil {
			ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(n))
		}
	}
}

func Register(e *echo.Echo, logger *logrus.Entry, db *gorm.DB) {
	if db != nil {
		if err := prometheus.Register(NewHubCollector(db)); err != nil {
			logger.WithError(err).Warn("failed to register Hub Prometheus collector")
		}
	}
	e.GET("/metrics", echo.WrapHandler(promhttp.Handler()))
}
