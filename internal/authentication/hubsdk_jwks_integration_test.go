package authentication_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/pkg/hubsdk"
)

func TestJWKSVerificationAndEchoMiddleware(t *testing.T) {
	authSvc := auth.NewService(auth.Config{
		Issuer:           "https://api.opsway.eu",
		ExpiresIn:        time.Hour,
		RefreshExpiresIn: 24 * time.Hour,
	}, nil)

	ctx := context.Background()
	jwksDoc, err := authSvc.GetJWKS(ctx)
	if err != nil {
		t.Fatalf("GetJWKS failed: %v", err)
	}

	tokenStr, _, err := authSvc.GenerateProductSessionToken(ctx, auth.ProductSessionClaims{
		UserID:   42,
		TeamID:   7,
		TenantID: "team_7",
		Role:     "ADMIN",
		Plan:     "PRO",
		Entitlements: map[string]auth.ProductEntitlementClaim{
			"monitoring": {Enabled: true, Tier: "PRO"},
			"pantomath":  {Enabled: false, Tier: "FREE"},
		},
	})
	if err != nil {
		t.Fatalf("GenerateProductSessionToken failed: %v", err)
	}

	hubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDoc)
		case "/v1/internal/validate-api-key":
			_ = json.NewEncoder(w).Encode(hubsdk.ValidateAPIKeyResponse{
				Valid:  true,
				TeamID: 7,
				Tenant: "team_7",
				Scopes: []string{"all"},
				Entitlements: map[string]hubsdk.EntitlementClaim{
					"monitoring": {Enabled: true, Tier: "PRO"},
				},
			})
		case "/v1/internal/quota-state":
			_ = json.NewEncoder(w).Encode(hubsdk.QuotaStateResponse{
				TeamID:  7,
				Tenant:  "team_7",
				Product: "monitoring",
				State:   "NORMAL",
				Limits:  map[string]interface{}{"monitors": 50},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hubSrv.Close()

	sdk := hubsdk.NewClient(hubSrv.URL, "test_internal_key")

	// 1. Verify RS256 JWT via Echo middleware + hubsdk.RequireProduct
	e := echo.New()
	e.GET("/v1/teams/:teamId/monitors", func(c echo.Context) error {
		id, ok := hubsdk.GetIdentity(c)
		if !ok || id.TeamID != 7 || (id.AuthMethod == "jwt" && id.UserID != 42) {
			return echo.ErrUnauthorized
		}
		return c.JSON(http.StatusOK, map[string]interface{}{"teamId": id.TeamID})
	}, sdk.AuthMiddleware(), hubsdk.RequireProduct("monitoring"), hubsdk.RequireRole("ADMIN"))

	req := httptest.NewRequest(http.MethodGet, "/v1/teams/7/monitors", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid RS256 JWT, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Cross-tenant isolation check (team 7 token requesting team 99 -> 403)
	reqCross := httptest.NewRequest(http.MethodGet, "/v1/teams/99/monitors", nil)
	reqCross.Header.Set("Authorization", "Bearer "+tokenStr)
	recCross := httptest.NewRecorder()
	e.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-tenant request, got %d", recCross.Code)
	}

	// 3. Disabled product check (pantomath disabled -> 403)
	e.GET("/v1/teams/:teamId/pantomath", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	}, sdk.AuthMiddleware(), hubsdk.RequireProduct("pantomath"))
	reqDisabled := httptest.NewRequest(http.MethodGet, "/v1/teams/7/pantomath", nil)
	reqDisabled.Header.Set("Authorization", "Bearer "+tokenStr)
	recDisabled := httptest.NewRecorder()
	e.ServeHTTP(recDisabled, reqDisabled)
	if recDisabled.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disabled product, got %d", recDisabled.Code)
	}

	// 4. Scoped API key check (opsway_...)
	reqKey := httptest.NewRequest(http.MethodGet, "/v1/teams/7/monitors", nil)
	reqKey.Header.Set("Authorization", "Bearer opsway_test_key_123456")
	recKey := httptest.NewRecorder()
	e.ServeHTTP(recKey, reqKey)
	if recKey.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid API key, got %d: %s", recKey.Code, recKey.Body.String())
	}

	// 5. Quota state check
	qs, err := sdk.GetQuotaState(ctx, "team_7", "monitoring")
	if err != nil || qs.State != "NORMAL" || qs.TeamID != 7 {
		t.Fatalf("GetQuotaState failed: qs=%+v err=%v", qs, err)
	}
}
