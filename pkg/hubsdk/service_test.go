package hubsdk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequireInternalFailsClosedWithoutKey(t *testing.T) {
	e := echo.New()
	h := NewClient("http://hub", "").RequireInternal()(func(c echo.Context) error { return c.NoContent(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/v1/internal/usage", nil)
	req.Header.Set("Authorization", "Bearer ")
	err := h(e.NewContext(req, httptest.NewRecorder()))
	assert.Equal(t, echo.ErrUnauthorized, err)
}

func TestRequireInternalAcceptsKey(t *testing.T) {
	e := echo.New()
	h := NewClient("http://hub", "secret").RequireInternal()(func(c echo.Context) error { return c.NoContent(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/v1/internal/usage", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	require.NoError(t, h(e.NewContext(req, rec)))
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestResolveTeamIDFromInternalHeaders(t *testing.T) {
	c := NewClient("http://hub", "secret")
	for header, value := range map[string]string{
		"X-Opsway-Team-Id":   "42",
		"X-Opsway-Tenant-ID": "team_42",
		"X-Opsway-Tenant":    "team_42",
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set(header, value)
		id, err := c.ResolveTeamID(req)
		require.NoError(t, err, header)
		assert.Equal(t, uint(42), id, header)
	}
}

func TestResolveTeamIDIgnoresTeamHeaderWithoutInternalKey(t *testing.T) {
	c := NewClient("http://hub", "secret")
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	req.Header.Set("X-Opsway-Team-Id", "42")
	_, err := c.ResolveTeamID(req)
	assert.Error(t, err)
}

func TestResolveTeamIDRejectsZeroTeam(t *testing.T) {
	c := NewClient("http://hub", "secret")
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-Opsway-Team-Id", "0")
	_, err := c.ResolveTeamID(req)
	assert.Error(t, err)
}

func TestRateLimiter(t *testing.T) {
	l := NewRateLimiter()
	ok, _ := l.Allow(1, 2)
	assert.True(t, ok)
	ok, _ = l.Allow(1, 2)
	assert.True(t, ok)
	ok, retry := l.Allow(1, 2)
	assert.False(t, ok)
	assert.GreaterOrEqual(t, retry, 1)
	ok, _ = l.Allow(2, 2)
	assert.True(t, ok, "limits are per tenant")
}

func TestParseTenantID(t *testing.T) {
	id, err := ParseTenantID("team_7")
	require.NoError(t, err)
	assert.Equal(t, uint(7), id)
	id, err = ParseTenantID(" 9 ")
	require.NoError(t, err)
	assert.Equal(t, uint(9), id)
	_, err = ParseTenantID("team_x")
	assert.Error(t, err)
}

func callMCP(t *testing.T, h echo.HandlerFunc, body string, headers map[string]string) (int, map[string]any) {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	require.NoError(t, h(e.NewContext(req, rec)))
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	return rec.Code, out
}

func TestMCPHandler(t *testing.T) {
	c := NewClient("http://hub", "secret")
	h := c.MCPHandler(MCPServer{
		Name:  "opsway-test",
		Tools: func() []MCPTool { return []MCPTool{{Name: "test.echo"}} },
		Call: func(_ context.Context, teamID uint, tool string, args map[string]any) (any, error) {
			if tool != "test.echo" {
				return nil, ErrUnknownTool
			}
			return map[string]any{"team": teamID, "msg": StringArg(args, "msg")}, nil
		},
	})
	auth := map[string]string{"Authorization": "Bearer secret", "X-Opsway-Team-Id": "3"}

	_, out := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil)
	assert.Equal(t, "opsway-test", out["result"].(map[string]any)["serverInfo"].(map[string]any)["name"])

	_, out = callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil)
	assert.Len(t, out["result"].(map[string]any)["tools"], 1)

	code, _ := callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"test.echo"}}`, nil)
	assert.Equal(t, http.StatusUnauthorized, code)

	_, out = callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"test.echo","arguments":{"msg":" hi "}}}`, auth)
	text := out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	assert.JSONEq(t, `{"team":3,"msg":"hi"}`, text)

	_, out = callMCP(t, h, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope"}}`, auth)
	assert.EqualValues(t, -32601, out["error"].(map[string]any)["code"])
}
