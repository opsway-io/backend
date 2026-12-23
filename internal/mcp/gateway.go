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

	"github.com/opsway-io/backend/internal/changes"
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
	AgentsURL          string
	TracesURL          string
	IncidentsURL       string
	RunbooksURL        string
	ChangesURL         string
	ClustersURL        string
	LLMURL             string
	FinOpsURL          string
	SecurityURL        string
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
	// SetChangesService serves the changes.* tools from the Hub's own change
	// tracking instead of federating them to a separate service.
	SetChangesService(svc changes.Service)
}

type cachedUpstreamTools struct {
	tools     []Tool
	fetchedAt time.Time
}

type gatewayImpl struct {
	cfg             GatewayConfig
	changesService  changes.Service
	db              *gorm.DB
	monitorService  monitor.Service
	checkService    check.Service
	incidentSvc     incident.Service
	dataPlaneRouter DataPlaneRouter
	tokenMinter     TokenMinter
	logger          *logrus.Entry
	httpClient      *http.Client
	toolCacheMu     sync.RWMutex
	toolCache       map[entities.ProductSlug]cachedUpstreamTools
}

func (g *gatewayImpl) SetChangesService(svc changes.Service) {
	g.changesService = svc
}

func (g *gatewayImpl) SetDataPlaneRouter(router DataPlaneRouter) {
	g.dataPlaneRouter = router
}

func (g *gatewayImpl) SetTokenMinter(minter TokenMinter) {
	g.tokenMinter = minter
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

	if g.isProductEnabled(ctx, teamID, entities.ProductManagedAgent) && strings.TrimSpace(g.cfg.AgentsURL) != "" {
		tools = append(tools,
			Tool{
				Name:        "agents.list_investigations",
				Description: "List recent Autonomous SRE Agent investigations for this workspace.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"limit": map[string]interface{}{"type": "integer", "description": "Maximum number of investigations to return (default 10)"},
					},
				},
			},
			Tool{
				Name:        "agents.trigger_investigation",
				Description: "Launch a new Autonomous SRE Agent investigation for a service or prompt.",
				InputSchema: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"service": map[string]interface{}{"type": "string", "description": "Target service name"},
						"prompt":  map[string]interface{}{"type": "string", "description": "Investigation prompt or incident summary"},
					},
					"required": []string{"prompt"},
				},
			},
		)
	}

	// Merge any dynamically discovered upstream tools (60s TTL cache) so newly added product tools
	// are automatically federated without requiring Hub redeploys.
	existing := make(map[string]struct{}, len(tools))
	for _, t := range tools {
		existing[t.Name] = struct{}{}
	}
	for _, spec := range []struct {
		product entities.ProductSlug
		prefix  string
		baseURL string
		apiKey  string
	}{
		{entities.ProductMonitoring, "monitoring.", g.cfg.MonitoringURL, g.cfg.MonitoringAPIKey},
		{entities.ProductLogSearch, "logs.", g.cfg.LogSearchURL, g.cfg.LogSearchAgentKey},
		{entities.ProductPantomath, "pantomath.", g.cfg.PantomathURL, g.cfg.LogSearchAgentKey},
		{entities.ProductManagedAgent, "agents.", g.cfg.AgentsURL, g.cfg.MonitoringAPIKey},
		{entities.ProductTraces, "traces.", g.cfg.TracesURL, g.cfg.MonitoringAPIKey},
		{entities.ProductIncidents, "incidents.", g.cfg.IncidentsURL, g.cfg.MonitoringAPIKey},
		{entities.ProductRunbooks, "runbooks.", g.cfg.RunbooksURL, g.cfg.MonitoringAPIKey},
		{entities.ProductChanges, "changes.", g.cfg.ChangesURL, g.cfg.MonitoringAPIKey},
		{entities.ProductClusters, "clusters.", g.cfg.ClustersURL, g.cfg.MonitoringAPIKey},
		{entities.ProductLLM, "llm.", g.cfg.LLMURL, g.cfg.MonitoringAPIKey},
		{entities.ProductFinOps, "finops.", g.cfg.FinOpsURL, g.cfg.MonitoringAPIKey},
		{entities.ProductSecurity, "security.", g.cfg.SecurityURL, g.cfg.MonitoringAPIKey},
	} {
		if spec.product == entities.ProductChanges && g.changesService != nil && g.isProductEnabled(ctx, teamID, spec.product) {
			for _, t := range changes.Tools() {
				if _, dup := existing[t.Name]; !dup {
					existing[t.Name] = struct{}{}
					tools = append(tools, Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
				}
			}
			continue
		}
		if strings.TrimSpace(spec.baseURL) == "" || !g.isProductEnabled(ctx, teamID, spec.product) {
			continue
		}
		for _, dt := range g.fetchUpstreamToolsCached(ctx, teamID, spec.product, spec.prefix, spec.baseURL, spec.apiKey) {
			if _, dup := existing[dt.Name]; !dup {
				existing[dt.Name] = struct{}{}
				tools = append(tools, dt)
			}
		}
	}

	return tools
}

func (g *gatewayImpl) fetchUpstreamToolsCached(
	ctx context.Context,
	teamID uint,
	product entities.ProductSlug,
	prefix, baseURL, apiKey string,
) []Tool {
	g.toolCacheMu.RLock()
	if g.toolCache != nil {
		if entry, ok := g.toolCache[product]; ok && time.Since(entry.fetchedAt) < 60*time.Second {
			g.toolCacheMu.RUnlock()
			return entry.tools
		}
	}
	g.toolCacheMu.RUnlock()

	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	rpcReq := JSONRPCRequest{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
	bodyBytes, _ := json.Marshal(rpcReq)
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	if teamID > 0 {
		req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
	}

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
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil
	}
	out := make([]Tool, 0, len(parsed.Result.Tools))
	for _, t := range parsed.Result.Tools {
		if t.Name == "" {
			continue
		}
		if !strings.HasPrefix(t.Name, prefix) {
			t.Name = prefix + t.Name
		}
		out = append(out, t)
	}

	g.toolCacheMu.Lock()
	if g.toolCache == nil {
		g.toolCache = make(map[entities.ProductSlug]cachedUpstreamTools)
	}
	g.toolCache[product] = cachedUpstreamTools{tools: out, fetchedAt: time.Now()}
	g.toolCacheMu.Unlock()
	return out
}

func productForTool(toolName string) (entities.ProductSlug, bool) {
	switch {
	case strings.HasPrefix(toolName, "monitoring."):
		return entities.ProductMonitoring, true
	case strings.HasPrefix(toolName, "logs."):
		return entities.ProductLogSearch, true
	case strings.HasPrefix(toolName, "pantomath."):
		return entities.ProductPantomath, true
	case strings.HasPrefix(toolName, "agents."):
		return entities.ProductManagedAgent, true
	case strings.HasPrefix(toolName, "traces."):
		return entities.ProductTraces, true
	case strings.HasPrefix(toolName, "incidents."):
		return entities.ProductIncidents, true
	case strings.HasPrefix(toolName, "runbooks."):
		return entities.ProductRunbooks, true
	case strings.HasPrefix(toolName, "changes."):
		return entities.ProductChanges, true
	case strings.HasPrefix(toolName, "clusters."):
		return entities.ProductClusters, true
	case strings.HasPrefix(toolName, "llm."):
		return entities.ProductLLM, true
	case strings.HasPrefix(toolName, "finops."):
		return entities.ProductFinOps, true
	case strings.HasPrefix(toolName, "security."):
		return entities.ProductSecurity, true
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

	if strings.HasPrefix(toolName, "agents.") {
		return g.callAgentsMCP(ctx, teamID, toolName, args)
	}

	if strings.HasPrefix(toolName, "traces.") {
		return g.callTracesMCP(ctx, teamID, toolName, args)
	}

	if strings.HasPrefix(toolName, "incidents.") {
		return g.callIncidentsMCP(ctx, teamID, toolName, args)
	}

	if strings.HasPrefix(toolName, "runbooks.") {
		return g.callRunbooksMCP(ctx, teamID, toolName, args)
	}

	if strings.HasPrefix(toolName, "changes.") {
		if g.changesService != nil {
			return g.callLocalChangesTool(ctx, teamID, toolName, args)
		}
		return g.callProductMCP(ctx, teamID, entities.ProductChanges, g.cfg.ChangesURL, toolName, args)
	}
	if strings.HasPrefix(toolName, "clusters.") {
		return g.callProductMCP(ctx, teamID, entities.ProductClusters, g.cfg.ClustersURL, toolName, args)
	}
	if strings.HasPrefix(toolName, "llm.") {
		return g.callProductMCP(ctx, teamID, entities.ProductLLM, g.cfg.LLMURL, toolName, args)
	}
	if strings.HasPrefix(toolName, "finops.") {
		return g.callProductMCP(ctx, teamID, entities.ProductFinOps, g.cfg.FinOpsURL, toolName, args)
	}
	if strings.HasPrefix(toolName, "security.") {
		return g.callProductMCP(ctx, teamID, entities.ProductSecurity, g.cfg.SecurityURL, toolName, args)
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
		if monID == 0 {
			return textResult(map[string]interface{}{
				"monitor_id": monID,
				"status":     "NO_DATA",
				"verified":   false,
				"checked_at": time.Now().UTC().Format(time.RFC3339),
				"message":    "Monitor ID missing; cannot verify probe state.",
			}, true), nil
		}
		// Perform a live HTTP probe directly against the configured monitor target when available.
		if g.monitorService != nil {
			if mon, monErr := g.monitorService.GetMonitorAndSettingsByTeamIDAndID(ctx, teamID, monID); monErr == nil && mon != nil && len(mon.Steps) > 0 && strings.TrimSpace(mon.Steps[0].URL) != "" {
				targetURL := strings.TrimSpace(mon.Steps[0].URL)
				method := strings.ToUpper(strings.TrimSpace(string(mon.Steps[0].Method)))
				if method == "" {
					method = http.MethodGet
				}
				probeReq, reqErr := http.NewRequestWithContext(ctx, method, targetURL, nil)
				if reqErr == nil {
					start := time.Now()
					liveResp, probeErr := g.httpClient.Do(probeReq)
					elapsedMs := time.Since(start).Milliseconds()
					if probeErr != nil {
						return textResult(map[string]interface{}{
							"monitor_id": monID,
							"status":     "UNHEALTHY",
							"verified":   false,
							"live_probe": true,
							"total_ms":   elapsedMs,
							"checked_at": time.Now().UTC().Format(time.RFC3339),
							"error":      probeErr.Error(),
							"message":    fmt.Sprintf("Live recheck failed against %s after %dms: %v", targetURL, elapsedMs, probeErr),
						}, false), nil
					}
					defer liveResp.Body.Close()
					healthy := liveResp.StatusCode >= 200 && liveResp.StatusCode < 400
					statusLabel := "UNHEALTHY"
					if healthy {
						statusLabel = "HEALTHY"
					}
					return textResult(map[string]interface{}{
						"monitor_id":  monID,
						"status":      statusLabel,
						"verified":    healthy,
						"live_probe":  true,
						"status_code": liveResp.StatusCode,
						"total_ms":    elapsedMs,
						"checked_at":  time.Now().UTC().Format(time.RFC3339),
						"message":     fmt.Sprintf("Live recheck against %s returned HTTP %d (%dms).", targetURL, liveResp.StatusCode, elapsedMs),
					}, false), nil
				}
			}
		}
		if g.checkService == nil {
			return textResult(map[string]interface{}{
				"monitor_id": monID,
				"status":     "NO_DATA",
				"verified":   false,
				"checked_at": time.Now().UTC().Format(time.RFC3339),
				"message":    "Check service unavailable; cannot verify probe state.",
			}, true), nil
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
			"live_probe":  false,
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
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductMonitoring, toolName, args); handled {
		if err != nil {
			return textResult(map[string]interface{}{"error": err.Error()}, true), true
		}
		return res, true
	}

	apiKey := strings.TrimSpace(g.cfg.MonitoringAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(g.cfg.LogSearchAgentKey)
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
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductLogSearch, upstreamTool, args); handled {
		return res, err
	}

	apiKey := strings.TrimSpace(g.cfg.LogSearchAgentKey)

	if g.cfg.LogSearchURL == "" {
		return textResult(map[string]interface{}{
			"error":   "Log Search upstream URL is not configured",
			"tool":    upstreamTool,
			"product": "log_search",
		}, true), nil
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
	bodyBytes, _ := json.Marshal(rpcReq)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/mcp", g.cfg.LogSearchURL), bytes.NewReader(bodyBytes))
	if err != nil {
		return textResult(map[string]interface{}{
			"error": fmt.Sprintf("failed to build log-search MCP request: %v", err),
			"tool":  upstreamTool,
		}, true), nil
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", apiKey))
	}
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))

	resp, err := g.httpClient.Do(req)
	if err != nil {
		g.logger.WithError(err).WithField("tool", upstreamTool).Warn("log-search MCP request failed")
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("log-search MCP upstream unreachable: %v", err),
			"tool":    upstreamTool,
			"product": "log_search",
		}, true), nil
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		g.logger.WithFields(logrus.Fields{
			"tool":   upstreamTool,
			"status": resp.StatusCode,
		}).Warn("log-search MCP returned non-200 status")
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("log-search MCP returned HTTP %d", resp.StatusCode),
			"tool":    upstreamTool,
			"product": "log_search",
		}, true), nil
	}

	if result, parseErr := parseMCPToolResponse(respBytes); parseErr == nil && result != nil {
		return result, nil
	} else if parseErr != nil {
		return textResult(map[string]interface{}{
			"error":   parseErr.Error(),
			"tool":    upstreamTool,
			"product": "log_search",
		}, true), nil
	}
	return textResult(map[string]interface{}{
		"error":   "invalid or empty JSON-RPC response from log-search MCP",
		"tool":    upstreamTool,
		"product": "log_search",
	}, true), nil
}

func (g *gatewayImpl) callAgentsMCP(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductManagedAgent, toolName, args); handled {
		return res, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(g.cfg.AgentsURL), "/")
	if baseURL == "" {
		return textResult(map[string]interface{}{
			"error":   "Autonomous Agents upstream URL is not configured",
			"tool":    toolName,
			"product": "managed_agent",
		}, true), nil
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
	bodyBytes, _ := json.Marshal(rpcReq)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return textResult(map[string]interface{}{"error": err.Error(), "tool": toolName}, true), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	apiKey := strings.TrimSpace(g.cfg.MonitoringAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(g.cfg.LogSearchAgentKey)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("agents MCP upstream unreachable: %v", err),
			"tool":    toolName,
			"product": "managed_agent",
		}, true), nil
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("agents MCP returned HTTP %d", resp.StatusCode),
			"tool":    toolName,
			"product": "managed_agent",
		}, true), nil
	}
	result, parseErr := parseMCPToolResponse(respBytes)
	if parseErr != nil {
		return textResult(map[string]interface{}{"error": parseErr.Error(), "tool": toolName, "product": "managed_agent"}, true), nil
	}
	return result, nil
}

func (g *gatewayImpl) callTracesMCP(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductTraces, toolName, args); handled {
		return res, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(g.cfg.TracesURL), "/")
	if baseURL == "" {
		return textResult(map[string]interface{}{
			"error":   "Traces upstream URL is not configured",
			"tool":    toolName,
			"product": "traces",
		}, true), nil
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
	bodyBytes, _ := json.Marshal(rpcReq)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return textResult(map[string]interface{}{"error": err.Error(), "tool": toolName}, true), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	apiKey := strings.TrimSpace(g.cfg.MonitoringAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(g.cfg.LogSearchAgentKey)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
	req.Header.Set("X-Opsway-Team-Id", fmt.Sprintf("%d", teamID))

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("traces MCP upstream unreachable: %v", err),
			"tool":    toolName,
			"product": "traces",
		}, true), nil
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("traces MCP returned HTTP %d", resp.StatusCode),
			"tool":    toolName,
			"product": "traces",
		}, true), nil
	}
	result, parseErr := parseMCPToolResponse(respBytes)
	if parseErr != nil {
		return textResult(map[string]interface{}{"error": parseErr.Error(), "tool": toolName, "product": "traces"}, true), nil
	}
	return result, nil
}

func (g *gatewayImpl) callIncidentsMCP(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductIncidents, toolName, args); handled {
		return res, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(g.cfg.IncidentsURL), "/")
	if baseURL == "" {
		return textResult(map[string]interface{}{
			"error":   "Incidents upstream URL is not configured",
			"tool":    toolName,
			"product": "incidents",
		}, true), nil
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
	bodyBytes, _ := json.Marshal(rpcReq)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return textResult(map[string]interface{}{"error": err.Error(), "tool": toolName}, true), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	apiKey := strings.TrimSpace(g.cfg.MonitoringAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(g.cfg.LogSearchAgentKey)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
	req.Header.Set("X-Opsway-Team-Id", fmt.Sprintf("%d", teamID))

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("incidents MCP upstream unreachable: %v", err),
			"tool":    toolName,
			"product": "incidents",
		}, true), nil
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("incidents MCP returned HTTP %d", resp.StatusCode),
			"tool":    toolName,
			"product": "incidents",
		}, true), nil
	}
	result, parseErr := parseMCPToolResponse(respBytes)
	if parseErr != nil {
		return textResult(map[string]interface{}{"error": parseErr.Error(), "tool": toolName, "product": "incidents"}, true), nil
	}
	return result, nil
}

func (g *gatewayImpl) callRunbooksMCP(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductRunbooks, toolName, args); handled {
		return res, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(g.cfg.RunbooksURL), "/")
	if baseURL == "" {
		return textResult(map[string]interface{}{
			"error":   "Runbooks upstream URL is not configured",
			"tool":    toolName,
			"product": "runbooks",
		}, true), nil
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
	bodyBytes, _ := json.Marshal(rpcReq)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return textResult(map[string]interface{}{"error": err.Error(), "tool": toolName}, true), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	apiKey := strings.TrimSpace(g.cfg.MonitoringAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(g.cfg.LogSearchAgentKey)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
	req.Header.Set("X-Opsway-Team-Id", fmt.Sprintf("%d", teamID))

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("runbooks MCP upstream unreachable: %v", err),
			"tool":    toolName,
			"product": "runbooks",
		}, true), nil
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("runbooks MCP returned HTTP %d", resp.StatusCode),
			"tool":    toolName,
			"product": "runbooks",
		}, true), nil
	}
	result, parseErr := parseMCPToolResponse(respBytes)
	if parseErr != nil {
		return textResult(map[string]interface{}{"error": parseErr.Error(), "tool": toolName, "product": "runbooks"}, true), nil
	}
	return result, nil
}

func (g *gatewayImpl) callProductMCP(ctx context.Context, teamID uint, product entities.ProductSlug, rawURL, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	if res, handled, err := g.tryBYOCMCP(ctx, teamID, product, toolName, args); handled {
		return res, err
	}
	baseURL := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if baseURL == "" {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("%s upstream URL is not configured", product),
			"tool":    toolName,
			"product": string(product),
		}, true), nil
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
	bodyBytes, _ := json.Marshal(rpcReq)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/mcp", bytes.NewReader(bodyBytes))
	if err != nil {
		return textResult(map[string]interface{}{"error": err.Error(), "tool": toolName}, true), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	apiKey := strings.TrimSpace(g.cfg.MonitoringAPIKey)
	if apiKey == "" {
		apiKey = strings.TrimSpace(g.cfg.LogSearchAgentKey)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
	req.Header.Set("X-Opsway-Team-Id", fmt.Sprintf("%d", teamID))

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("%s MCP upstream unreachable: %v", product, err),
			"tool":    toolName,
			"product": string(product),
		}, true), nil
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return textResult(map[string]interface{}{
			"error":   fmt.Sprintf("%s MCP returned HTTP %d", product, resp.StatusCode),
			"tool":    toolName,
			"product": string(product),
		}, true), nil
	}
	result, parseErr := parseMCPToolResponse(respBytes)
	if parseErr != nil {
		return textResult(map[string]interface{}{"error": parseErr.Error(), "tool": toolName, "product": string(product)}, true), nil
	}
	return result, nil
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

	if res, handled, err := g.tryBYOCMCP(ctx, teamID, entities.ProductPantomath, toolName, forwardArgs); handled {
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
			if key := strings.TrimSpace(g.cfg.LogSearchAgentKey); key != "" {
				req.Header.Set("Authorization", "Bearer "+key)
			}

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
						g.logger.WithError(parseErr).WithField("tool", toolName).Warn("failed to parse pantomath MCP response")
					}
				} else {
					g.logger.WithFields(logrus.Fields{
						"tool":   toolName,
						"status": resp.StatusCode,
					}).Warn("pantomath MCP returned non-200 status")
				}
			}
		}
	}

	return textResult(map[string]interface{}{
		"error":   "Agent Context (Pantomath) MCP upstream unavailable or returned an invalid response",
		"tool":    toolName,
		"product": "pantomath",
	}, true), nil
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

func (g *gatewayImpl) callLocalChangesTool(ctx context.Context, teamID uint, toolName string, args map[string]interface{}) (*ToolCallResult, error) {
	res, handled, err := changes.CallTool(ctx, g.changesService, teamID, toolName, args)
	if !handled {
		return nil, fmt.Errorf("unknown tool: %s", toolName)
	}
	if err != nil {
		return &ToolCallResult{IsError: true, Content: []ContentItem{{Type: "text", Text: err.Error()}}}, nil
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	return &ToolCallResult{Content: []ContentItem{{Type: "text", Text: string(raw)}}}, nil
}
