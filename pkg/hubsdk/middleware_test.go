package hubsdk

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyScopeAndRoleEnforcement(t *testing.T) {
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/internal/validate-api-key", r.URL.Path)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body["apiKey"] {
		case "opsway_readonly_key":
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{
				Valid:  true,
				TeamID: 42,
				Tenant: "team_42",
				Scopes: []string{"read"},
				Entitlements: map[string]EntitlementClaim{
					"monitoring": {Enabled: true, Tier: "PRO"},
				},
			})
		case "opsway_admin_key":
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{
				Valid:  true,
				TeamID: 42,
				Tenant: "team_42",
				Scopes: []string{"admin"},
				Entitlements: map[string]EntitlementClaim{
					"monitoring": {Enabled: true, Tier: "PRO"},
				},
			})
		case "opsway_disabled_product":
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{
				Valid:  true,
				TeamID: 42,
				Tenant: "team_42",
				Scopes: []string{"all"},
				Entitlements: map[string]EntitlementClaim{
					"monitoring": {Enabled: false, Tier: "FREE"},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{Valid: false})
		}
	}))
	defer hubSrv.Close()

	client := NewClient(hubSrv.URL, "secret-internal-key")

	e := echo.New()
	g := e.Group("/v1/teams/:teamId", client.AuthMiddleware(), RequireProduct("monitoring"))
	g.GET("/read", func(c echo.Context) error { return c.String(http.StatusOK, "ok") }, RequireScope("read"))
	g.POST("/write", func(c echo.Context) error { return c.String(http.StatusOK, "written") }, RequireRole("ADMIN"))

	// Read-only API key can read, CANNOT write, CANNOT access another team
	req := httptest.NewRequest(http.MethodGet, "/v1/teams/42/read", nil)
	req.Header.Set("Authorization", "Bearer opsway_readonly_key")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	req = httptest.NewRequest(http.MethodPost, "/v1/teams/42/write", nil)
	req.Header.Set("Authorization", "Bearer opsway_readonly_key")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	req = httptest.NewRequest(http.MethodGet, "/v1/teams/99/read", nil)
	req.Header.Set("Authorization", "Bearer opsway_readonly_key")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Admin API key can write
	req = httptest.NewRequest(http.MethodPost, "/v1/teams/42/write", nil)
	req.Header.Set("Authorization", "Bearer opsway_admin_key")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)

	// Disabled product entitlement returns 403 PRODUCT_DISABLED
	req = httptest.NewRequest(http.MethodGet, "/v1/teams/42/read", nil)
	req.Header.Set("Authorization", "Bearer opsway_disabled_product")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "PRODUCT_DISABLED")
}

func TestIdentityHasProductAccessFailClosed(t *testing.T) {
	var nilID *Identity
	assert.False(t, nilID.HasProductAccess("managed_agent"))

	emptyEnt := &Identity{AuthMethod: "jwt", TeamID: 5}
	assert.False(t, emptyEnt.HasProductAccess("managed_agent"))

	otherProduct := &Identity{
		AuthMethod: "jwt",
		TeamID:     5,
		Entitlements: map[string]EntitlementClaim{
			"monitoring": {Enabled: true, Tier: "PRO"},
		},
	}
	assert.False(t, otherProduct.HasProductAccess("managed_agent"))

	disabled := &Identity{
		AuthMethod: "jwt",
		TeamID:     5,
		Entitlements: map[string]EntitlementClaim{
			"managed_agent": {Enabled: false, Tier: "FREE"},
		},
	}
	assert.False(t, disabled.HasProductAccess("managed_agent"))

	enabled := &Identity{
		AuthMethod: "jwt",
		TeamID:     5,
		Entitlements: map[string]EntitlementClaim{
			"managed_agent": {Enabled: true, Tier: "PRO"},
		},
	}
	assert.True(t, enabled.HasProductAccess("managed_agent"))

	owner := &Identity{AuthMethod: "jwt", TeamID: 5, IsPlatformOwner: true}
	assert.True(t, owner.HasProductAccess("managed_agent"))

	internal := &Identity{AuthMethod: "internal", TeamID: 5}
	assert.True(t, internal.HasProductAccess("managed_agent"))
}

func TestInvalidateTenantEvictsAPIKeyAndQuotaCaches(t *testing.T) {
	var validateCalls atomic.Int32
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/internal/validate-api-key":
			validateCalls.Add(1)
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{
				Valid:  true,
				TeamID: 7,
				Tenant: "team_7",
				Scopes: []string{"all"},
			})
		case "/v1/internal/quota-state":
			_ = json.NewEncoder(w).Encode(QuotaStateResponse{
				TeamID:  7,
				Tenant:  "team_7",
				Product: "monitoring",
				State:   "NORMAL",
			})
		}
	}))
	defer hubSrv.Close()

	client := NewClient(hubSrv.URL, "internal-secret")

	_, err := client.ValidateAPIKey(context.Background(), "opsway_team7_key")
	require.NoError(t, err)
	_, err = client.GetQuotaState(context.Background(), "team_7", "monitoring")
	require.NoError(t, err)
	assert.Equal(t, int32(1), validateCalls.Load())

	// Cached hit
	_, err = client.ValidateAPIKey(context.Background(), "opsway_team7_key")
	require.NoError(t, err)
	assert.Equal(t, int32(1), validateCalls.Load())

	// Invalidate tenant must evict BOTH quotaCache and apiKeyCache
	client.InvalidateTenant("team_7")
	client.mu.RLock()
	assert.Empty(t, client.quotaCache)
	assert.Empty(t, client.apiKeyCache)
	client.mu.RUnlock()

	_, err = client.ValidateAPIKey(context.Background(), "opsway_team7_key")
	require.NoError(t, err)
	assert.Equal(t, int32(2), validateCalls.Load())
}

func TestJWKSVerifierCooldownAndIssuerAudience(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	nB64 := base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes())
	eB64 := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privKey.PublicKey.E)).Bytes())

	var fetches atomic.Int32
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		_ = json.NewEncoder(w).Encode(jwksDocument{
			Keys: []jwkEntry{{
				Kty: "RSA",
				Use: "sig",
				Alg: "RS256",
				Kid: "key-1",
				N:   nB64,
				E:   eB64,
			}},
		})
	}))
	defer jwksSrv.Close()

	verifier := NewJWKSVerifier(jwksSrv.URL)
	verifier.refreshCooldown = 30 * time.Second

	// Burst of 10 concurrent unknown-kid requests must trigger at most 1 JWKS fetch.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, kErr := verifier.getPublicKey(context.Background(), "unknown-kid-dos")
			assert.Error(t, kErr)
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), fetches.Load(), "unknown-kid burst must coalesce and respect cooldown")

	// Sign a valid JWT with issuer & audience
	signToken := func(iss, aud string) string {
		claims := &ProductSessionClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				Issuer:    iss,
				Audience:  jwt.ClaimStrings{aud},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(5 * time.Minute)),
			},
			Type:     "product_session",
			UserID:   10,
			TeamID:   42,
			TenantID: "team_42",
			Role:     "ADMIN",
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		tok.Header["kid"] = "key-1"
		signed, signErr := tok.SignedString(privKey)
		require.NoError(t, signErr)
		return signed
	}

	verifier.SetExpectedIssuer("https://api.opsway.eu")
	verifier.SetExpectedAudience("opsway-products")

	goodClaims, err := verifier.Verify(context.Background(), signToken("https://api.opsway.eu", "opsway-products"))
	require.NoError(t, err)
	assert.Equal(t, uint(42), goodClaims.TeamID)

	_, err = verifier.Verify(context.Background(), signToken("https://evil.example", "opsway-products"))
	assert.Error(t, err, "wrong issuer must fail verification")

	_, err = verifier.Verify(context.Background(), signToken("https://api.opsway.eu", "wrong-aud"))
	assert.Error(t, err, "wrong audience must fail verification")
}

func TestEmitAgentEvent(t *testing.T) {
	var gotAuth string
	var gotPayload AgentEventPayload
	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/internal/agent-events", r.URL.Path)
		gotAuth = r.Header.Get("Authorization")
		require.NoError(t, json.NewDecoder(r.Body).Decode(&gotPayload))
		w.WriteHeader(http.StatusCreated)
	}))
	defer hubSrv.Close()

	client := NewClient(hubSrv.URL, "hub-secret")
	incID := uint(55)
	err := client.EmitAgentEvent(context.Background(), AgentEventPayload{
		TeamID:      9,
		Product:     "monitoring",
		TriggerType: "monitoring.target_down",
		ServiceName: "checkout-api",
		Title:       "Target Down",
		Summary:     "HTTP 503",
		IncidentID:  &incID,
	})
	require.NoError(t, err)
	assert.Equal(t, "Bearer hub-secret", gotAuth)
	assert.Equal(t, uint(9), gotPayload.TeamID)
	assert.Equal(t, "monitoring.target_down", gotPayload.TriggerType)
	require.NotNil(t, gotPayload.IncidentID)
	assert.Equal(t, uint(55), *gotPayload.IncidentID)
}
