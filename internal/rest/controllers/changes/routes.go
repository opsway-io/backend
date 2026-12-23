package changes

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/changes"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	mw "github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/team"
	"github.com/sirupsen/logrus"
)

type Handlers struct {
	ChangesService changes.Service
	APIKeyService  apikey.Service
}

// Register mounts change tracking: team routes on authRoot (session auth) and
// CI/CD and Flux ingestion on root (team API key with the ingest scope).
func Register(root, authRoot *echo.Group, logger *logrus.Entry, teamService team.Service, changesService changes.Service, apiKeyService apikey.Service) {
	h := &Handlers{ChangesService: changesService, APIKeyService: apiKeyService}
	TeamGuard := mw.TeamGuardFactory(logger, teamService)
	AuthHandler := hs.AuthenticatedHandlerFactory(logger)

	g := authRoot.Group("/teams/:teamId/changes", TeamGuard())
	g.GET("", AuthHandler(h.GetChanges))
	g.POST("", AuthHandler(h.PostChange))
	g.GET("/summary", AuthHandler(h.GetSummary))
	g.GET("/correlate", AuthHandler(h.GetCorrelate))
	g.GET("/:changeId", AuthHandler(h.GetChange))
	g.POST("/:changeId/rollback", AuthHandler(h.PostRollback))

	ingest := root.Group("/ingest", h.ingestKeyGuard)
	ingest.POST("/change", h.PostIngestChange)
	ingest.POST("/flux", h.PostIngestFlux)
}

const ingestTeamKey = "changes_ingest_team_id"

func hasIngestScope(scopes []string) bool {
	if len(scopes) == 0 {
		return true
	}
	for _, s := range scopes {
		switch s {
		case "all", "admin", "ingest":
			return true
		}
	}
	return false
}

func (h *Handlers) ingestKeyGuard(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		typ, token, ok := strings.Cut(c.Request().Header.Get("Authorization"), " ")
		if !ok || typ != "Bearer" || strings.TrimSpace(token) == "" {
			return echo.ErrUnauthorized
		}
		key, err := h.APIKeyService.GetByPlaintext(c.Request().Context(), strings.TrimSpace(token))
		if err != nil || key == nil {
			return echo.ErrUnauthorized
		}
		if !hasIngestScope(key.Scopes) {
			return echo.NewHTTPError(http.StatusForbidden, "API key lacks the ingest scope")
		}
		c.Set(ingestTeamKey, key.TeamID)
		return next(c)
	}
}

type TeamRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=0"`
}

type GetChangesRequest struct {
	TeamID      uint   `param:"teamId" validate:"required,numeric,gte=0"`
	Service     string `query:"service"`
	Environment string `query:"environment"`
	Kind        string `query:"kind"`
	RiskLevel   string `query:"riskLevel"`
}

func (h *Handlers) GetChanges(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[GetChangesRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	list, err := h.ChangesService.List(c.Request().Context(), req.TeamID, changes.ListFilter{
		Service: req.Service, Environment: req.Environment, Kind: req.Kind, RiskLevel: req.RiskLevel,
	})
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]any{"changes": list, "total": len(list)})
}

type PostChangeRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=0"`
	changes.Input
}

func (h *Handlers) PostChange(c hs.AuthenticatedContext) error {
	var req PostChangeRequest
	if err := c.Bind(&req); err != nil {
		return echo.ErrBadRequest
	}
	teamID, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
	if err != nil {
		return echo.ErrBadRequest
	}
	ev, err := h.ChangesService.Record(c.Request().Context(), uint(teamID), req.Input)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return c.JSON(http.StatusCreated, ev)
}

func (h *Handlers) GetSummary(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[TeamRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	sum, err := h.ChangesService.Summary(c.Request().Context(), req.TeamID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, sum)
}

type GetCorrelateRequest struct {
	TeamID        uint   `param:"teamId" validate:"required,numeric,gte=0"`
	Service       string `query:"service"`
	Around        string `query:"around"`
	WindowMinutes int    `query:"windowMinutes"`
}

func (h *Handlers) GetCorrelate(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[GetCorrelateRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	around := time.Now().UTC()
	if t, perr := time.Parse(time.RFC3339, strings.TrimSpace(req.Around)); perr == nil {
		around = t.UTC()
	}
	list, err := h.ChangesService.Correlate(c.Request().Context(), req.TeamID, req.Service, around, req.WindowMinutes)
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, map[string]any{
		"service":    req.Service,
		"around":     around.Format(time.RFC3339),
		"candidates": list,
	})
}

type ChangeRequest struct {
	TeamID   uint `param:"teamId" validate:"required,numeric,gte=0"`
	ChangeID uint `param:"changeId" validate:"required,numeric,gte=0"`
}

func (h *Handlers) GetChange(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[ChangeRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	ev, err := h.ChangesService.Get(c.Request().Context(), req.TeamID, req.ChangeID)
	if errors.Is(err, changes.ErrNotFound) {
		return echo.ErrNotFound
	}
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, ev)
}

func (h *Handlers) PostRollback(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[ChangeRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	ev, err := h.ChangesService.MarkRolledBack(c.Request().Context(), req.TeamID, req.ChangeID)
	if errors.Is(err, changes.ErrNotFound) {
		return echo.ErrNotFound
	}
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, ev)
}

func (h *Handlers) PostIngestChange(c echo.Context) error {
	teamID, _ := c.Get(ingestTeamKey).(uint)
	var in changes.Input
	if err := c.Bind(&in); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid change payload")
	}
	ev, err := h.ChangesService.Record(c.Request().Context(), teamID, in)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return c.JSON(http.StatusCreated, ev)
}

func (h *Handlers) PostIngestFlux(c echo.Context) error {
	teamID, _ := c.Get(ingestTeamKey).(uint)
	var ev changes.FluxEvent
	if err := c.Bind(&ev); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid flux event payload")
	}
	change, dedup, err := h.ChangesService.RecordFlux(c.Request().Context(), teamID, ev)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	switch {
	case change == nil:
		return c.JSON(http.StatusOK, map[string]any{"ignored": true})
	case dedup:
		return c.JSON(http.StatusOK, map[string]any{"deduplicated": true, "change": change})
	}
	return c.JSON(http.StatusCreated, change)
}
