package hubsdk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
)

// MCPProtocolVersion is the MCP revision product servers advertise.
const MCPProtocolVersion = "2024-11-05"

// ErrUnknownTool is returned by an MCPServer.Call for a tool it does not serve.
var ErrUnknownTool = errors.New("unknown tool")

// MCPTool is one entry of tools/list.
type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// MCPServer is a product's native JSON-RPC 2.0 MCP server, federated behind
// Hub /v1/mcp.
type MCPServer struct {
	Name    string
	Version string
	Tools   func() []MCPTool
	// Call runs a tool for an authenticated team. The result is JSON-encoded
	// into a single text content block.
	Call func(ctx context.Context, teamID uint, tool string, args map[string]any) (any, error)
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func mcpError(c echo.Context, status int, id any, code int, msg string) error {
	return c.JSON(status, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}

// MCPHandler serves POST /mcp for srv. Callers authenticate with any
// credential ResolveTeamID accepts.
func (c *Client) MCPHandler(srv MCPServer) echo.HandlerFunc {
	version := srv.Version
	if version == "" {
		version = "1.0.0"
	}
	return func(ctx echo.Context) error {
		var req mcpRequest
		if err := ctx.Bind(&req); err != nil {
			return mcpError(ctx, http.StatusBadRequest, nil, -32700, "invalid JSON-RPC request")
		}
		switch req.Method {
		case "initialize":
			return ctx.JSON(http.StatusOK, map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{
					"protocolVersion": MCPProtocolVersion,
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": srv.Name, "version": version},
				},
			})
		case "tools/list":
			tools := []MCPTool{}
			if srv.Tools != nil {
				tools = srv.Tools()
			}
			return ctx.JSON(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": tools}})
		case "tools/call":
			teamID, err := c.ResolveTeamID(ctx.Request())
			if err != nil || teamID == 0 {
				return mcpError(ctx, http.StatusUnauthorized, req.ID, -32001, "unauthorized")
			}
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return mcpError(ctx, http.StatusOK, req.ID, -32602, "invalid params")
			}
			if params.Arguments == nil {
				params.Arguments = map[string]any{}
			}
			res, err := srv.Call(ctx.Request().Context(), teamID, params.Name, params.Arguments)
			if errors.Is(err, ErrUnknownTool) {
				return mcpError(ctx, http.StatusOK, req.ID, -32601, "unknown tool: "+params.Name)
			}
			if err != nil {
				return mcpError(ctx, http.StatusOK, req.ID, -32000, err.Error())
			}
			raw, _ := json.Marshal(res)
			return ctx.JSON(http.StatusOK, map[string]any{
				"jsonrpc": "2.0", "id": req.ID,
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}},
			})
		default:
			return mcpError(ctx, http.StatusOK, req.ID, -32601, "method not found: "+req.Method)
		}
	}
}

// StringArg returns args[key] as a trimmed string ("" when absent or not a string).
func StringArg(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// IntArg returns args[key] as an int, accepting JSON numbers and numeric strings.
func IntArg(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		var n int
		_ = json.Unmarshal([]byte(v), &n)
		return n
	}
	return 0
}

// FirstNonEmpty returns the first non-empty value.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
