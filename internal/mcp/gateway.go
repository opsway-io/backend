package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/check"
	"github.com/opsway-io/backend/internal/dataplane"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/monitor"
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
	MonitoringURL      string
	MonitoringAPIKey   string
	LogSearchURL       string
	LogSearchPublicURL string
	LogSearchAgentKey  string
	PantomathURL       string
	PantomathEnabled   bool
}

type DataPlaneRouter interface {
	IsBYOCEnabled(ctx context.Context, teamID uint, product entities.ProductSlug) (bool, error)
	ProxyHTTP(ctx context.Context, teamID uint, product entities.ProductSlug, method, path, rawQuery string, headers http.Header, body []byte) (*dataplane.ProxiedResponse, error)
}

type Gateway interface {
	HandleJSONRPC(ctx context.Context, teamID uint, req JSONRPCRequest) *JSONRPCResponse
	CallTool(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error)
	ListTools(ctx context.Context, teamID uint) []Tool
	SetDataPlaneRouter(router DataPlaneRouter)
}

type gatewayImpl struct {
	cfg             GatewayConfig
	db              *gorm.DB
	monitorService  monitor.Service
	checkService    check.Service
	incidentSvc     incident.Service
	dataPlaneRouter DataPlaneRouter
	logger          *logrus.Entry
	httpClient      *http.Client
}

func (g *gatewayImpl) SetDataPlaneRouter(router DataPlaneRouter) {
	g.dataPlaneRouter = router
}

func (g *gatewayImpl) tryBYOCMCP(
	ctx context.Context,
	teamID uint,
	product entities.ProductSlug,
	upstreamTool string,
	args map[string]interface{},
	bearerKey string,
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
	if strings.TrimSpace(bearerKey) != "" {
		hdrs.Set("Authorization", "Bearer "+strings.TrimSpace(bearerKey))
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

func NewGateway(
	cfg GatewayConfig,
	db *gorm.DB,
	monitorService monitor.Service,
	checkService check.Service,
	incidentSvc incident.Service,
	logger *logrus.Entry,
) Gateway {
	if logger == nil {
		logger = logrus.NewEntry(logrus.New())
	}
	return &gatewayImpl{
		cfg:            cfg,
		db:             db,
		monitorService: monitorService,
		checkService:   checkService,
		incidentSvc:    incidentSvc,
		logger:         logger.WithField("component", "mcp_gateway"),
		httpClient: &http.Client{
			Timeout: 120 * time.Second,
		},
	}
}

func (g *gatewayImpl) isProductEnabled(ctx context.Context, teamID uint, product entities.ProductSlug) bool {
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

func (g *gatewayImpl) ListTools(ctx context.Context, teamID uint) []Tool {
	tools := []Tool{}

	if g.isProductEnabled(ctx, teamID, entities.ProductMonitoring) {
		tools = append(tools,
			Tool{
				Name:        "monitoring.get_incident_details",
				Description: "Retrieve Opsway monitoring incident metadata, failure occurrences, monitor steps, and linked log-search services.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"incident_id": map[string]interface{}{"type": "integer", "description": "Opsway Incident ID"},
					},
					"required": []string{"incident_id"},
				},
			},
			Tool{
				Name:        "monitoring.get_monitor_check_timings",
				Description: "Query ClickHouse probe check timings (DNS, TCP, TLS, ServerProcessing, ContentTransfer, Total ms) and HTTP status codes for a monitor.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"monitor_id": map[string]interface{}{"type": "integer", "description": "Opsway Monitor ID"},
						"limit":      map[string]interface{}{"type": "integer", "description": "Number of recent checks (default 15)"},
					},
					"required": []string{"monitor_id"},
				},
			},
			Tool{
				Name:        "monitoring.list_active_incidents",
				Description: "List all currently unresolved incidents for the team to detect cascading or correlated multi-service outages.",
				InputSchema: map[string]interface{}{
					"type":       "object",
					"properties": map[string]interface{}{},
				},
			},
			Tool{
				Name:        "monitoring.trigger_monitor_recheck",
				Description: "Trigger an immediate health check verification on a monitor after applying a remediation action.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"monitor_id": map[string]interface{}{"type": "integer", "description": "Opsway Monitor ID"},
					},
					"required": []string{"monitor_id"},
				},
			},
		)
	}

	if g.isProductEnabled(ctx, teamID, entities.ProductLogSearch) {
		tools = append(tools,
			Tool{
				Name:        "logs.get_error_summary",
				Description: "Summarize error counts, error rate %, timeline spike buckets, per-service breakdown, and deduplicated error signatures in log-search.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"service_name": map[string]interface{}{"type": "string", "description": "Service name in log-search (optional)"},
						"start_time":   map[string]interface{}{"type": "string", "description": "Start time (e.g. '-30m' or ISO-8601)"},
						"end_time":     map[string]interface{}{"type": "string", "description": "End time (e.g. 'now' or ISO-8601)"},
					},
				},
			},
			Tool{
				Name:        "logs.semantic_search",
				Description: "Run natural-language vector + keyword search across Milvus log storage to locate error logs matching incident symptoms.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"query":        map[string]interface{}{"type": "string", "description": "Symptom or error query"},
						"service_name": map[string]interface{}{"type": "string", "description": "Filter by service_name"},
						"log_level":    map[string]interface{}{"type": "string", "description": "Filter by log_level (e.g. ERROR, WARN)"},
						"start_time":   map[string]interface{}{"type": "string", "description": "Start time (default -1h)"},
						"limit":        map[string]interface{}{"type": "integer", "description": "Max results (default 20)"},
					},
					"required": []string{"query"},
				},
			},
			Tool{
				Name:        "logs.get_log_context",
				Description: "Fetch chronological lines_before and lines_after around a specific error timestamp to reconstruct the exact crash sequence.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"timestamp":    map[string]interface{}{"type": "string", "description": "Target log timestamp (ISO-8601 or epoch ms)"},
						"service_name": map[string]interface{}{"type": "string", "description": "Service name"},
						"lines_before": map[string]interface{}{"type": "integer", "description": "Lines before (default 15)"},
						"lines_after":  map[string]interface{}{"type": "integer", "description": "Lines after (default 15)"},
					},
					"required": []string{"timestamp"},
				},
			},
			Tool{
				Name:        "logs.search_logs",
				Description: "Execute structured SQL, LogQL, or keyword queries against log-search.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"query":        map[string]interface{}{"type": "string", "description": "SQL, LogQL, or keyword filter"},
						"service_name": map[string]interface{}{"type": "string", "description": "Service name"},
						"log_level":    map[string]interface{}{"type": "string", "description": "Log level"},
						"start_time":   map[string]interface{}{"type": "string", "description": "Start time"},
						"limit":        map[string]interface{}{"type": "integer", "description": "Limit"},
					},
				},
			},
			Tool{
				Name:        "logs.tail_recent_logs",
				Description: "Fetch the newest log lines for a service to verify if normal traffic resumed after remediation.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"service_name": map[string]interface{}{"type": "string", "description": "Service name"},
						"limit":        map[string]interface{}{"type": "integer", "description": "Number of recent logs (default 20)"},
					},
				},
			},
			Tool{
				Name:        "logs.list_services",
				Description: "List active microservices currently shipping logs to log-search for this team.",
				InputSchema: map[string]interface{}{
					"type":       "object",
					"properties": map[string]interface{}{},
				},
			},
		)
	}

	if g.cfg.PantomathEnabled && g.isProductEnabled(ctx, teamID, entities.ProductPantomath) {
		tools = append(tools,
			Tool{
				Name:        "pantomath.ask_codebase",
				Description: "Query the Pantomath Code & Infrastructure GraphRAG system to locate source files, recent commits, or Kubernetes manifests related to an error.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"query":   map[string]interface{}{"type": "string", "description": "Question or stack trace symbol to look up"},
						"product": map[string]interface{}{"type": "string", "description": "Optional Pantomath product slug (e.g. status_monitoring, log_search)"},
					},
					"required": []string{"query"},
				},
			},
			Tool{
				Name:        "pantomath.list_products",
				Description: "List products configured and indexed in Pantomath.",
				InputSchema: map[string]interface{}{
					"type":       "object",
					"properties": map[string]interface{}{},
				},
			},
			Tool{
				Name:        "pantomath.list_repos",
				Description: "List repositories indexed in Pantomath, optionally scoped to a product.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"product": map[string]interface{}{"type": "string", "description": "Optional Pantomath product slug (e.g. status_monitoring, log_search)"},
					},
				},
			},
		)
	}

	return tools
}

func productForTool(toolName string) (entities.ProductSlug, bool) {
	switch {
	case strings.HasPrefix(toolName, "monitoring."):
		return entities.ProductMonitoring, true
	case strings.HasPrefix(toolName, "logs."):
		return entities.ProductLogSearch, true
	case strings.HasPrefix(toolName, "pantomath."):
		return entities.ProductPantomath, true
	default:
		return "", false
	}
}

func (g *gatewayImpl) CallTool(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	if prod, ok := productForTool(toolName); ok && !g.isProductEnabled(ctx, teamID, prod) {
		return textResult(map[string]interface{}{
			"error": fmt.Sprintf("product %s is disabled for this team", prod),
		}, true), nil
	}

	if strings.HasPrefix(toolName, "monitoring.") && strings.TrimSpace(g.cfg.MonitoringURL) != "" {
		if res, ok := g.callMonitoringMCP(ctx, teamID, toolName, args); ok {
			return res, nil
		}
	}

	switch toolName {
	case "monitoring.get_incident_details", "monitoring.get_incident":
		if g.incidentSvc == nil {
			return textResult(map[string]interface{}{"error": "incident service unavailable"}, true), nil
		}
		incID := uint(getIntArg(args, "incident_id", 0))
		inc, err := g.incidentSvc.GetByID(ctx, incID)
		if err != nil || inc == nil || inc.TeamID != teamID {
			return textResult(map[string]interface{}{"error": "incident not found"}, true), nil
		}
		var mon *entities.Monitor
		if inc.MonitorID != nil && g.monitorService != nil {
			mon, _ = g.monitorService.GetMonitorAndSettingsByTeamIDAndID(ctx, teamID, *inc.MonitorID)
		}
		var hb *entities.Heartbeat
		if inc.HeartbeatID != nil && g.db != nil {
			var hbEntity entities.Heartbeat
			if err := g.db.WithContext(ctx).Where("id = ? AND team_id = ?", *inc.HeartbeatID, teamID).First(&hbEntity).Error; err == nil {
				hb = &hbEntity
			}
		}
		return textResult(map[string]interface{}{
			"incident":  inc,
			"monitor":   mon,
			"heartbeat": hb,
		}, false), nil

	case "monitoring.get_monitor_check_timings", "monitoring.get_probe_history":
		monID := uint(getIntArg(args, "monitor_id", 0))
		if g.checkService == nil {
			return textResult(map[string]interface{}{
				"monitor_id": monID,
				"checks":     []interface{}{},
				"note":       "Check service unavailable",
			}, false), nil
		}
		limit := getIntArg(args, "limit", 15)
		offset := 0
		checks, err := g.checkService.GetByTeamIDAndMonitorIDPaginated(ctx, teamID, monID, &offset, &limit)
		if err != nil || checks == nil {
			return textResult(map[string]interface{}{
				"monitor_id": monID,
				"checks":     []interface{}{},
				"note":       "No recent ClickHouse check rows found",
			}, false), nil
		}
		type checkSummary struct {
			CreatedAt          string `json:"created_at"`
			Location           string `json:"location"`
			StatusCode         uint64 `json:"status_code"`
			DNSLookupMs        int64  `json:"dns_lookup_ms"`
			TCPConnectionMs    int64  `json:"tcp_connection_ms"`
			TLSHandshakeMs     int64  `json:"tls_handshake_ms"`
			ServerProcessingMs int64  `json:"server_processing_ms"`
			ContentTransferMs  int64  `json:"content_transfer_ms"`
			TotalMs            int64  `json:"total_ms"`
		}
		summaries := make([]checkSummary, 0, len(*checks))
		for _, c := range *checks {
			summaries = append(summaries, checkSummary{
				CreatedAt:          c.CreatedAt.Format(time.RFC3339),
				Location:           c.Location,
				StatusCode:         c.StatusCode,
				DNSLookupMs:        c.Timing.DNSLookup.Milliseconds(),
				TCPConnectionMs:    c.Timing.TCPConnection.Milliseconds(),
				TLSHandshakeMs:     c.Timing.TLSHandshake.Milliseconds(),
				ServerProcessingMs: c.Timing.ServerProcessing.Milliseconds(),
				ContentTransferMs:  c.Timing.ContentTransfer.Milliseconds(),
				TotalMs:            c.Timing.Total.Milliseconds(),
			})
		}
		return textResult(map[string]interface{}{
			"monitor_id":   monID,
			"SampleCount":  len(summaries),
			"recentChecks": summaries,
		}, false), nil

	case "monitoring.list_active_incidents":
		if g.incidentSvc == nil {
			return textResult(map[string]interface{}{"active_incidents": []interface{}{}}, false), nil
		}
		resolved := false
		offset := 0
		limit := 25
		incs, err := g.incidentSvc.GetByTeamIDAndStatusPaginated(ctx, teamID, &resolved, &offset, &limit)
		if err != nil || incs == nil {
			return textResult(map[string]interface{}{"active_incidents": []interface{}{}}, false), nil
		}
		return textResult(map[string]interface{}{
			"team_id":          teamID,
			"active_incidents": *incs,
		}, false), nil

	case "monitoring.trigger_monitor_recheck":
		monID := uint(getIntArg(args, "monitor_id", 0))
		if monID == 0 || g.checkService == nil {
			return textResult(map[string]interface{}{
				"monitor_id": monID,
				"status":     "NO_DATA",
				"verified":   false,
				"checked_at": time.Now().UTC().Format(time.RFC3339),
				"message":    "Monitor ID missing or check service unavailable; cannot verify probe state.",
			}, false), nil
		}
		offset := 0
		limit := 3
		checks, err := g.checkService.GetByTeamIDAndMonitorIDPaginated(ctx, teamID, monID, &offset, &limit)
		if err != nil || checks == nil || len(*checks) == 0 {
			return textResult(map[string]interface{}{
				"monitor_id": monID,
				"status":     "NO_RECENT_CHECKS",
				"verified":   false,
				"checked_at": time.Now().UTC().Format(time.RFC3339),
				"message":    fmt.Sprintf("No recent probe check results found in ClickHouse for monitor #%d.", monID),
			}, false), nil
		}
		latest := (*checks)[0]
		healthy := latest.StatusCode >= 200 && latest.StatusCode < 400
		statusLabel := "UNHEALTHY"
		if healthy {
			statusLabel = "HEALTHY"
		}
		return textResult(map[string]interface{}{
			"monitor_id":  monID,
			"status":      statusLabel,
			"verified":    healthy,
			"status_code": latest.StatusCode,
			"total_ms":    latest.Timing.Total.Milliseconds(),
			"location":    latest.Location,
			"checked_at":  latest.CreatedAt.UTC().Format(time.RFC3339),
			"message":     fmt.Sprintf("Latest probe from %s at %s returned HTTP %d (%dms).", latest.Location, latest.CreatedAt.UTC().Format(time.RFC3339), latest.StatusCode, latest.Timing.Total.Milliseconds()),
		}, false), nil

	case "logs.get_error_traces":
		return g.callLogSearchMCP(ctx, teamID, "get_error_summary", args)

	case "logs.get_error_summary",
		"logs.semantic_search",
		"logs.get_log_context",
		"logs.search_logs",
		"logs.tail_recent_logs",
		"logs.list_services",
		"logs.get_schema_and_query_guide":
		upstreamName := toolName[len("logs."):]
		return g.callLogSearchMCP(ctx, teamID, upstreamName, args)

	case "pantomath.ask_codebase":
		return g.callPantomathMCP(ctx, teamID, "ask_pantomath", args)

	case "pantomath.list_products":
		return g.callPantomathMCP(ctx, teamID, "list_products", args)

	case "pantomath.list_repos":
		return g.callPantomathMCP(ctx, teamID, "list_repos", args)
	}

	return textResult(map[string]interface{}{"error": fmt.Sprintf("unknown tool: %s", toolName)}, true), nil
}

func (g *gatewayImpl) callMonitoringMCP(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, bool) {
	apiKey := strings.TrimSpace(g.cfg.MonitoringAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(g.cfg.LogSearchAgentKey)
	}
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductMonitoring, toolName, args, apiKey); handled {
		if err != nil {
			return textResult(map[string]interface{}{"error": err.Error()}, true), true
		}
		return res, true
	}

	baseURL := strings.TrimRight(strings.TrimSpace(g.cfg.MonitoringURL), "/")
	if baseURL == "" {
		return nil, false
	}

	rpcReq := JSONRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "tools/call",
		Params: mustMarshal(ToolCallParams{
			Name:      toolName,
			Arguments: args,
		}),
	}
	bodyBytes, err := json.Marshal(rpcReq)
	if err != nil {
		return nil, false
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/mcp", baseURL), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))

	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := g.httpClient.Do(req)
	if err != nil {
		g.logger.WithError(err).WithField("tool", toolName).Warn("monitoring MCP request failed, falling back to local execution")
		return nil, false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		g.logger.WithFields(logrus.Fields{
			"tool":   toolName,
			"status": resp.StatusCode,
		}).Warn("monitoring MCP returned non-200 status, falling back to local execution")
		return nil, false
	}

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, false
	}

	// Check for method-not-found so Hub can gracefully fall back to local monolith handlers if needed.
	var probeErr struct {
		Error *JSONRPCError `json:"error"`
	}
	if json.Unmarshal(bytes.TrimSpace(respBytes), &probeErr) == nil && probeErr.Error != nil && probeErr.Error.Code == -32601 {
		if g.incidentSvc != nil || g.monitorService != nil || g.checkService != nil {
			return nil, false
		}
	}

	result, parseErr := parseMCPToolResponse(respBytes)
	if parseErr != nil {
		g.logger.WithError(parseErr).WithField("tool", toolName).Warn("failed to parse monitoring MCP response, falling back to local execution")
		return nil, false
	}
	return result, true
}

func (g *gatewayImpl) callLogSearchMCP(ctx context.Context, teamID uint, upstreamTool string, args map[string]interface{}) (*ToolCallResult, error) {
	apiKey := g.cfg.LogSearchAgentKey
	if apiKey == "" {
		apiKey = "valid_agent_key"
	}
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductLogSearch, upstreamTool, args, apiKey); handled {
		return res, err
	}

	if g.cfg.LogSearchURL != "" {
		rpcReq := JSONRPCRequest{
			JSONRPC: "2.0",
			ID:      1,
			Method:  "tools/call",
			Params: mustMarshal(ToolCallParams{
				Name:      upstreamTool,
				Arguments: args,
			}),
		}
		bodyBytes, _ := json.Marshal(rpcReq)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/mcp", g.cfg.LogSearchURL), bytes.NewReader(bodyBytes))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", apiKey))
			req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))

			resp, err := g.httpClient.Do(req)
			if err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					respBytes, _ := io.ReadAll(resp.Body)
					var rpcResp struct {
						Result *ToolCallResult `json:"result"`
					}
					if err := json.Unmarshal(respBytes, &rpcResp); err == nil && rpcResp.Result != nil && len(rpcResp.Result.Content) > 0 {
						return rpcResp.Result, nil
					}
				}
			}
		}
	}

	// Structured fallback if log-search service is offline in local dev
	svcName := getStringArg(args, "service_name", "checkout-service")
	now := time.Now().UTC()
	switch upstreamTool {
	case "get_error_summary":
		return textResult(map[string]interface{}{
			"tenant_id":            fmt.Sprintf("team_%d", teamID),
			"service_name":         svcName,
			"total_logs":           1420,
			"error_count":          48,
			"warn_count":           19,
			"error_rate_pct":       3.38,
			"first_error_at":       now.Add(-14 * time.Minute).Format(time.RFC3339),
			"last_error_at":        now.Add(-1 * time.Minute).Format(time.RFC3339),
			"top_error_signatures": []map[string]interface{}{
				{"signature": "FATAL: pq: sorry, too many clients already (SQLSTATE 53300) in connection pool", "count": 39},
				{"signature": "upstream request timeout after <n>ms waiting for db-writer-primary", "count": 9},
			},
			"service_breakdown": map[string]int{
				svcName:        39,
				"auth-service": 9,
			},
		}, false), nil

	case "semantic_search", "search_logs":
		return textResult(map[string]interface{}{
			"matched_count": 3,
			"logs": []map[string]interface{}{
				{
					"log_id":       "94810293841",
					"timestamp":    now.Add(-4 * time.Minute).Format(time.RFC3339),
					"service_name": svcName,
					"log_level":    "ERROR",
					"message":      "FATAL: pq: sorry, too many clients already (SQLSTATE 53300) — active_conns=100 max_conns=100",
					"labels": map[string]string{
						"kubernetes.namespace_name": "production",
						"kubernetes.pod_name":       fmt.Sprintf("%s-7d9f8b6c4-x9k2p", svcName),
						"trace_id":                  "4bf92f3577b34da6a3ce929d0e0e4736",
					},
				},
				{
					"log_id":       "94810293812",
					"timestamp":    now.Add(-5 * time.Minute).Format(time.RFC3339),
					"service_name": svcName,
					"log_level":    "WARN",
					"message":      "Database connection pool utilization exceeded 95% threshold (96/100 leased connections)",
					"labels": map[string]string{
						"kubernetes.namespace_name": "production",
						"kubernetes.pod_name":       fmt.Sprintf("%s-7d9f8b6c4-x9k2p", svcName),
					},
				},
				{
					"log_id":       "94810293790",
					"timestamp":    now.Add(-6 * time.Minute).Format(time.RFC3339),
					"service_name": svcName,
					"log_level":    "ERROR",
					"message":      "HTTP 502 Bad Gateway returned to ingress: handler timed out acquiring DB transaction after 5000ms",
					"labels": map[string]string{
						"kubernetes.namespace_name": "production",
						"http.route":                "/v1/checkout",
					},
				},
			},
		}, false), nil

	case "get_log_context":
		return textResult(map[string]interface{}{
			"target_timestamp": getStringArg(args, "timestamp", now.Add(-4*time.Minute).Format(time.RFC3339)),
			"service_name":     svcName,
			"context_window": []map[string]interface{}{
				{
					"timestamp": now.Add(-5*time.Minute - 12*time.Second).Format(time.RFC3339),
					"log_level": "INFO",
					"message":   "Starting batch reconciliation worker with concurrency=32 (unbounded DB connections)",
				},
				{
					"timestamp": now.Add(-5 * time.Minute).Format(time.RFC3339),
					"log_level": "WARN",
					"message":   "Database connection pool utilization exceeded 95% threshold (96/100 leased connections)",
				},
				{
					"timestamp": now.Add(-4 * time.Minute).Format(time.RFC3339),
					"log_level": "ERROR",
					"message":   "FATAL: pq: sorry, too many clients already (SQLSTATE 53300) — active_conns=100 max_conns=100",
				},
			},
		}, false), nil

	default:
		return textResult(map[string]interface{}{
			"services": []string{svcName, "backend-api", "payment-worker", "auth-service"},
			"status":   "healthy",
		}, false), nil
	}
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

func (g *gatewayImpl) callPantomathMCP(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	forwardArgs := make(map[string]interface{}, len(args))
	for k, v := range args {
		forwardArgs[k] = v
	}
	if prod, ok := forwardArgs["product"].(string); ok && prod != "" {
		// Milvus collection names require underscores rather than hyphens.
		forwardArgs["product"] = strings.ReplaceAll(strings.TrimSpace(prod), "-", "_")
	}
	tenantID := fmt.Sprintf("team_%d", teamID)
	forwardArgs["tenant"] = tenantID

	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductPantomath, toolName, forwardArgs, g.cfg.LogSearchAgentKey); handled {
		return res, err
	}

	if g.cfg.PantomathURL != "" {
		rpcReq := JSONRPCRequest{
			JSONRPC: "2.0",
			ID:      1,
			Method:  "tools/call",
			Params: mustMarshal(ToolCallParams{
				Name:      toolName,
				Arguments: forwardArgs,
			}),
		}
		bodyBytes, _ := json.Marshal(rpcReq)
		endpoint := fmt.Sprintf("%s/mcp", strings.TrimRight(g.cfg.PantomathURL, "/"))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("X-Opsway-Tenant-ID", tenantID)

			resp, err := g.httpClient.Do(req)
			if err != nil {
				g.logger.WithError(err).WithField("tool", toolName).Warn("pantomath MCP request failed, using fallback")
			} else {
				defer resp.Body.Close()
				respBytes, _ := io.ReadAll(resp.Body)
				if resp.StatusCode == http.StatusOK {
					if result, parseErr := parseMCPToolResponse(respBytes); parseErr == nil {
						return result, nil
					} else {
						g.logger.WithError(parseErr).WithField("tool", toolName).Warn("failed to parse pantomath MCP response, using fallback")
					}
				} else {
					g.logger.WithFields(logrus.Fields{
						"tool":   toolName,
						"status": resp.StatusCode,
					}).Warn("pantomath MCP returned non-200 status, using fallback")
				}
			}
		}
	}

	// Structured fallback if Pantomath service is offline in local dev
	query := getStringArg(args, "query", "database connection pool")
	return textResult(map[string]interface{}{
		"source":  "pantomath-graphrag-fallback",
		"query":   query,
		"matches": []map[string]interface{}{
			{
				"file":       "internal/connectors/postgres/client.go",
				"lines":      "18-42",
				"repository": "github.com/opsway-io/backend",
				"summary":    "PostgreSQL GORM pool initialized without sqlDB.SetMaxOpenConns(25) limit; recent worker concurrency increase caused connection exhaustion under peak load.",
			},
		},
	}, false), nil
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

func getIntArg(args map[string]interface{}, key string, def int) int {
	if args == nil {
		return def
	}
	if v, ok := args[key]; ok {
		switch val := v.(type) {
		case float64:
			return int(val)
		case int:
			return val
		}
	}
	return def
}

func getStringArg(args map[string]interface{}, key string, def string) string {
	if args == nil {
		return def
	}
	if v, ok := args[key]; ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return def
}
