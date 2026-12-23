// Package sso implements per-team OIDC single sign-on with DNS-verified
// email domains, optional enforcement, and SCIM 2.0 user provisioning.
package sso

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/netutil"
	"github.com/opsway-io/backend/internal/user"
	"github.com/redis/go-redis/v9"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

var (
	ErrNotConfigured    = errors.New("sso: not configured for this team")
	ErrNoRoute          = errors.New("sso: no single sign-on for this email domain")
	ErrInvalidDomain    = errors.New("sso: invalid domain")
	ErrDomainTaken      = errors.New("sso: domain is verified by another team")
	ErrDomainNotFound   = errors.New("sso: domain not found")
	ErrVerification     = errors.New("sso: TXT record not found")
	ErrState            = errors.New("sso: sign-in expired or invalid")
	ErrIdentity         = errors.New("sso: identity provider response rejected")
	ErrInvalidConfig    = errors.New("sso: invalid configuration")
	ErrSSORequired      = errors.New("sso: this account must sign in with single sign-on")
	ErrInvalidSCIMToken = errors.New("sso: invalid SCIM token")
)

const (
	stateTTL       = 10 * time.Minute
	txtPrefix      = "opsway-verification="
	scimTokenBytes = 32
)

var domainRe = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// Users is the part of user.Service SSO needs.
type Users interface {
	Create(ctx context.Context, user *entities.User) error
	Update(ctx context.Context, user *entities.User) error
	GetUserByID(ctx context.Context, id uint) (*entities.User, error)
	GetUserAndTeamsByEmailAddress(ctx context.Context, email string) (*entities.User, error)
}

// Members is the part of team.Service SSO needs.
type Members interface {
	AddUser(ctx context.Context, teamID, userID uint, role entities.TeamRole) error
	RemoveUser(ctx context.Context, teamID, userID uint) error
	GetUserRole(ctx context.Context, teamID, userID uint) (*entities.TeamRole, error)
}

type Config struct {
	// CallbackURL is this API's /v1/auth/sso/callback, registered at each IdP.
	CallbackURL string `mapstructure:"callback_url"`
}

// ConfigInput is what a team admin sets. An empty ClientSecret keeps the
// stored one.
type ConfigInput struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	Enabled      bool
	Enforced     bool
	DefaultRole  entities.TeamRole
}

type Service struct {
	db      *gorm.DB
	redis   *redis.Client
	users   Users
	members Members
	cfg     Config
	aead    cipher.AEAD

	// Overridable in tests.
	lookupTXT      func(ctx context.Context, name string) ([]string, error)
	httpClient     *http.Client
	validateIssuer func(string) error
	now            func() time.Time
}

func NewService(db *gorm.DB, redisClient *redis.Client, users Users, members Members, cfg Config, secret string) (*Service, error) {
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("sso: authentication secret is not configured")
	}
	key := sha256.Sum256([]byte("opsway-sso-v1:" + secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Service{
		db: db, redis: redisClient, users: users, members: members, cfg: cfg, aead: aead,
		lookupTXT:      net.DefaultResolver.LookupTXT,
		httpClient:     netutil.NewSSRFSafeClient(10 * time.Second),
		validateIssuer: func(u string) error { return netutil.ValidateWebhookURL(u, true) },
		now:            time.Now,
	}, nil
}

func (s *Service) seal(plain string) (string, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s *Service) open(sealed string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return "", errors.New("sso: sealed secret unreadable")
	}
	n := s.aead.NonceSize()
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], nil)
	return string(plain), err
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func emailDomain(email string) string {
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(email[at+1:]))
}

// ---- Configuration ----

func (s *Service) GetConfig(ctx context.Context, teamID uint) (*entities.TeamSSOConfig, error) {
	var c entities.TeamSSOConfig
	if err := s.db.WithContext(ctx).Where("team_id = ?", teamID).First(&c).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotConfigured
		}
		return nil, err
	}
	return &c, nil
}

func (s *Service) SaveConfig(ctx context.Context, teamID uint, in ConfigInput) (*entities.TeamSSOConfig, error) {
	in.Issuer = strings.TrimRight(strings.TrimSpace(in.Issuer), "/")
	in.ClientID = strings.TrimSpace(in.ClientID)
	if err := s.validateIssuer(in.Issuer); err != nil || in.ClientID == "" {
		return nil, fmt.Errorf("%w: issuer must be a public https URL and client ID is required", ErrInvalidConfig)
	}
	switch in.DefaultRole {
	case "":
		in.DefaultRole = entities.TeamRoleMember
	case entities.TeamRoleMember, entities.TeamRoleAdmin:
	default:
		return nil, fmt.Errorf("%w: default role must be MEMBER or ADMIN", ErrInvalidConfig)
	}

	c, err := s.GetConfig(ctx, teamID)
	if errors.Is(err, ErrNotConfigured) {
		c = &entities.TeamSSOConfig{TeamID: teamID}
	} else if err != nil {
		return nil, err
	}
	if in.ClientSecret != "" {
		sealed, err := s.seal(in.ClientSecret)
		if err != nil {
			return nil, err
		}
		c.ClientSecretSealed = sealed
	}
	if in.Enabled && c.ClientSecretSealed == "" {
		return nil, fmt.Errorf("%w: client secret is required", ErrInvalidConfig)
	}
	if in.Enabled && c.Issuer != in.Issuer {
		// Check discovery before turning sign-in on.
		if _, err := oidc.NewProvider(oidc.ClientContext(ctx, s.httpClient), in.Issuer); err != nil {
			return nil, fmt.Errorf("%w: OIDC discovery failed for %s: %v", ErrInvalidConfig, in.Issuer, err)
		}
	}
	c.Issuer, c.ClientID, c.Enabled, c.Enforced, c.DefaultRole = in.Issuer, in.ClientID, in.Enabled, in.Enforced, in.DefaultRole
	if err := s.db.WithContext(ctx).Save(c).Error; err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Service) DeleteConfig(ctx context.Context, teamID uint) error {
	return s.db.WithContext(ctx).Where("team_id = ?", teamID).Delete(&entities.TeamSSOConfig{}).Error
}

// ---- Domains ----

func (s *Service) ListDomains(ctx context.Context, teamID uint) ([]entities.SSODomain, error) {
	var out []entities.SSODomain
	err := s.db.WithContext(ctx).Where("team_id = ?", teamID).Order("domain").Find(&out).Error
	return out, err
}

// AddDomain claims a domain and returns the TXT record value that verifies it.
func (s *Service) AddDomain(ctx context.Context, teamID uint, domain string) (*entities.SSODomain, error) {
	domain = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if !domainRe.MatchString(domain) {
		return nil, ErrInvalidDomain
	}
	var taken int64
	s.db.WithContext(ctx).Model(&entities.SSODomain{}).Where("verified_domain = ? AND team_id <> ?", domain, teamID).Count(&taken)
	if taken > 0 {
		return nil, ErrDomainTaken
	}
	d := entities.SSODomain{TeamID: teamID, Domain: domain, Token: randomHex(16)}
	err := s.db.WithContext(ctx).Where(entities.SSODomain{TeamID: teamID, Domain: domain}).FirstOrCreate(&d).Error
	return &d, err
}

func (s *Service) DeleteDomain(ctx context.Context, teamID uint, domain string) error {
	res := s.db.WithContext(ctx).Where("team_id = ? AND domain = ?", teamID, strings.ToLower(domain)).Delete(&entities.SSODomain{})
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrDomainNotFound
	}
	return res.Error
}

// TXTRecord is what the team publishes at _opsway-verification.<domain>.
func TXTRecord(d *entities.SSODomain) (name, value string) {
	return "_opsway-verification." + d.Domain, txtPrefix + d.Token
}

func (s *Service) VerifyDomain(ctx context.Context, teamID uint, domain string) (*entities.SSODomain, error) {
	var d entities.SSODomain
	if err := s.db.WithContext(ctx).Where("team_id = ? AND domain = ?", teamID, strings.ToLower(domain)).First(&d).Error; err != nil {
		return nil, ErrDomainNotFound
	}
	if d.VerifiedAt != nil {
		return &d, nil
	}
	name, want := TXTRecord(&d)
	records, err := s.lookupTXT(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVerification, err)
	}
	found := false
	for _, r := range records {
		if strings.TrimSpace(r) == want {
			found = true
		}
	}
	if !found {
		return nil, ErrVerification
	}
	now := s.now().UTC()
	d.VerifiedAt, d.VerifiedDomain = &now, &d.Domain
	if err := s.db.WithContext(ctx).Save(&d).Error; err != nil {
		return nil, ErrDomainTaken // unique index on verified_domain
	}
	return &d, nil
}

// route finds the team whose verified domain matches email and has SSO on.
func (s *Service) route(ctx context.Context, email string) (*entities.TeamSSOConfig, error) {
	domain := emailDomain(email)
	if domain == "" {
		return nil, ErrNoRoute
	}
	var d entities.SSODomain
	if err := s.db.WithContext(ctx).Where("verified_domain = ?", domain).First(&d).Error; err != nil {
		return nil, ErrNoRoute
	}
	c, err := s.GetConfig(ctx, d.TeamID)
	if err != nil || !c.Enabled {
		return nil, ErrNoRoute
	}
	return c, nil
}

// Discover reports whether email signs in with SSO and whether it must.
func (s *Service) Discover(ctx context.Context, email string) (available, required bool) {
	c, err := s.route(ctx, email)
	if err != nil {
		return false, false
	}
	return true, c.Enforced
}

// CheckLogin returns ErrSSORequired when u must use SSO: its email is in an
// enforcing team's verified domain and u is not that team's owner.
func (s *Service) CheckLogin(ctx context.Context, u *entities.User) error {
	c, err := s.route(ctx, u.Email)
	if err != nil || !c.Enforced {
		return nil
	}
	if role, err := s.members.GetUserRole(ctx, c.TeamID, u.ID); err == nil && role != nil && *role == entities.TeamRoleOwner {
		return nil
	}
	return ErrSSORequired
}

// ---- OIDC sign-in ----

type pendingLogin struct {
	TeamID   uint   `json:"teamId"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
}

func (s *Service) oauthConfig(ctx context.Context, c *entities.TeamSSOConfig) (*oauth2.Config, *oidc.Provider, error) {
	secret, err := s.open(c.ClientSecretSealed)
	if err != nil {
		return nil, nil, err
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, s.httpClient), c.Issuer)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: discovery: %v", ErrIdentity, err)
	}
	return &oauth2.Config{
		ClientID:     c.ClientID,
		ClientSecret: secret,
		RedirectURL:  s.cfg.CallbackURL,
		Endpoint:     provider.Endpoint(),
		Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
	}, provider, nil
}

// Start returns the IdP authorization URL for email's team.
func (s *Service) Start(ctx context.Context, email string) (string, error) {
	c, err := s.route(ctx, email)
	if err != nil {
		return "", err
	}
	oc, _, err := s.oauthConfig(ctx, c)
	if err != nil {
		return "", err
	}
	state, nonce, verifier := randomHex(24), randomHex(16), oauth2.GenerateVerifier()
	b, _ := json.Marshal(pendingLogin{TeamID: c.TeamID, Nonce: nonce, Verifier: verifier})
	if err := s.redis.Set(ctx, "sso:state:"+state, b, stateTTL).Err(); err != nil {
		return "", err
	}
	return oc.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("login_hint", email)), nil
}

// Callback completes sign-in and returns the (possibly just created) user,
// who is a member of the SSO team afterwards.
func (s *Service) Callback(ctx context.Context, state, code string) (*entities.User, error) {
	raw, err := s.redis.GetDel(ctx, "sso:state:"+state).Bytes()
	if err != nil {
		return nil, ErrState
	}
	var p pendingLogin
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, ErrState
	}
	c, err := s.GetConfig(ctx, p.TeamID)
	if err != nil || !c.Enabled {
		return nil, ErrNotConfigured
	}
	oc, provider, err := s.oauthConfig(ctx, c)
	if err != nil {
		return nil, err
	}
	hctx := oidc.ClientContext(ctx, s.httpClient)
	tok, err := oc.Exchange(hctx, code, oauth2.VerifierOption(p.Verifier))
	if err != nil {
		return nil, fmt.Errorf("%w: code exchange: %v", ErrIdentity, err)
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		return nil, fmt.Errorf("%w: no id_token", ErrIdentity)
	}
	idt, err := provider.Verifier(&oidc.Config{ClientID: c.ClientID}).Verify(hctx, rawID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentity, err)
	}
	if idt.Nonce != p.Nonce {
		return nil, fmt.Errorf("%w: nonce mismatch", ErrIdentity)
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
		Name          string `json:"name"`
	}
	if err := idt.Claims(&claims); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIdentity, err)
	}
	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if email == "" || (claims.EmailVerified != nil && !*claims.EmailVerified) {
		return nil, fmt.Errorf("%w: a verified email claim is required", ErrIdentity)
	}
	// The IdP may only sign in users of the team's verified domains.
	if routed, err := s.route(ctx, email); err != nil || routed.TeamID != c.TeamID {
		return nil, fmt.Errorf("%w: %s is not in a verified domain of this team", ErrIdentity, emailDomain(email))
	}
	if existing, err := s.users.GetUserAndTeamsByEmailAddress(ctx, email); err == nil && existing != nil && s.isInactive(ctx, c.TeamID, existing.ID) {
		return nil, fmt.Errorf("%w: user was deprovisioned by SCIM", ErrIdentity)
	}
	return s.provision(ctx, c, email, claims.Name)
}

// provision finds or creates the user and makes sure they are a team member.
func (s *Service) provision(ctx context.Context, c *entities.TeamSSOConfig, email, name string) (*entities.User, error) {
	u, err := s.users.GetUserAndTeamsByEmailAddress(ctx, email)
	if err != nil && !errors.Is(err, user.ErrNotFound) {
		return nil, err
	}
	if u == nil {
		if strings.TrimSpace(name) == "" {
			name = strings.SplitN(email, "@", 2)[0]
		}
		u = &entities.User{Name: name}
		u.SetEmail(email)
		if err := s.users.Create(ctx, u); err != nil {
			return nil, err
		}
	}
	if role, err := s.members.GetUserRole(ctx, c.TeamID, u.ID); err != nil || role == nil {
		if err := s.members.AddUser(ctx, c.TeamID, u.ID, c.DefaultRole); err != nil {
			return nil, err
		}
	}
	return u, nil
}

// ---- SCIM tokens ----

// RotateSCIMToken issues a new SCIM bearer token; the old one stops working.
func (s *Service) RotateSCIMToken(ctx context.Context, teamID uint) (string, error) {
	c, err := s.GetConfig(ctx, teamID)
	if err != nil {
		return "", err
	}
	token := "opsway_scim_" + randomHex(scimTokenBytes)
	c.SCIMTokenHash = hashToken(token)
	if err := s.db.WithContext(ctx).Save(c).Error; err != nil {
		return "", err
	}
	return token, nil
}

func (s *Service) TeamForSCIMToken(ctx context.Context, token string) (uint, error) {
	if !strings.HasPrefix(token, "opsway_scim_") {
		return 0, ErrInvalidSCIMToken
	}
	var c entities.TeamSSOConfig
	if err := s.db.WithContext(ctx).Where("scim_token_hash = ?", hashToken(token)).First(&c).Error; err != nil {
		return 0, ErrInvalidSCIMToken
	}
	return c.TeamID, nil
}

// TeamForEmail returns the SSO team for email's verified domain.
func (s *Service) TeamForEmail(ctx context.Context, email string) (uint, bool) {
	c, err := s.route(ctx, email)
	if err != nil {
		return 0, false
	}
	return c.TeamID, true
}
