package dataplane

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&entities.TeamDataPlane{}))
	return db
}

func TestBroker_RoundTripAndConcurrentRequests(t *testing.T) {
	db := setupTestDB(t)
	svc := NewService(db, nil)

	cfgRes, err := svc.Configure(context.Background(), 7, entities.ProductLogSearch, ConfigureInput{
		Mode:        entities.DataPlaneModeBYOCTunnel,
		DisplayName: "EU Prod Cluster",
		Region:      "eu-central-1",
	})
	require.NoError(t, err)
	require.NotEmpty(t, cfgRes.RelayToken)
	require.True(t, strings.HasPrefix(cfgRes.RelayToken, RelayTokenPrefix))
	require.Equal(t, entities.DataPlaneModeBYOCTunnel, cfgRes.DataPlane.Mode)
	require.False(t, cfgRes.DataPlane.Connected)

	// Verify token authentication
	rec, err := svc.AuthenticateRelayToken(context.Background(), cfgRes.RelayToken)
	require.NoError(t, err)
	require.Equal(t, uint(7), rec.TeamID)
	require.Equal(t, entities.ProductLogSearch, rec.Product)

	// Start a test WebSocket server simulating /v1/relay/connect
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		svc.ServeTunnel(7, entities.ProductLogSearch, conn, HelloFrame{
			AgentVersion: "0.1.0-test",
			Region:       "eu-central-1",
		})
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	require.NoError(t, err)
	defer clientConn.Close()

	// Send hello frame from simulated customer relay agent
	require.NoError(t, clientConn.WriteJSON(Envelope{
		Type: FrameTypeHello,
		Hello: &HelloFrame{
			AgentVersion: "0.2.0-agent",
			UpstreamURL:  "http://127.0.0.1:8080",
			Region:       "eu-central-1",
		},
	}))

	// Simulated customer relay agent loop
	var writeMu sync.Mutex
	doneAgent := make(chan struct{})
	go func() {
		defer close(doneAgent)
		for {
			_, payload, err := clientConn.ReadMessage()
			if err != nil {
				return
			}
			var env Envelope
			if err := json.Unmarshal(payload, &env); err != nil {
				continue
			}
			if env.Type == FrameTypeHTTPRequest && env.HTTPRequest != nil {
				req := env.HTTPRequest
				go func(r *HTTPRequestFrame) {
					decodedReq, _ := base64.StdEncoding.DecodeString(r.BodyBase64)
					respBody, _ := json.Marshal(map[string]interface{}{
						"echoPath":   r.Path,
						"echoQuery":  r.Query,
						"echoMethod": r.Method,
						"echoTenant": r.Headers["X-Opsway-Tenant-ID"],
						"echoBody":   string(decodedReq),
						"hasCookie":  len(r.Headers["Cookie"]) > 0,
					})
					respEnv := Envelope{
						Type: FrameTypeHTTPResponse,
						HTTPResponse: &HTTPResponseFrame{
							ID:         r.ID,
							Status:     http.StatusOK,
							Headers:    map[string][]string{"Content-Type": {"application/json"}},
							BodyBase64: base64.StdEncoding.EncodeToString(respBody),
						},
					}
					writeMu.Lock()
					_ = clientConn.WriteJSON(respEnv)
					writeMu.Unlock()
				}(req)
			}
		}
	}()

	// Wait until session is registered and hello processed
	require.Eventually(t, func() bool {
		v, err := svc.GetForTeamProduct(context.Background(), 7, entities.ProductLogSearch)
		return err == nil && v.Connected && v.AgentVersion == "0.2.0-agent"
	}, 2*time.Second, 20*time.Millisecond)

	// Send 5 concurrent proxied HTTP requests over the single tunnel
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			hdrs := http.Header{
				"Content-Type": {"application/json"},
				"Cookie":       {"secret_session=should_not_leak"},
			}
			resp, err := svc.ProxyHTTP(
				context.Background(),
				7,
				entities.ProductLogSearch,
				http.MethodPost,
				"/v1/query",
				"limit=10",
				hdrs,
				[]byte(`{"query":"level='ERROR'"}`),
			)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.Status)

			var parsed map[string]interface{}
			require.NoError(t, json.Unmarshal(resp.Body, &parsed))
			require.Equal(t, "/v1/query", parsed["echoPath"])
			require.Equal(t, "limit=10", parsed["echoQuery"])
			require.Equal(t, "POST", parsed["echoMethod"])
			require.Equal(t, false, parsed["hasCookie"])
			require.Equal(t, `{"query":"level='ERROR'"}`, parsed["echoBody"])
		}(i)
	}
	wg.Wait()

	// Rotate token -> kicks existing tunnel and invalidates old token
	rotated, err := svc.RotateToken(context.Background(), 7, entities.ProductLogSearch)
	require.NoError(t, err)
	require.NotEqual(t, cfgRes.RelayToken, rotated.RelayToken)

	_, err = svc.AuthenticateRelayToken(context.Background(), cfgRes.RelayToken)
	require.Error(t, err)

	_, err = svc.AuthenticateRelayToken(context.Background(), rotated.RelayToken)
	require.NoError(t, err)

	// Tunnel should now be disconnected
	_, err = svc.ProxyHTTP(context.Background(), 7, entities.ProductLogSearch, http.MethodGet, "/v1/services", "", nil, nil)
	require.ErrorIs(t, err, ErrTunnelNotConnected)
}
