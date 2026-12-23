package authentication

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/passkey"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"
)

type PasskeyHandlers struct {
	Handlers
	PasskeyService passkey.Service
}

// RegisterPasskeys mounts passkey management (session required) and
// usernameless passkey sign-in. A passkey is a second factor on its own, so
// passkey sign-in does not ask for a TOTP code.
func RegisterPasskeys(
	e *echo.Group,
	authRoot *echo.Group,
	logger *logrus.Entry,
	cookieService helpers.CookieService,
	authenticationService authentication.Service,
	teamService team.Service,
	userService user.Service,
	passkeyService passkey.Service,
	opts ...Option,
) {
	h := &PasskeyHandlers{
		Handlers: Handlers{
			CookieService:         cookieService,
			AuthenticationService: authenticationService,
			TeamService:           teamService,
			UserService:           userService,
		},
		PasskeyService: passkeyService,
	}
	for _, o := range opts {
		o(&h.Handlers)
	}
	BaseHandler := hs.BaseHandlerFactory(logger)
	AuthHandler := hs.AuthenticatedHandlerFactory(logger)

	authRoot.GET("/auth/passkeys", AuthHandler(h.GetPasskeys))
	authRoot.POST("/auth/passkeys/register/begin", AuthHandler(h.PostPasskeyRegisterBegin))
	authRoot.POST("/auth/passkeys/register/finish", AuthHandler(h.PostPasskeyRegisterFinish))
	authRoot.DELETE("/auth/passkeys/:passkeyId", AuthHandler(h.DeletePasskey))

	login := e.Group("/auth/login/passkey")
	login.Use(middleware.RateLimiterWithConfig(middleware.RateLimiterConfig{
		Store: middleware.NewRateLimiterMemoryStoreWithConfig(middleware.RateLimiterMemoryStoreConfig{
			Rate: rate.Limit(10), Burst: 30, ExpiresIn: 3 * time.Minute,
		}),
		IdentifierExtractor: func(c echo.Context) (string, error) { return c.RealIP(), nil },
	}))
	login.POST("/begin", BaseHandler(h.PostPasskeyLoginBegin))
	login.POST("/finish", BaseHandler(h.PostPasskeyLoginFinish))
}

type PasskeyResponse struct {
	ID         uint    `json:"id"`
	Name       string  `json:"name"`
	CreatedAt  string  `json:"createdAt"`
	LastUsedAt *string `json:"lastUsedAt"`
}

func (h *PasskeyHandlers) GetPasskeys(c hs.AuthenticatedContext) error {
	rows, err := h.PasskeyService.List(c.Request().Context(), c.UserID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	out := make([]PasskeyResponse, 0, len(rows))
	for _, r := range rows {
		p := PasskeyResponse{ID: r.ID, Name: r.Name, CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339)}
		if r.LastUsedAt != nil {
			s := r.LastUsedAt.UTC().Format(time.RFC3339)
			p.LastUsedAt = &s
		}
		out = append(out, p)
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"passkeys": out})
}

func (h *PasskeyHandlers) PostPasskeyRegisterBegin(c hs.AuthenticatedContext) error {
	u, err := h.UserService.GetUserByID(c.Request().Context(), c.UserID)
	if err != nil || u == nil {
		return echo.ErrUnauthorized
	}
	creation, err := h.PasskeyService.BeginRegistration(c.Request().Context(), u)
	if err != nil {
		c.Log.WithError(err).Error("failed to begin passkey registration")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, creation)
}

type PostPasskeyRegisterFinishRequest struct {
	Name       string          `json:"name"`
	Credential json.RawMessage `json:"credential"`
}

func (h *PasskeyHandlers) PostPasskeyRegisterFinish(c hs.AuthenticatedContext) error {
	var req PostPasskeyRegisterFinishRequest
	if err := c.Bind(&req); err != nil || len(req.Credential) == 0 {
		return echo.ErrBadRequest
	}
	u, err := h.UserService.GetUserByID(c.Request().Context(), c.UserID)
	if err != nil || u == nil {
		return echo.ErrUnauthorized
	}
	row, err := h.PasskeyService.FinishRegistration(c.Request().Context(), u, req.Name, req.Credential)
	if err != nil {
		if errors.Is(err, passkey.ErrSession) || errors.Is(err, passkey.ErrCredential) {
			c.Log.WithError(err).Info("passkey registration rejected")
			return echo.NewHTTPError(http.StatusBadRequest, "passkey registration failed, try again")
		}
		c.Log.WithError(err).Error("failed to finish passkey registration")
		return echo.ErrInternalServerError
	}
	c.Log.WithField("passkey_id", row.ID).Info("passkey added")
	return c.JSON(http.StatusCreated, PasskeyResponse{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339)})
}

func (h *PasskeyHandlers) DeletePasskey(c hs.AuthenticatedContext) error {
	id, err := strconv.ParseUint(c.Param("passkeyId"), 10, 64)
	if err != nil {
		return echo.ErrBadRequest
	}
	if err := h.PasskeyService.Delete(c.Request().Context(), c.UserID, uint(id)); err != nil {
		if errors.Is(err, passkey.ErrNotFound) {
			return echo.ErrNotFound
		}
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusNoContent)
}

type PasskeyLoginBeginResponse struct {
	CeremonyID string      `json:"ceremonyId"`
	Options    interface{} `json:"options"`
}

func (h *PasskeyHandlers) PostPasskeyLoginBegin(c hs.BaseContext) error {
	assertion, id, err := h.PasskeyService.BeginLogin(c.Request().Context())
	if err != nil {
		c.Log.WithError(err).Error("failed to begin passkey login")
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, PasskeyLoginBeginResponse{CeremonyID: id, Options: assertion})
}

type PostPasskeyLoginFinishRequest struct {
	CeremonyID string          `json:"ceremonyId"`
	Credential json.RawMessage `json:"credential"`
}

func (h *PasskeyHandlers) PostPasskeyLoginFinish(c hs.BaseContext) error {
	var req PostPasskeyLoginFinishRequest
	if err := c.Bind(&req); err != nil || req.CeremonyID == "" || len(req.Credential) == 0 {
		return echo.ErrBadRequest
	}
	userID, err := h.PasskeyService.FinishLogin(c.Request().Context(), req.CeremonyID, req.Credential)
	if err != nil {
		if errors.Is(err, passkey.ErrSession) || errors.Is(err, passkey.ErrCredential) {
			c.Log.WithError(err).Info("passkey login rejected")
			return echo.ErrUnauthorized
		}
		c.Log.WithError(err).Error("failed to finish passkey login")
		return echo.ErrInternalServerError
	}
	u, err := h.UserService.GetUserAndTeamsByUserID(c.Request().Context(), userID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	if err := h.checkPolicy(c, u); err != nil || c.Response().Committed {
		return err
	}
	c.Log.WithField("user_id", u.ID).Info("user authenticated with passkey")
	return h.startSession(c, u)
}
