package sso

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	mw "github.com/opsway-io/backend/internal/rest/middleware"
	ssosvc "github.com/opsway-io/backend/internal/sso"
	"github.com/opsway-io/backend/internal/team"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"
)

type Handlers struct {
	SSO                   *ssosvc.Service
	AuthenticationService authentication.Service
	CookieService         helpers.CookieService
	Config                authentication.SSOConfig
	Logger                *logrus.Entry
}

// Register mounts SSO administration (team owners), the sign-in flow, and
// the SCIM 2.0 API.
func Register(
	root, authRoot *echo.Group,
	logger *logrus.Entry,
	teamService team.Service,
	authenticationService authentication.Service,
	cookieService helpers.CookieService,
	cfg authentication.SSOConfig,
	svc *ssosvc.Service,
) {
	h := &Handlers{SSO: svc, AuthenticationService: authenticationService, CookieService: cookieService, Config: cfg, Logger: logger}
	AuthHandler := hs.AuthenticatedHandlerFactory(logger)
	BaseHandler := hs.BaseHandlerFactory(logger)
	TeamGuard := mw.TeamGuardFactory(logger, teamService)
	AllowedRoles := mw.RoleGuardFactory(logger, teamService)

	admin := authRoot.Group("/teams/:teamId/sso", TeamGuard(), AllowedRoles(mw.UserRoleOwner))
	admin.GET("", AuthHandler(h.GetConfig))
	admin.PUT("", AuthHandler(h.PutConfig))
	admin.DELETE("", AuthHandler(h.DeleteConfig))
	admin.GET("/domains", AuthHandler(h.GetDomains))
	admin.POST("/domains", AuthHandler(h.PostDomain))
	admin.POST("/domains/:domain/verify", AuthHandler(h.PostVerifyDomain))
	admin.DELETE("/domains/:domain", AuthHandler(h.DeleteDomain))
	admin.POST("/scim-token", AuthHandler(h.PostSCIMToken))

	login := root.Group("/auth/sso")
	login.Use(middleware.RateLimiterWithConfig(middleware.RateLimiterConfig{
		Store: middleware.NewRateLimiterMemoryStoreWithConfig(middleware.RateLimiterMemoryStoreConfig{
			Rate: rate.Limit(10), Burst: 30, ExpiresIn: 3 * time.Minute,
		}),
		IdentifierExtractor: func(c echo.Context) (string, error) { return c.RealIP(), nil },
	}))
	login.POST("/discover", BaseHandler(h.PostDiscover))
	// POST form, so the email never appears in a URL or access log.
	login.POST("/start", BaseHandler(h.PostStart))
	login.GET("/callback", BaseHandler(h.GetCallback))

	registerSCIM(root.Group("/scim/v2"), h)
}

func (h *Handlers) scimBaseURL() string {
	if u, err := url.Parse(h.Config.CallbackURL); err == nil && u.Host != "" {
		return u.Scheme + "://" + u.Host + "/v1/scim/v2"
	}
	return "/v1/scim/v2"
}

type ConfigResponse struct {
	Configured      bool              `json:"configured"`
	Issuer          string            `json:"issuer"`
	ClientID        string            `json:"clientId"`
	HasClientSecret bool              `json:"hasClientSecret"`
	Enabled         bool              `json:"enabled"`
	Enforced        bool              `json:"enforced"`
	DefaultRole     entities.TeamRole `json:"defaultRole"`
	CallbackURL     string            `json:"callbackUrl"`
	HasSCIMToken    bool              `json:"hasScimToken"`
	SCIMBaseURL     string            `json:"scimBaseUrl"`
}

func (h *Handlers) configResponse(c *entities.TeamSSOConfig) ConfigResponse {
	r := ConfigResponse{CallbackURL: h.Config.CallbackURL, SCIMBaseURL: h.scimBaseURL(), DefaultRole: entities.TeamRoleMember}
	if c != nil {
		r.Configured, r.Issuer, r.ClientID = true, c.Issuer, c.ClientID
		r.HasClientSecret, r.Enabled, r.Enforced = c.ClientSecretSealed != "", c.Enabled, c.Enforced
		r.DefaultRole, r.HasSCIMToken = c.DefaultRole, c.SCIMTokenHash != ""
	}
	return r
}

type teamParam struct {
	TeamID uint `param:"teamId" validate:"required,gt=0"`
}

func (h *Handlers) GetConfig(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[teamParam](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	cfg, err := h.SSO.GetConfig(c.Request().Context(), req.TeamID)
	if err != nil && !errors.Is(err, ssosvc.ErrNotConfigured) {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, h.configResponse(cfg))
}

type PutConfigRequest struct {
	TeamID       uint              `param:"teamId" validate:"required,gt=0"`
	Issuer       string            `json:"issuer" validate:"required,max=512"`
	ClientID     string            `json:"clientId" validate:"required,max=512"`
	ClientSecret string            `json:"clientSecret" validate:"max=2048"`
	Enabled      bool              `json:"enabled"`
	Enforced     bool              `json:"enforced"`
	DefaultRole  entities.TeamRole `json:"defaultRole"`
}

func (h *Handlers) PutConfig(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutConfigRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if req.Enforced {
		domains, _ := h.SSO.ListDomains(c.Request().Context(), req.TeamID)
		verified := false
		for _, d := range domains {
			verified = verified || d.VerifiedAt != nil
		}
		if !verified || !req.Enabled {
			return echo.NewHTTPError(http.StatusBadRequest, "Turn on SSO and verify at least one domain before enforcing it.")
		}
	}
	cfg, err := h.SSO.SaveConfig(c.Request().Context(), req.TeamID, ssosvc.ConfigInput{
		Issuer: req.Issuer, ClientID: req.ClientID, ClientSecret: req.ClientSecret,
		Enabled: req.Enabled, Enforced: req.Enforced, DefaultRole: req.DefaultRole,
	})
	if errors.Is(err, ssosvc.ErrInvalidConfig) {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	if err != nil {
		c.Log.WithError(err).Error("failed to save sso config")
		return echo.ErrInternalServerError
	}
	c.Log.WithField("team_id", req.TeamID).WithField("enabled", cfg.Enabled).WithField("enforced", cfg.Enforced).Info("sso config saved")
	return c.JSON(http.StatusOK, h.configResponse(cfg))
}

func (h *Handlers) DeleteConfig(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[teamParam](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if err := h.SSO.DeleteConfig(c.Request().Context(), req.TeamID); err != nil {
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusNoContent)
}

type DomainResponse struct {
	Domain     string  `json:"domain"`
	Verified   bool    `json:"verified"`
	VerifiedAt *string `json:"verifiedAt"`
	TXTName    string  `json:"txtName"`
	TXTValue   string  `json:"txtValue"`
}

func toDomainResponse(d *entities.SSODomain) DomainResponse {
	name, value := ssosvc.TXTRecord(d)
	r := DomainResponse{Domain: d.Domain, Verified: d.VerifiedAt != nil, TXTName: name, TXTValue: value}
	if d.VerifiedAt != nil {
		s := d.VerifiedAt.UTC().Format(time.RFC3339)
		r.VerifiedAt = &s
	}
	return r
}

func (h *Handlers) GetDomains(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[teamParam](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	domains, err := h.SSO.ListDomains(c.Request().Context(), req.TeamID)
	if err != nil {
		return echo.ErrInternalServerError
	}
	out := make([]DomainResponse, 0, len(domains))
	for i := range domains {
		out = append(out, toDomainResponse(&domains[i]))
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"domains": out})
}

type PostDomainRequest struct {
	TeamID uint   `param:"teamId" validate:"required,gt=0"`
	Domain string `json:"domain" validate:"required,max=253"`
}

func (h *Handlers) PostDomain(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostDomainRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	d, err := h.SSO.AddDomain(c.Request().Context(), req.TeamID, req.Domain)
	switch {
	case errors.Is(err, ssosvc.ErrInvalidDomain):
		return echo.NewHTTPError(http.StatusBadRequest, "Enter a domain like example.com.")
	case errors.Is(err, ssosvc.ErrDomainTaken):
		return echo.NewHTTPError(http.StatusConflict, "Another team has already verified this domain.")
	case err != nil:
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusCreated, toDomainResponse(d))
}

type domainParam struct {
	TeamID uint   `param:"teamId" validate:"required,gt=0"`
	Domain string `param:"domain" validate:"required"`
}

func (h *Handlers) PostVerifyDomain(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[domainParam](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	d, err := h.SSO.VerifyDomain(c.Request().Context(), req.TeamID, req.Domain)
	switch {
	case errors.Is(err, ssosvc.ErrDomainNotFound):
		return echo.ErrNotFound
	case errors.Is(err, ssosvc.ErrVerification):
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "The TXT record was not found yet. DNS changes can take a while to appear.")
	case errors.Is(err, ssosvc.ErrDomainTaken):
		return echo.NewHTTPError(http.StatusConflict, "Another team has already verified this domain.")
	case err != nil:
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusOK, toDomainResponse(d))
}

func (h *Handlers) DeleteDomain(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[domainParam](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	if err := h.SSO.DeleteDomain(c.Request().Context(), req.TeamID, req.Domain); err != nil {
		if errors.Is(err, ssosvc.ErrDomainNotFound) {
			return echo.ErrNotFound
		}
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Handlers) PostSCIMToken(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[teamParam](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	token, err := h.SSO.RotateSCIMToken(c.Request().Context(), req.TeamID)
	if errors.Is(err, ssosvc.ErrNotConfigured) {
		return echo.NewHTTPError(http.StatusBadRequest, "Save the SSO configuration first.")
	}
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.JSON(http.StatusCreated, map[string]string{"token": token, "scimBaseUrl": h.scimBaseURL()})
}

// ---- Sign-in ----

type PostDiscoverRequest struct {
	Email string `json:"email" validate:"required,email,max=320"`
}

func (h *Handlers) PostDiscover(c hs.BaseContext) error {
	req, err := helpers.Bind[PostDiscoverRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	available, required := h.SSO.Discover(c.Request().Context(), req.Email)
	return c.JSON(http.StatusOK, map[string]bool{"available": available, "required": required})
}

func (h *Handlers) fail(c echo.Context, code string) error {
	target := h.Config.FailureURL
	if target == "" {
		target = "/login"
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return c.Redirect(http.StatusTemporaryRedirect, target+sep+"error="+url.QueryEscape(code))
}

func (h *Handlers) PostStart(c hs.BaseContext) error {
	email := strings.TrimSpace(c.FormValue("email"))
	authURL, err := h.SSO.Start(c.Request().Context(), email)
	if err != nil {
		if !errors.Is(err, ssosvc.ErrNoRoute) {
			c.Log.WithError(err).Warn("failed to start sso")
		}
		return h.fail(c, "sso_unavailable")
	}
	return c.Redirect(http.StatusFound, authURL)
}

func (h *Handlers) GetCallback(c hs.BaseContext) error {
	if e := c.QueryParam("error"); e != "" {
		c.Log.WithField("idp_error", e).Info("identity provider returned an error")
		return h.fail(c, "sso_denied")
	}
	u, err := h.SSO.Callback(c.Request().Context(), c.QueryParam("state"), c.QueryParam("code"))
	if err != nil {
		c.Log.WithError(err).Warn("sso callback rejected")
		return h.fail(c, "sso_failed")
	}
	access, refresh, err := h.AuthenticationService.Generate(c.Request().Context(), u)
	if err != nil {
		return h.fail(c, "sso_failed")
	}
	_ = h.CookieService.SetAccessToken(c, access)
	_ = h.CookieService.SetRefreshToken(c, refresh)
	if teamID, ok := h.SSO.TeamForEmail(c.Request().Context(), u.Email); ok {
		_ = h.CookieService.SetActiveTeamID(c, teamID)
	}
	c.Log.WithField("user_id", u.ID).Info("user authenticated with sso")
	target := h.Config.SuccessURL
	if target == "" {
		target = "/"
	}
	return c.Redirect(http.StatusTemporaryRedirect, target)
}
