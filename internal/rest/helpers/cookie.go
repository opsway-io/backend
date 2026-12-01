package helpers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/authentication"
)

const (
	AccessTokenCookieName  = "access_token"
	RefreshTokenCookieName = "refresh_token"
	ActiveTeamCookieName   = "opsway_team_id"
)

type CookieService interface {
	SetAccessToken(c echo.Context, value string) error
	SetRefreshToken(c echo.Context, value string) error
	GetAccessToken(c echo.Context) (*http.Cookie, error)
	GetRefreshToken(c echo.Context) (*http.Cookie, error)
	SetActiveTeamID(c echo.Context, teamID uint) error
	ClearActiveTeamID(c echo.Context) error
	GetActiveTeamID(c echo.Context) (uint, bool)
}

type CookieServiceImpl struct {
	authConfig *authentication.Config
}

func NewCookieService(authConfig *authentication.Config) CookieService {
	return &CookieServiceImpl{
		authConfig: authConfig,
	}
}

func (s *CookieServiceImpl) SetAccessToken(c echo.Context, value string) error {
	cookie := new(http.Cookie)
	cookie.Name = AccessTokenCookieName
	cookie.Value = value
	cookie.Expires = time.Now().Add(s.authConfig.RefreshExpiresIn)
	cookie.Domain = s.authConfig.CookieDomain
	cookie.Path = "/"
	cookie.SameSite = http.SameSiteLaxMode
	cookie.Secure = s.authConfig.CookieSecure
	cookie.HttpOnly = true

	c.SetCookie(cookie)

	return nil
}

func (s *CookieServiceImpl) SetRefreshToken(c echo.Context, value string) error {
	cookie := new(http.Cookie)
	cookie.Name = RefreshTokenCookieName
	cookie.Value = value
	cookie.Expires = time.Now().Add(s.authConfig.RefreshExpiresIn)
	cookie.Domain = s.authConfig.CookieDomain
	cookie.Path = "/"
	cookie.SameSite = http.SameSiteLaxMode
	cookie.Secure = s.authConfig.CookieSecure
	cookie.HttpOnly = true

	c.SetCookie(cookie)

	return nil
}

func (s *CookieServiceImpl) GetAccessToken(c echo.Context) (*http.Cookie, error) {
	return c.Cookie(AccessTokenCookieName)
}

func (s *CookieServiceImpl) GetRefreshToken(c echo.Context) (*http.Cookie, error) {
	return c.Cookie(RefreshTokenCookieName)
}

func (s *CookieServiceImpl) SetActiveTeamID(c echo.Context, teamID uint) error {
	cookie := new(http.Cookie)
	cookie.Name = ActiveTeamCookieName
	cookie.Value = strconv.FormatUint(uint64(teamID), 10)
	cookie.Expires = time.Now().Add(s.authConfig.RefreshExpiresIn)
	cookie.Domain = s.authConfig.CookieDomain
	cookie.Path = "/"
	cookie.SameSite = http.SameSiteLaxMode
	cookie.Secure = s.authConfig.CookieSecure
	cookie.HttpOnly = false

	c.SetCookie(cookie)
	return nil
}

func (s *CookieServiceImpl) ClearActiveTeamID(c echo.Context) error {
	cookie := new(http.Cookie)
	cookie.Name = ActiveTeamCookieName
	cookie.Value = ""
	cookie.Expires = time.Unix(0, 0)
	cookie.MaxAge = -1
	cookie.Domain = s.authConfig.CookieDomain
	cookie.Path = "/"
	cookie.SameSite = http.SameSiteLaxMode
	cookie.Secure = s.authConfig.CookieSecure
	cookie.HttpOnly = false

	c.SetCookie(cookie)
	return nil
}

func (s *CookieServiceImpl) GetActiveTeamID(c echo.Context) (uint, bool) {
	cookie, err := c.Cookie(ActiveTeamCookieName)
	if err != nil || cookie == nil {
		return 0, false
	}
	parsed, err := strconv.ParseUint(strings.TrimSpace(cookie.Value), 10, 64)
	if err != nil || parsed == 0 {
		return 0, false
	}
	return uint(parsed), true
}
