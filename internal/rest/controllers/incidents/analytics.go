package incidents

import (
	"math"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
)

type GetIncidentAnalyticsRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=0"`
	Days   int  `query:"days" validate:"omitempty,gte=1,lte=365"`
}

type GetIncidentAnalyticsResponse struct {
	WindowDays           int     `json:"windowDays"`
	TotalIncidents       int     `json:"totalIncidents"`
	ResolvedIncidents    int     `json:"resolvedIncidents"`
	AcknowledgedIncidents int    `json:"acknowledgedIncidents"`
	MTTRSeconds          float64 `json:"mttrSeconds"`
	MTTASeconds          float64 `json:"mttaSeconds"`
	MTBFSeconds          float64 `json:"mtbfSeconds"`
	IncidentRatePerDay   float64 `json:"incidentRatePerDay"`
	DORARating           string  `json:"doraRating"`
}

func (h *Handlers) GetIncidentAnalytics(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[GetIncidentAnalyticsRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind GetIncidentAnalyticsRequest")
		return echo.ErrBadRequest
	}

	days := req.Days
	if days <= 0 {
		days = 30
	}

	limit := 1000
	offset := 0
	allIncidents, err := h.IncidentService.GetByTeamIDPaginated(c.Request().Context(), req.TeamID, &offset, &limit)
	if err != nil {
		c.Log.WithError(err).Error("failed to fetch incidents for analytics")
		return echo.ErrInternalServerError
	}

	var list []entities.Incident
	if allIncidents != nil {
		list = *allIncidents
	}

	resp := computeIncidentAnalytics(list, days, time.Now().UTC())
	return c.JSON(http.StatusOK, resp)
}

func computeIncidentAnalytics(incidents []entities.Incident, windowDays int, now time.Time) GetIncidentAnalyticsResponse {
	if windowDays <= 0 {
		windowDays = 30
	}
	cutoff := now.Add(-time.Duration(windowDays) * 24 * time.Hour)

	var (
		total        int
		resolved     int
		acknowledged int
		mttrSum      float64
		mttrCount    int
		mttaSum      float64
		mttaCount    int
	)

	for _, inc := range incidents {
		if inc.CreatedAt.Before(cutoff) {
			continue
		}
		total++
		if inc.Resolved {
			resolved++
			if inc.ResolvedAt != nil && !inc.ResolvedAt.Before(inc.CreatedAt) {
				mttrSum += inc.ResolvedAt.Sub(inc.CreatedAt).Seconds()
				mttrCount++
			}
		}
		if inc.Acknowledged {
			acknowledged++
			if inc.AcknowledgedAt != nil && !inc.AcknowledgedAt.Before(inc.CreatedAt) {
				mttaSum += inc.AcknowledgedAt.Sub(inc.CreatedAt).Seconds()
				mttaCount++
			}
		}
	}

	mttr := 0.0
	if mttrCount > 0 {
		mttr = math.Round(mttrSum / float64(mttrCount))
	}

	mtta := 0.0
	if mttaCount > 0 {
		mtta = math.Round(mttaSum / float64(mttaCount))
	}

	windowSeconds := float64(windowDays) * 86400.0
	mtbf := windowSeconds
	if total > 0 {
		mtbf = math.Round(windowSeconds / float64(total))
	}

	ratePerDay := math.Round((float64(total)/float64(windowDays))*100) / 100

	return GetIncidentAnalyticsResponse{
		WindowDays:            windowDays,
		TotalIncidents:        total,
		ResolvedIncidents:     resolved,
		AcknowledgedIncidents: acknowledged,
		MTTRSeconds:           mttr,
		MTTASeconds:           mtta,
		MTBFSeconds:           mtbf,
		IncidentRatePerDay:    ratePerDay,
		DORARating:            classifyDORARating(mttr, total),
	}
}

func classifyDORARating(mttrSeconds float64, totalIncidents int) string {
	if totalIncidents == 0 || mttrSeconds < 3600 {
		return "ELITE"
	}
	if mttrSeconds < 86400 {
		return "HIGH"
	}
	if mttrSeconds < 7*86400 {
		return "MEDIUM"
	}
	return "LOW"
}
