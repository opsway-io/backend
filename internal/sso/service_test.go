package sso

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	_ "github.com/opsway-io/backend/internal/connectors/postgres" // GORM serializers used by entities
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/user"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	testcontainersredis "github.com/testcontainers/testcontainers-go/modules/redis"
	"github.com/testcontainers/testcontainers-go/wait"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// ---- DB-backed fakes for user.Service / team.Service ----

type dbUsers struct{ db *gorm.DB }

func (u dbUsers) Create(ctx context.Context, x *entities.User) error { return u.db.Create(x).Error }
func (u dbUsers) Update(ctx context.Context, x *entities.User) error { return u.db.Save(x).Error }
func (u dbUsers) GetUserByID(ctx context.Context, id uint) (*entities.User, error) {
	var x entities.User
	if err := u.db.First(&x, id).Error; err != nil {
		return nil, user.ErrNotFound
	}
	return &x, nil
}
func (u dbUsers) GetUserAndTeamsByEmailAddress(ctx context.Context, email string) (*entities.User, error) {
	var x entities.User
	if err := u.db.Where("email = ?", email).First(&x).Error; err != nil {
		return nil, user.ErrNotFound
	}
	return &x, nil
}

type dbMembers struct{ db *gorm.DB }

func (m dbMembers) AddUser(ctx context.Context, teamID, userID uint, role entities.TeamRole) error {
	return m.db.Save(&entities.TeamUser{TeamID: teamID, UserID: userID, Role: role}).Error
}
func (m dbMembers) RemoveUser(ctx context.Context, teamID, userID uint) error {
	return m.db.Where("team_id = ? AND user_id = ?", teamID, userID).Delete(&entities.TeamUser{}).Error
}
func (m dbMembers) GetUserRole(ctx context.Context, teamID, userID uint) (*entities.TeamRole, error) {
	var tu entities.TeamUser
	if err := m.db.Where("team_id = ? AND user_id = ?", teamID, userID).First(&tu).Error; err != nil {
		return nil, err
	}
	return &tu.Role, nil
}

// ---- Fake OIDC identity provider ----

type fakeIdP struct {
	srv      *httptest.Server
	key      *rsa.PrivateKey
	mu       sync.Mutex
	email    string
	verified *bool
	nonce    string // overrides the nonce from the authorize request when set
	codes    map[string]authReq
}

type authReq struct{ nonce, challenge string }

func newFakeIdP(t *testing.T) *fakeIdP {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	f := &fakeIdP{key: k, codes: map[string]authReq{}}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &k.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		clientID, secret, basic := r.BasicAuth()
		if basic {
			clientID, _ = url.QueryUnescape(clientID)
			secret, _ = url.QueryUnescape(secret)
		} else {
			clientID, secret = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		f.mu.Lock()
		req, ok := f.codes[r.Form.Get("code")]
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != req.challenge || clientID != "client-1" || secret != "s3cret" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		f.mu.Lock()
		delete(f.codes, r.Form.Get("code")) // codes are single use
		f.mu.Unlock()
		nonce := req.nonce
		if f.nonce != "" {
			nonce = f.nonce
		}
		claims := map[string]interface{}{
			"iss": f.srv.URL, "sub": "idp-user", "aud": "client-1", "nonce": nonce,
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
			"email": f.email, "name": "Grace Hopper",
		}
		if f.verified != nil {
			claims["email_verified"] = *f.verified
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: k, KeyID: "k1"}}, nil)
		idt, _ := jwt.Signed(signer).Claims(claims).Serialize()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"access_token": "at", "token_type": "Bearer", "id_token": idt, "expires_in": 3600})
	})
	t.Cleanup(f.srv.Close)
	return f
}

// authorize plays the browser + IdP login: returns state and code for authURL.
func (f *fakeIdP) authorize(t *testing.T, authURL string) (state, code string) {
	u, err := url.Parse(authURL)
	require.NoError(t, err)
	q := u.Query()
	require.Equal(t, "S256", q.Get("code_challenge_method"))
	require.NotEmpty(t, q.Get("nonce"))
	code = "code-" + randomHex(4)
	f.mu.Lock()
	f.codes[code] = authReq{nonce: q.Get("nonce"), challenge: q.Get("code_challenge")}
	f.mu.Unlock()
	return q.Get("state"), code
}

func TestSSOIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	pg, err := postgres.Run(ctx, "postgres:16-alpine",
		postgres.WithDatabase("opsway"), postgres.WithUsername("user"), postgres.WithPassword("password"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	require.NoError(t, err)
	defer func() { _ = pg.Terminate(ctx) }()
	dsn, _ := pg.ConnectionString(ctx, "sslmode=disable")
	db, err := gorm.Open(gormpostgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.Team{}, &entities.TeamUser{},
		&entities.TeamSSOConfig{}, &entities.SSODomain{}, &entities.SCIMInactiveUser{}))

	rc, err := testcontainersredis.Run(ctx, "redis:7-alpine")
	require.NoError(t, err)
	defer func() { _ = rc.Terminate(ctx) }()
	conn, _ := rc.ConnectionString(ctx)
	ropts, _ := redisclient.ParseURL(conn)
	rdb := redisclient.NewClient(ropts)

	svc, err := NewService(db, rdb, dbUsers{db}, dbMembers{db}, Config{CallbackURL: "https://api.opsway.test/v1/auth/sso/callback"}, "secret")
	require.NoError(t, err)
	idp := newFakeIdP(t)
	svc.httpClient = idp.srv.Client()
	svc.validateIssuer = func(string) error { return nil }
	txt := map[string][]string{}
	svc.lookupTXT = func(ctx context.Context, name string) ([]string, error) {
		if v, ok := txt[name]; ok {
			return v, nil
		}
		return nil, errors.New("no such host")
	}

	teamA := entities.Team{Name: "acme"}
	teamB := entities.Team{Name: "rival"}
	require.NoError(t, db.Create(&teamA).Error)
	require.NoError(t, db.Create(&teamB).Error)
	owner := entities.User{Name: "Owner", Email: "owner@acme.io"}
	require.NoError(t, db.Create(&owner).Error)
	require.NoError(t, dbMembers{db}.AddUser(ctx, teamA.ID, owner.ID, entities.TeamRoleOwner))

	t.Run("domain verification", func(t *testing.T) {
		_, err := svc.AddDomain(ctx, teamA.ID, "not a domain")
		assert.ErrorIs(t, err, ErrInvalidDomain)
		d, err := svc.AddDomain(ctx, teamA.ID, "ACME.io.")
		require.NoError(t, err)
		assert.Equal(t, "acme.io", d.Domain)
		_, err = svc.VerifyDomain(ctx, teamA.ID, "acme.io")
		assert.ErrorIs(t, err, ErrVerification)

		// The rival claims the same domain but cannot verify it once acme has.
		dB, err := svc.AddDomain(ctx, teamB.ID, "acme.io")
		require.NoError(t, err)
		name, value := TXTRecord(d)
		txt[name] = []string{"unrelated", value}
		_, err = svc.VerifyDomain(ctx, teamA.ID, "acme.io")
		require.NoError(t, err)
		nameB, valueB := TXTRecord(dB)
		txt[nameB] = append(txt[nameB], valueB)
		_, err = svc.VerifyDomain(ctx, teamB.ID, "acme.io")
		assert.ErrorIs(t, err, ErrDomainTaken)
		_, err = svc.AddDomain(ctx, teamB.ID, "acme.io")
		assert.ErrorIs(t, err, ErrDomainTaken, "once verified elsewhere, a domain cannot be claimed")
		_, err = svc.AddDomain(ctx, teamA.ID, "acme.io")
		assert.NoError(t, err, "re-adding its own domain is idempotent")
	})

	t.Run("config", func(t *testing.T) {
		_, err := svc.SaveConfig(ctx, teamA.ID, ConfigInput{Issuer: idp.srv.URL, ClientID: "client-1", Enabled: true})
		assert.ErrorIs(t, err, ErrInvalidConfig, "enabling needs a client secret")
		_, err = svc.SaveConfig(ctx, teamA.ID, ConfigInput{Issuer: idp.srv.URL, ClientID: "client-1", ClientSecret: "s3cret", Enabled: true, DefaultRole: entities.TeamRoleOwner})
		assert.ErrorIs(t, err, ErrInvalidConfig, "OWNER is not a valid default role")
		c, err := svc.SaveConfig(ctx, teamA.ID, ConfigInput{Issuer: idp.srv.URL + "/", ClientID: "client-1", ClientSecret: "s3cret", Enabled: true})
		require.NoError(t, err)
		assert.Equal(t, idp.srv.URL, c.Issuer)
		assert.NotContains(t, c.ClientSecretSealed, "s3cret")
		assert.Equal(t, entities.TeamRoleMember, c.DefaultRole)
		// An empty secret keeps the stored one.
		c2, err := svc.SaveConfig(ctx, teamA.ID, ConfigInput{Issuer: idp.srv.URL, ClientID: "client-1", Enabled: true})
		require.NoError(t, err)
		assert.Equal(t, c.ClientSecretSealed, c2.ClientSecretSealed)
	})

	signIn := func(email string) (*entities.User, error) {
		authURL, err := svc.Start(ctx, email)
		if err != nil {
			return nil, err
		}
		state, code := idp.authorize(t, authURL)
		return svc.Callback(ctx, state, code)
	}

	t.Run("sign-in with JIT provisioning", func(t *testing.T) {
		available, required := svc.Discover(ctx, "grace@acme.io")
		assert.True(t, available)
		assert.False(t, required)
		available, _ = svc.Discover(ctx, "grace@gmail.com")
		assert.False(t, available)
		_, err := svc.Start(ctx, "grace@gmail.com")
		assert.ErrorIs(t, err, ErrNoRoute)

		idp.email = "Grace@ACME.io"
		u, err := signIn("grace@acme.io")
		require.NoError(t, err)
		assert.Equal(t, "grace@acme.io", u.Email)
		assert.Equal(t, "Grace Hopper", u.Name)
		role, err := dbMembers{db}.GetUserRole(ctx, teamA.ID, u.ID)
		require.NoError(t, err)
		assert.Equal(t, entities.TeamRoleMember, *role)

		// Signing in again reuses the account.
		u2, err := signIn("grace@acme.io")
		require.NoError(t, err)
		assert.Equal(t, u.ID, u2.ID)
	})

	t.Run("rejected responses", func(t *testing.T) {
		// Replayed state.
		authURL, err := svc.Start(ctx, "grace@acme.io")
		require.NoError(t, err)
		state, code := idp.authorize(t, authURL)
		_, err = svc.Callback(ctx, state, code)
		require.NoError(t, err)
		_, err = svc.Callback(ctx, state, code)
		assert.ErrorIs(t, err, ErrState)

		// The IdP asserts an email outside the team's verified domains.
		idp.email = "mallory@evil.io"
		_, err = signIn("grace@acme.io")
		assert.ErrorIs(t, err, ErrIdentity)

		// Unverified email.
		idp.email = "grace@acme.io"
		f := false
		idp.verified = &f
		_, err = signIn("grace@acme.io")
		assert.ErrorIs(t, err, ErrIdentity)
		idp.verified = nil

		// Wrong nonce (token minted for another login).
		idp.nonce = "other"
		_, err = signIn("grace@acme.io")
		assert.ErrorIs(t, err, ErrIdentity)
		idp.nonce = ""
	})

	t.Run("enforcement with owner break-glass", func(t *testing.T) {
		grace, _ := dbUsers{db}.GetUserAndTeamsByEmailAddress(ctx, "grace@acme.io")
		outsider := &entities.User{ID: 9999, Email: "someone@gmail.com"}
		assert.NoError(t, svc.CheckLogin(ctx, grace), "not enforced yet")
		_, err := svc.SaveConfig(ctx, teamA.ID, ConfigInput{Issuer: idp.srv.URL, ClientID: "client-1", Enabled: true, Enforced: true})
		require.NoError(t, err)
		_, required := svc.Discover(ctx, "grace@acme.io")
		assert.True(t, required)
		assert.ErrorIs(t, svc.CheckLogin(ctx, grace), ErrSSORequired)
		assert.NoError(t, svc.CheckLogin(ctx, &owner), "team owners keep password sign-in")
		assert.NoError(t, svc.CheckLogin(ctx, outsider))
	})

	t.Run("SCIM", func(t *testing.T) {
		_, err := svc.TeamForSCIMToken(ctx, "opsway_scim_nope")
		assert.ErrorIs(t, err, ErrInvalidSCIMToken)
		token, err := svc.RotateSCIMToken(ctx, teamA.ID)
		require.NoError(t, err)
		team, err := svc.TeamForSCIMToken(ctx, token)
		require.NoError(t, err)
		assert.Equal(t, teamA.ID, team)
		token2, _ := svc.RotateSCIMToken(ctx, teamA.ID)
		_, err = svc.TeamForSCIMToken(ctx, token)
		assert.ErrorIs(t, err, ErrInvalidSCIMToken, "rotation revokes the old token")
		_, err = svc.TeamForSCIMToken(ctx, token2)
		assert.NoError(t, err)

		_, err = svc.SCIMCreate(ctx, teamA.ID, SCIMUserInput{UserName: "x@gmail.com"})
		assert.ErrorIs(t, err, ErrSCIMInvalid, "only verified domains")
		alan, err := svc.SCIMCreate(ctx, teamA.ID, SCIMUserInput{UserName: "alan@acme.io", GivenName: "Alan", FamilyName: "Turing"})
		require.NoError(t, err)
		assert.True(t, alan.Active)
		assert.Equal(t, "Alan", alan.GivenName)
		_, err = svc.SCIMCreate(ctx, teamA.ID, SCIMUserInput{UserName: "alan@acme.io"})
		assert.ErrorIs(t, err, ErrSCIMConflict)

		list, total, err := svc.SCIMList(ctx, teamA.ID, "ALAN@acme.io", 0, 10)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
		assert.Equal(t, alan.ID, list[0].ID)
		_, total, _ = svc.SCIMList(ctx, teamA.ID, "", 0, 10)
		assert.EqualValues(t, 3, total) // owner, grace, alan
		_, err = svc.SCIMGet(ctx, teamB.ID, alan.ID)
		assert.ErrorIs(t, err, ErrSCIMNotFound, "other teams cannot see the user")

		// Deactivate: membership removed, still visible as inactive.
		off, on := false, true
		u, err := svc.SCIMUpdate(ctx, teamA.ID, alan.ID, SCIMUserInput{Active: &off})
		require.NoError(t, err)
		assert.False(t, u.Active)
		_, err = dbMembers{db}.GetUserRole(ctx, teamA.ID, alan.ID)
		assert.Error(t, err)
		got, err := svc.SCIMGet(ctx, teamA.ID, alan.ID)
		require.NoError(t, err)
		assert.False(t, got.Active)

		// A deprovisioned user cannot get back in through the IdP.
		idp.email = "alan@acme.io"
		_, err = signIn("alan@acme.io")
		assert.ErrorIs(t, err, ErrIdentity)

		// Reactivate, rename.
		u, err = svc.SCIMUpdate(ctx, teamA.ID, alan.ID, SCIMUserInput{Active: &on, GivenName: "Alan M.", FamilyName: "Turing"})
		require.NoError(t, err)
		assert.True(t, u.Active)
		got, _ = svc.SCIMGet(ctx, teamA.ID, alan.ID)
		assert.Equal(t, "Alan", got.GivenName) // first word of "Alan M. Turing"
		_, err = signIn("alan@acme.io")
		assert.NoError(t, err)

		// The last owner cannot be deprovisioned; others can be deleted.
		assert.ErrorIs(t, svc.SCIMDelete(ctx, teamA.ID, owner.ID), ErrSCIMInvalid)
		require.NoError(t, svc.SCIMDelete(ctx, teamA.ID, alan.ID))
		_, err = svc.SCIMGet(ctx, teamA.ID, alan.ID)
		assert.ErrorIs(t, err, ErrSCIMNotFound)
		var still int64
		db.Model(&entities.User{}).Where("id = ?", alan.ID).Count(&still)
		assert.EqualValues(t, 1, still, "the account itself is kept")
	})
}
