package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/pkg/hubsdk"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const ProtocolVersion = "2024-11-05"

type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      interface{}     `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type JSONRPCResponse struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      interface{}   `json:"id,omitempty"`
	Result  interface{}   `json:"result,omitempty"`
	Error   *JSONRPCError `json:"error,omitempty"`
}

type JSONRPCError struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

type Tool struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	InputSchema interface{} `json:"inputSchema"`
}

type ToolCallParams struct {
	Name      string                 `json:"name"`
	Arguments map[string]interface{} `json:"arguments"`
}

type ContentItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type ToolCallResult struct {
	Content []ContentItem `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type GatewayConfig struct {
	// Products locates each product's /mcp server and internal key.
	Products *products.Registry
	// PantomathEnabled hides Agent Context tools when it is switched off.
	PantomathEnabled bool
}

type DataPlaneRouter interface {
	IsBYOCEnabled(ctx context.Context, teamID uint, product entities.ProductSlug) (bool, error)
	ProxyHTTP(ctx context.Context, teamID uint, product entities.ProductSlug, method, path, rawQuery string, headers http.Header, body []byte) (*dataplane.ProxiedResponse, error)
}

// TokenMinter mints a short-lived team-scoped RS256 product-session JWT for outbound BYOC requests.
type TokenMinter func(ctx context.Context, teamID uint) (string, error)

type Gateway interface {
	HandleJSONRPC(ctx context.Context, teamID uint, req JSONRPCRequest) *JSONRPCResponse
	CallTool(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error)
	ListTools(ctx context.Context, teamID uint) []Tool
	SetDataPlaneRouter(router DataPlaneRouter)
	SetTokenMinter(minter TokenMinter)
}

type cachedUpstreamTools struct {
	tools     []Tool
	fetchedAt time.Time
}

type gatewayImpl struct {
	cfg             GatewayConfig
	db              *gorm.DB
	dataPlaneRouter DataPlaneRouter
	tokenMinter     TokenMinter
	logger          *logrus.Entry
	httpClient      *http.Client
	toolCacheMu     sync.RWMutex
	toolCache       map[string]cachedUpstreamTools
}

func NewGateway(cfg GatewayConfig, db *gorm.DB, logger *logrus.Entry) Gateway {
	if logger == nil {
		logger = logrus.NewEntry(logrus.New())
	}
	return &gatewayImpl{
		cfg:        cfg,
		db:         db,
		logger:     logger.WithField("component", "mcp_gateway"),
		httpClient: &http.Client{Timeout: 120 * time.Second},
	}
}

func (g *gatewayImpl) SetDataPlaneRouter(router DataPlaneRouter) {
	g.dataPlaneRouter = router
}

func (g *gatewayImpl) SetTokenMinter(minter TokenMinter) {
	g.tokenMinter = minter
}

func (g *gatewayImpl) isProductEnabled(ctx context.Context, teamID uint, product string) bool {
	if g.db == nil {
		return true
	}
	var ent entities.TeamEntitlement
	err := g.db.WithContext(ctx).
		Where("team_id = ? AND product = ?", teamID, product).
		First(&ent).Error
	if err != nil {
		// Default to enabled for free tier if not explicitly disabled
		return true
	}
	return ent.Enabled
}

func (g *gatewayImpl) productAvailable(ctx context.Context, teamID uint, p hubsdk.Product) bool {
	if p.Slug == string(entities.ProductPantomath) && !g.cfg.PantomathEnabled {
		return false
	}
	return g.isProductEnabled(ctx, teamID, p.Slug)
}

// ListTools federates the tools of every deployed product the team has
// enabled, discovered from each product's own /mcp server.
func (g *gatewayImpl) ListTools(ctx context.Context, teamID uint) []Tool {
	tools := []Tool{}
	seen := map[string]struct{}{}
	for _, p := range g.cfg.Products.Deployed() {
		if !g.productAvailable(ctx, teamID, p) {
			continue
		}
		ep, _ := g.cfg.Products.Endpoint(p.Slug)
		discovered := g.fetchUpstreamToolsCached(ctx, teamID, p, ep)
		if len(discovered) == 0 {
			discovered = fallbackTools[p.Slug]
		}
		for _, t := range discovered {
			if _, dup := seen[t.Name]; dup {
				continue
			}
			seen[t.Name] = struct{}{}
			tools = append(tools, t)
		}
	}
	return tools
}

func (g *gatewayImpl) fetchUpstreamToolsCached(ctx context.Context, teamID uint, p hubsdk.Product, ep products.Endpoint) []Tool {
	g.toolCacheMu.RLock()
	if entry, ok := g.toolCache[p.Slug]; ok && time.Since(entry.fetchedAt) < 60*time.Second {
		g.toolCacheMu.RUnlock()
		return entry.tools
	}
	g.toolCacheMu.RUnlock()

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	bodyBytes, _ := json.Marshal(JSONRPCRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"})
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, ep.URL+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil
	}
	setUpstreamHeaders(req, ep, teamID)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil
	}
	var parsed struct {
		Result struct {
			Tools []Tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(firstJSONRPCPayload(raw), &parsed); err != nil {
		return nil
	}
	out := make([]Tool, 0, len(parsed.Result.Tools))
	for _, t := range parsed.Result.Tools {
		if t.Name == "" {
			continue
		}
		t.Name = p.FederatedToolName(t.Name)
		out = append(out, t)
	}

	g.toolCacheMu.Lock()
	if g.toolCache == nil {
		g.toolCache = make(map[string]cachedUpstreamTools)
	}
	g.toolCache[p.Slug] = cachedUpstreamTools{tools: out, fetchedAt: time.Now()}
	g.toolCacheMu.Unlock()
	return out
}

// firstJSONRPCPayload unwraps a Streamable HTTP SSE frame
// ("event: message\ndata: {...}") into its JSON payload.
func firstJSONRPCPayload(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return trimmed
	}
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if payload, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			return bytes.TrimSpace(payload)
		}
	}
	return trimmed
}

func setUpstreamHeaders(req *http.Request, ep products.Endpoint, teamID uint) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if ep.InternalKey != "" {
		req.Header.Set("Authorization", "Bearer "+ep.InternalKey)
	}
	if teamID > 0 {
		req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
		req.Header.Set("X-Opsway-Team-Id", fmt.Sprintf("%d", teamID))
	}
}

func (g *gatewayImpl) CallTool(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	p, ok := hubsdk.ProductForTool(toolName)
	if !ok {
		return textResult(map[string]interface{}{"error": fmt.Sprintf("unknown tool: %s", toolName)}, true), nil
	}
	if !g.productAvailable(ctx, teamID, p) {
		return textResult(map[string]interface{}{
			"error": fmt.Sprintf("product %s is disabled for this team", p.Slug),
		}, true), nil
	}
	upstream := p.UpstreamToolName(toolName)
	if p.Slug == string(entities.ProductPantomath) {
		args = pantomathArgs(args, teamID)
	}

	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductSlug(p.Slug), upstream, args); handled {
		return res, err
	}

	ep, ok := g.cfg.Products.Endpoint(p.Slug)
	if !ok {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("%s upstream URL is not configured", p.Slug),
			"tool":    toolName,
			"product": p.Slug,
		}, true), nil
	}
	return g.callProductMCP(ctx, teamID, p, ep, upstream, args), nil
}

// pantomathArgs pins Agent Context calls to the calling tenant and
// normalizes product slugs to Milvus collection names.
func pantomathArgs(args map[string]interface{}, teamID uint) map[string]interface{} {
	out := make(map[string]interface{}, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	if prod, ok := out["product"].(string); ok && prod != "" {
		out["product"] = strings.ReplaceAll(strings.TrimSpace(prod), "-", "_")
	}
	out["tenant"] = fmt.Sprintf("team_%d", teamID)
	return out
}

func (g *gatewayImpl) callProductMCP(ctx context.Context, teamID uint, p hubsdk.Product, ep products.Endpoint, upstream string, args map[string]interface{}) *ToolCallResult {
	fail := func(msg string) *ToolCallResult {
		return textResult(map[string]interface{}{"error": msg, "tool": upstream, "product": p.Slug}, true)
	}
	bodyBytes, _ := json.Marshal(JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "tools/call",
		Params:  mustMarshal(ToolCallParams{Name: upstream, Arguments: args}),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return fail(err.Error())
	}
	setUpstreamHeaders(req, ep, teamID)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		g.logger.WithError(err).WithField("tool", upstream).Warn("product MCP request failed")
		return fail(fmt.Sprintf("%s MCP upstream unreachable: %v", p.Slug, err))
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		g.logger.WithFields(logrus.Fields{"tool": upstream, "status": resp.StatusCode}).Warn("product MCP returned non-200 status")
		return fail(fmt.Sprintf("%s MCP returned HTTP %d", p.Slug, resp.StatusCode))
	}
	result, err := parseMCPToolResponse(respBytes)
	if err != nil {
		return fail(err.Error())
	}
	return result
}

func (g *gatewayImpl) tryBYOCMCP(
	ctx context.Context,
	teamID uint,
	product entities.ProductSlug,
	upstreamTool string,
	args map[string]interface{},
) (*ToolCallResult, bool, error) {
	if g.dataPlaneRouter == nil {
		return nil, false, nil
	}
	enabled, err := g.dataPlaneRouter.IsBYOCEnabled(ctx, teamID, product)
	if err != nil || !enabled {
		return nil, false, nil
	}

	rpcReq := JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "tools/call",
		Params: mustMarshal(ToolCallParams{
			Name:      upstreamTool,
			Arguments: args,
		}),
	}
	bodyBytes, err := json.Marshal(rpcReq)
	if err != nil {
		return nil, true, err
	}

	hdrs := http.Header{
		"Content-Type":       {"application/json"},
		"Accept":             {"application/json, text/event-stream"},
		"X-Opsway-Tenant-ID": {fmt.Sprintf("team_%d", teamID)},
	}
	// Never forward Opsway internal shared secrets (LogSearchAgentKey / MonitoringAPIKey)
	// over customer BYOC tunnels; authenticate with a short-lived team-scoped RS256 JWT.
	if g.tokenMinter != nil {
		jwtToken, mintErr := g.tokenMinter(ctx, teamID)
		if mintErr != nil {
			return textResult(map[string]interface{}{
				"error":   "byoc_auth_error",
				"product": product,
				"message": fmt.Sprintf("Failed to mint team-scoped session token for BYOC data plane: %v", mintErr),
			}, true), true, nil
		}
		if trimmed := strings.TrimSpace(jwtToken); trimmed != "" {
			hdrs.Set("Authorization", "Bearer "+trimmed)
		}
	}

	resp, err := g.dataPlaneRouter.ProxyHTTP(ctx, teamID, product, http.MethodPost, "/mcp", "", hdrs, bodyBytes)
	if err != nil {
		return textResult(map[string]interface{}{
			"error":   "byoc_tunnel_offline",
			"product": product,
			"message": fmt.Sprintf("BYOC data plane for %s is configured but unreachable (%v). Ensure opsway-relay is connected.", product, err),
		}, true), true, nil
	}
	if resp.Status != http.StatusOK {
		return textResult(map[string]interface{}{
			"error":   "byoc_upstream_error",
			"product": product,
			"status":  resp.Status,
			"body":    string(resp.Body),
		}, true), true, nil
	}
	result, parseErr := parseMCPToolResponse(resp.Body)
	if parseErr != nil {
		return textResult(map[string]interface{}{
			"error":   "byoc_invalid_mcp_response",
			"product": product,
			"message": parseErr.Error(),
		}, true), true, nil
	}
	return result, true, nil
}

func parseMCPToolResponse(respBytes []byte) (*ToolCallResult, error) {
	trimmed := bytes.TrimSpace(respBytes)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty MCP response")
	}

	var decodePayload = func(payload []byte) (*ToolCallResult, bool) {
		var rpcResp struct {
			Result *ToolCallResult `json:"result"`
			Error  *JSONRPCError   `json:"error"`
		}
		if err := json.Unmarshal(payload, &rpcResp); err == nil {
			if rpcResp.Result != nil && len(rpcResp.Result.Content) > 0 {
				return rpcResp.Result, true
			}
			if rpcResp.Error != nil {
				return textResult(map[string]interface{}{"error": rpcResp.Error.Message}, true), true
			}
		}
		return nil, false
	}

	if trimmed[0] == '{' {
		if res, ok := decodePayload(trimmed); ok {
			return res, nil
		}
	}

	// FastMCP Streamable HTTP returns SSE frames ("event: message\ndata: {...}\n\n").
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(payload) == 0 || payload[0] != '{' {
			continue
		}
		if res, ok := decodePayload(payload); ok {
			return res, nil
		}
	}

	return nil, fmt.Errorf("no JSON-RPC tool result found in MCP response")
}

func (g *gatewayImpl) HandleJSONRPC(ctx context.Context, teamID uint, req JSONRPCRequest) *JSONRPCResponse {
	switch req.Method {
	case "initialize":
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]interface{}{
					"tools":     map[string]interface{}{"listChanged": false},
					"resources": map[string]interface{}{"listChanged": false},
					"prompts":   map[string]interface{}{"listChanged": false},
				},
				"serverInfo": map[string]interface{}{
					"name":    "opsway-unified-mcp-gateway",
					"version": "1.0.0",
				},
			},
		}

	case "ping":
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]interface{}{},
		}

	case "tools/list":
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]interface{}{
				"tools": g.ListTools(ctx, teamID),
			},
		}

	case "tools/call":
		var params ToolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error: &JSONRPCError{
					Code:    -32602,
					Message: fmt.Sprintf("Invalid params: %v", err),
				},
			}
		}
		res, err := g.CallTool(ctx, teamID, params.Name, params.Arguments)
		if err != nil {
			return &JSONRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error: &JSONRPCError{
					Code:    -32603,
					Message: err.Error(),
				},
			}
		}
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}

	default:
		return &JSONRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    -32601,
				Message: fmt.Sprintf("Method not found: %s", req.Method),
			},
		}
	}
}

func textResult(data interface{}, isErr bool) *ToolCallResult {
	b, _ := json.MarshalIndent(data, "", "  ")
	return &ToolCallResult{
		Content: []ContentItem{
			{
				Type: "text",
				Text: string(b),
			},
		},
		IsError: isErr,
	}
}

func mustMarshal(v interface{}) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
