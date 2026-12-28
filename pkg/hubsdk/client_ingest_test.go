package hubsdk

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newClientIngestTestHub(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1/internal/validate-api-key", r.URL.Path)
		var body struct {
			APIKey string `json:"apiKey"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body.APIKey {
		case "opsway_pub_calibrate":
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{
				Valid:          true,
				TeamID:         11,
				Tenant:         "team_11",
				Scopes:         []string{"client_ingest"},
				AppID:          "app.calibrate",
				AllowedOrigins: []string{"https://calibrate.app"},
				Entitlements:   map[string]EntitlementClaim{"traces": {Enabled: true, Tier: "PRO"}},
			})
		case "opsway_server_ingest":
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{
				Valid:        true,
				TeamID:       11,
				Tenant:       "team_11",
				Scopes:       []string{"ingest"},
				Entitlements: map[string]EntitlementClaim{"traces": {Enabled: true, Tier: "PRO"}},
			})
		case "opsway_read_only":
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{
				Valid:        true,
				TeamID:       11,
				Tenant:       "team_11",
				Scopes:       []string{"read"},
				Entitlements: map[string]EntitlementClaim{"traces": {Enabled: true, Tier: "PRO"}},
			})
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(ValidateAPIKeyResponse{Valid: false})
		}
	}))
}

func TestPublishableKeyRejectedOnStandardAuthAndMCP(t *testing.T) {
	hub := newClientIngestTestHub(t)
	defer hub.Close()
	client := NewClient(hub.URL, "internal-secret")

	e := echo.New()
	e.GET("/v1/teams/:teamId/traces", func(c echo.Context) error {
		return c.NoContent(http.StatusOK)
	}, client.ProductAuth())

	// Publishable key must be forbidden on ProductAuth routes
	req := httptest.NewRequest(http.MethodGet, "/v1/teams/11/traces", nil)
	req.Header.Set("Authorization", "Bearer opsway_pub_calibrate")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Publishable key must also fail ResolveTeamID (/mcp)
	mcpReq := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	mcpReq.Header.Set("Authorization", "Bearer opsway_pub_calibrate")
	_, err := client.ResolveTeamID(mcpReq)
	assert.Error(t, err)
}

func TestClientIngestMiddlewareSecurityBoundaries(t *testing.T) {
	hub := newClientIngestTestHub(t)
	defer hub.Close()
	client := NewClient(hub.URL, "internal-secret")

	e := echo.New()
	RegisterClientIngestPreflight(e, "/v1/client/events")
	e.POST("/v1/client/events", func(c echo.Context) error {
		id, ok := GetIdentity(c)
		require.True(t, ok)
		raw, err := io.ReadAll(c.Request().Body)
		if err != nil {
			return echo.NewHTTPError(http.StatusRequestEntityTooLarge, "body too large")
		}
		return c.JSON(http.StatusOK, map[string]any{
			"teamId": id.TeamID,
			"appId":  id.AppID,
			"bytes":  len(raw),
		})
	}, client.ClientIngestMiddleware(ClientIngestConfig{
		Product:        "traces",
		MaxBodyBytes:   128,
		MaxPerIPPerMin: 5,
	}))

	// 1. Disallowed browser origin rejected with 403
	reqBadOrigin := httptest.NewRequest(http.MethodPost, "/v1/client/events", strings.NewReader(`{"ok":true}`))
	reqBadOrigin.RemoteAddr = "198.51.100.10:1234"
	reqBadOrigin.Header.Set("X-Opsway-Client-Key", "opsway_pub_calibrate")
	reqBadOrigin.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, reqBadOrigin)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// 2. Allowed origin succeeds and sets CORS header + pinned appId
	reqGood := httptest.NewRequest(http.MethodPost, "/v1/client/events", strings.NewReader(`{"ok":true}`))
	reqGood.RemoteAddr = "198.51.100.11:1234"
	reqGood.Header.Set("X-Opsway-Client-Key", "opsway_pub_calibrate")
	reqGood.Header.Set("Origin", "https://calibrate.app")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, reqGood)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "https://calibrate.app", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, rec.Body.String(), `"appId":"app.calibrate"`)

	// 3. Native mobile request (no Origin) using ?key= beacon fallback succeeds
	reqMobile := httptest.NewRequest(http.MethodPost, "/v1/client/events?key=opsway_pub_calibrate", strings.NewReader(`{"ok":true}`))
	reqMobile.RemoteAddr = "198.51.100.12:1234"
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, reqMobile)
	assert.Equal(t, http.StatusOK, rec.Code)

	// 4. Read-only key rejected with 403
	reqRead := httptest.NewRequest(http.MethodPost, "/v1/client/events", strings.NewReader(`{"ok":true}`))
	reqRead.RemoteAddr = "198.51.100.13:1234"
	reqRead.Header.Set("Authorization", "Bearer opsway_read_only")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, reqRead)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// 5. Payload larger than MaxBodyBytes rejected with 413
	reqBig := httptest.NewRequest(http.MethodPost, "/v1/client/events", strings.NewReader(strings.Repeat("a", 200)))
	reqBig.RemoteAddr = "198.51.100.14:1234"
	reqBig.Header.Set("X-Opsway-Client-Key", "opsway_pub_calibrate")
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, reqBig)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)

	// 6. Per-IP rate limit enforced with 429 + Retry-After
	for i := 0; i < 6; i++ {
		r := httptest.NewRequest(http.MethodPost, "/v1/client/events", strings.NewReader(`{}`))
		r.RemoteAddr = "198.51.100.99:1234"
		r.Header.Set("X-Opsway-Client-Key", "opsway_pub_calibrate")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if i < 5 {
			assert.Equal(t, http.StatusOK, w.Code)
		} else {
			assert.Equal(t, http.StatusTooManyRequests, w.Code)
			assert.NotEmpty(t, w.Header().Get("Retry-After"))
		}
	}
}
