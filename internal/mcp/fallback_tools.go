package mcp

// fallbackTools are advertised for a product when live tools/list discovery
// against its /mcp server returns nothing (for example while it is
// restarting), so agents keep a stable tool surface.
var fallbackTools = map[string][]Tool{
	"log_search": {
		{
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
		{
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
		{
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
		{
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
		{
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
		{
			Name:        "logs.list_services",
			Description: "List active microservices currently shipping logs to log-search for this team.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
		},
	},
	"pantomath": {
		{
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
		{
			Name:        "pantomath.list_products",
			Description: "List products configured and indexed in Pantomath.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
		},
		{
			Name:        "pantomath.list_repos",
			Description: "List repositories indexed in Pantomath, optionally scoped to a product.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"product": map[string]interface{}{"type": "string", "description": "Optional Pantomath product slug (e.g. status_monitoring, log_search)"},
				},
			},
		},
	},
	"managed_agent": {
		{
			Name:        "agents.list_investigations",
			Description: "List recent Autonomous SRE Agent investigations for this workspace.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"limit": map[string]interface{}{"type": "integer", "description": "Maximum number of investigations to return (default 10)"},
				},
			},
		},
		{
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
	},
}
