package authentication

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/mfa"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
)

// MFAChallengeResponse is returned by login instead of session cookies when
// the user has two-factor authentication turned on.
type MFAChallengeResponse struct {
	MFARequired bool   `json:"mfaRequired"`
	MFAToken    string `json:"mfaToken"`
}

// startSession issues session cookies for u and writes the login response.
func (h *Handlers) startSession(c hs.BaseContext, u *entities.User) error {
	accessToken, refreshToken, err := h.AuthenticationService.Generate(c.Request().Context(), u)
	if err != nil {
		c.Log.WithError(err).Debug("failed to generate access and refresh token for user")
		return echo.ErrInternalServerError
	}
	h.CookieService.SetAccessToken(c, accessToken)
	h.CookieService.SetRefreshToken(c, refreshToken)
	if len(u.Teams) > 0 {
		if _, hasTeam := h.CookieService.GetActiveTeamID(c); !hasTeam {
			_ = h.CookieService.SetActiveTeamID(c, u.Teams[0].ID)
		}
	}
	return c.JSON(http.StatusOK, newPostLoginResponse(u, h.UserService, h.TeamService))
}

// requiresMFA reports whether u must pass a second factor before a session
// is issued. Without an MFA service 2FA is treated as off.
func (h *Handlers) requiresMFA(c hs.BaseContext, u *entities.User) (bool, error) {
	if h.MFAService == nil {
		return false, nil
	}
	return h.MFAService.IsEnabled(c.Request().Context(), u.ID)
}

type PostLogin2FARequest struct {
	MFAToken string `json:"mfaToken" validate:"required,min=16,max=128"`
	Code     string `json:"code" validate:"required,min=6,max=32"`
}

// PostLogin2FA completes a login that returned mfaRequired.
func (h *Handlers) PostLogin2FA(c hs.BaseContext) error {
	if h.MFAService == nil {
		return echo.ErrNotFound
	}
	req, err := helpers.Bind[PostLogin2FARequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	userID, err := h.MFAService.CompleteChallenge(c.Request().Context(), req.MFAToken, req.Code)
	if err != nil {
		if errors.Is(err, mfa.ErrInvalidCode) || errors.Is(err, mfa.ErrChallenge) {
			return echo.ErrUnauthorized
		}
		c.Log.WithError(err).Error("failed to complete 2fa challenge")
		return echo.ErrInternalServerError
	}
	u, err := h.UserService.GetUserAndTeamsByUserID(c.Request().Context(), userID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	c.Log.WithField("user_id", u.ID).Info("user authenticated with 2fa")
	return h.startSession(c, u)
}

// mfaRedirectURL sends an OAuth login that still needs a second factor to the
// Hub login page. The challenge token travels in the fragment, so it is never
// sent to a server or leaked through a Referer header.
func (h *Handlers) mfaRedirectURL(token string) string {
	u, err := url.Parse(h.OAuthConfig.SuccessURL)
	if err != nil || u.Host == "" {
		u = &url.URL{Scheme: "https", Host: "my.opsway.eu"}
	}
	u.Path = "/login/2fa"
	u.RawQuery = ""
	u.Fragment = "token=" + token
	return u.String()
}

type GetMFAStatusResponse struct {
	Enabled bool `json:"enabled"`
}

func (h *Handlers) GetMFAStatus(c hs.AuthenticatedContext) error {
	if h.MFAService == nil {
		return c.JSON(http.StatusOK, GetMFAStatusResponse{})
	}
	on, err := h.MFAService.IsEnabled(c.Request().Context(), c.UserID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, GetMFAStatusResponse{Enabled: on})
}

func (h *Handlers) PostMFASetup(c hs.AuthenticatedContext) error {
	if h.MFAService == nil {
		return echo.ErrNotFound
	}
	u, err := h.UserService.GetUserByID(c.Request().Context(), c.UserID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	setup, err := h.MFAService.BeginSetup(c.Request().Context(), u)
	if errors.Is(err, mfa.ErrAlreadyEnabled) {
		return echo.NewHTTPError(http.StatusConflict, "two-factor authentication is already on")
	}
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, setup)
}

type MFACodeRequest struct {
	Code string `json:"code" validate:"required,min=6,max=32"`
}

type PostMFAEnableResponse struct {
	RecoveryCodes []string `json:"recoveryCodes"`
}

func (h *Handlers) PostMFAEnable(c hs.AuthenticatedContext) error {
	if h.MFAService == nil {
		return echo.ErrNotFound
	}
	req, err := helpers.Bind[MFACodeRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	codes, err := h.MFAService.Enable(c.Request().Context(), c.UserID, req.Code)
	switch {
	case errors.Is(err, mfa.ErrInvalidCode):
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "that code is not valid; check your authenticator's clock")
	case errors.Is(err, mfa.ErrNotEnrolled):
		return echo.NewHTTPError(http.StatusConflict, "start setup first")
	case errors.Is(err, mfa.ErrAlreadyEnabled):
		return echo.NewHTTPError(http.StatusConflict, "two-factor authentication is already on")
	case err != nil:
		return echo.ErrInternalServerError
	}
	c.Log.Info("two-factor authentication enabled")
	return c.JSON(http.StatusOK, PostMFAEnableResponse{RecoveryCodes: codes})
}

func (h *Handlers) PostMFADisable(c hs.AuthenticatedContext) error {
	if h.MFAService == nil {
		return echo.ErrNotFound
	}
	req, err := helpers.Bind[MFACodeRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	err = h.MFAService.Disable(c.Request().Context(), c.UserID, req.Code)
	switch {
	case errors.Is(err, mfa.ErrInvalidCode), errors.Is(err, mfa.ErrNotEnrolled):
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "that code is not valid")
	case err != nil:
		return echo.ErrInternalServerError
	}
	c.Log.Info("two-factor authentication disabled")
	return c.NoContent(http.StatusNoContent)
}
