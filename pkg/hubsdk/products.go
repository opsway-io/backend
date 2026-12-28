package hubsdk

import "strings"

// Suite is a user-facing Opsway app. Several products can be presented by one
// suite: the app switcher, /info pages and billing group products by suite.
type Suite struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Host is the sub-site serving the suite's UI.
	Host string `json:"host"`
}

// Product is one billable Opsway product. Slug is the canonical identifier
// used in entitlements, quotas, usage, data planes and Stripe metadata.
type Product struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Suite is the Suite.ID that presents this product.
	Suite string `json:"suite"`
	// Host serves the product API (/health, /v1, /mcp).
	Host string `json:"host"`
	// ToolPrefix namespaces the product's MCP tools behind Hub /v1/mcp,
	// e.g. "logs" for "logs.search_logs".
	ToolPrefix string `json:"toolPrefix"`
	// UnprefixedUpstreamTools is set when the product's own /mcp server names
	// tools without ToolPrefix (log-search, pantomath).
	UnprefixedUpstreamTools bool `json:"-"`
	// ToolAliases maps legacy federated tool names to upstream tool names.
	ToolAliases map[string]string `json:"-"`
	// Aliases are legacy identifiers still accepted for this product.
	Aliases []string `json:"aliases,omitempty"`
	// BYOC reports whether the product supports a customer-hosted data plane.
	BYOC bool `json:"byoc"`
}

// Suites are listed in app-switcher order.
var Suites = []Suite{
	{ID: "hub", Name: "Opsway Hub", Host: "my.opsway.eu"},
	{ID: "monitoring", Name: "Monitoring & Incidents", Host: "monitoring.opsway.eu"},
	{ID: "logs", Name: "Logs & Traces", Host: "logs.opsway.eu"},
	{ID: "agents", Name: "Autonomous Agents", Host: "agents.opsway.eu"},
	{ID: "clusters", Name: "Kubernetes & FinOps", Host: "clusters.opsway.eu"},
	{ID: "security", Name: "Runtime Security", Host: "security.opsway.eu"},
	{ID: "pantomath", Name: "Agent Context", Host: "agent-context.opsway.eu"},
}

// Products is the canonical product catalog. Adding a product starts here.
var Products = []Product{
	{Slug: "monitoring", Name: "Monitoring", Description: "Uptime, synthetic probes, status pages and SLA reports.", Suite: "monitoring", Host: "monitoring.opsway.eu", ToolPrefix: "monitoring", BYOC: true},
	{Slug: "incidents", Name: "Incidents & On-Call", Description: "Incident response, on-call schedules, escalation and postmortems.", Suite: "monitoring", Host: "incidents.opsway.eu", ToolPrefix: "incidents", BYOC: true},
	{Slug: "log_search", Name: "Log Search", Description: "Semantic and structured log search with retention policies.", Suite: "logs", Host: "logs.opsway.eu", ToolPrefix: "logs", UnprefixedUpstreamTools: true,
		ToolAliases: map[string]string{"logs.get_error_traces": "get_error_summary"}, Aliases: []string{"logs", "log-search"}, BYOC: true},
	{Slug: "traces", Name: "Distributed Tracing", Description: "OpenTelemetry traces, metrics and service maps.", Suite: "logs", Host: "traces.opsway.eu", ToolPrefix: "traces", BYOC: true},
	{Slug: "managed_agent", Name: "Autonomous Agents", Description: "AI SRE investigations, triggers and remediation.", Suite: "agents", Host: "agents.opsway.eu", ToolPrefix: "agents", Aliases: []string{"agents"}, BYOC: true},
	{Slug: "runbooks", Name: "Executable Runbooks", Description: "Versioned runbooks with approval-gated execution.", Suite: "agents", Host: "runbooks.opsway.eu", ToolPrefix: "runbooks", BYOC: true},
	{Slug: "llm", Name: "LLM Gateway", Description: "LLM routing, cost and quality observability.", Suite: "agents", Host: "llm.opsway.eu", ToolPrefix: "llm", BYOC: true},
	{Slug: "clusters", Name: "Kubernetes Insights", Description: "Fleet health, workload issues and GitOps drift.", Suite: "clusters", Host: "clusters.opsway.eu", ToolPrefix: "clusters", BYOC: true},
	{Slug: "finops", Name: "FinOps", Description: "Cloud and Kubernetes cost allocation and rightsizing.", Suite: "clusters", Host: "finops.opsway.eu", ToolPrefix: "finops", BYOC: true},
	{Slug: "security", Name: "Runtime Security", Description: "Reachable CVEs, secrets and posture score.", Suite: "security", Host: "security.opsway.eu", ToolPrefix: "security", BYOC: true},
	{Slug: "pantomath", Name: "Agent Context", Description: "Product, code and infrastructure context for AI agents.", Suite: "pantomath", Host: "agent-context.opsway.eu", ToolPrefix: "pantomath", UnprefixedUpstreamTools: true,
		ToolAliases: map[string]string{"pantomath.ask_codebase": "ask_pantomath"}, Aliases: []string{"agent-context", "agent_context"}, BYOC: true},
	{Slug: "changes", Name: "Change Intelligence", Description: "Deploy, GitOps and IaC change timelines correlated with incidents.", Suite: "hub", Host: "changes.opsway.eu", ToolPrefix: "changes", BYOC: true},
	{Slug: "baas", Name: "App Backend (BaaS)", Description: "Per-app end-user auth, owner-scoped sync store, and secret-backed server functions.", Suite: "hub", Host: "baas.opsway.eu", ToolPrefix: "baas", BYOC: true},
}

// ProductBySlug finds a product by canonical slug or legacy alias.
func ProductBySlug(slug string) (Product, bool) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	for _, p := range Products {
		if p.Slug == slug {
			return p, true
		}
		for _, a := range p.Aliases {
			if a == slug {
				return p, true
			}
		}
	}
	return Product{}, false
}

// CanonicalSlug maps a slug or legacy alias to the canonical slug. Unknown
// values are returned unchanged.
func CanonicalSlug(slug string) string {
	if p, ok := ProductBySlug(slug); ok {
		return p.Slug
	}
	return slug
}

// ProductForTool finds the product serving a federated MCP tool name.
func ProductForTool(tool string) (Product, bool) {
	prefix, _, ok := strings.Cut(tool, ".")
	if !ok {
		return Product{}, false
	}
	for _, p := range Products {
		if p.ToolPrefix == prefix {
			return p, true
		}
	}
	return Product{}, false
}

// UpstreamToolName is the tool name to call on the product's own /mcp server.
func (p Product) UpstreamToolName(tool string) string {
	if alias, ok := p.ToolAliases[tool]; ok {
		return alias
	}
	if p.UnprefixedUpstreamTools {
		return strings.TrimPrefix(tool, p.ToolPrefix+".")
	}
	return tool
}

// FederatedToolName is the Hub /v1/mcp name for an upstream tool.
func (p Product) FederatedToolName(upstream string) string {
	if strings.HasPrefix(upstream, p.ToolPrefix+".") {
		return upstream
	}
	return p.ToolPrefix + "." + upstream
}

// ProductsInSuite lists the products presented by a suite.
func ProductsInSuite(suiteID string) []Product {
	var out []Product
	for _, p := range Products {
		if p.Suite == suiteID {
			out = append(out, p)
		}
	}
	return out
}
