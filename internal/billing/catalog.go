package billing

import (
	"net/url"
	"strings"

	"github.com/opsway-io/backend/internal/entities"
)

type CatalogPlanLimits struct {
	TeamMembers      int `json:"teamMembers"`
	Monitors         int `json:"monitors"`
	StatusPages      int `json:"statusPages"`
	LogSearchGB      int `json:"logSearchGb"`
	ManagedAgentRuns int `json:"managedAgentRuns"`
	PantomathRepos   int `json:"pantomathRepos"`
}

// CatalogSuitePlan is retained for backwards JSON compatibility.
// Opsway uses purely per-product plans (Addons) plus the workspace-level
// EnterprisePlatform add-on.
type CatalogSuitePlan struct {
	ID          entities.EntitlementTier `json:"id"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Price       int64                    `json:"price"`
	Currency    string                   `json:"currency"`
	Interval    string                   `json:"interval"`
	LookupKey   string                   `json:"lookupKey"`
	Highlighted bool                     `json:"highlighted,omitempty"`
	Features    []string                 `json:"features"`
	Limits      CatalogPlanLimits        `json:"limits"`
}

type CatalogAddonTier struct {
	Tier         entities.EntitlementTier `json:"tier"`
	Name         string                   `json:"name"`
	Price        int64                    `json:"price"`
	Currency     string                   `json:"currency"`
	LookupKey    string                   `json:"lookupKey"`
	MonthlyQuota int                      `json:"monthlyQuota"`
	QuotaUnit    string                   `json:"quotaUnit"`
	Summary      string                   `json:"summary,omitempty"`
	OverageRate  string                   `json:"overageRate,omitempty"`
	Features     []string                 `json:"features,omitempty"`
}

type CatalogProductAddon struct {
	Product     entities.ProductSlug `json:"product"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Subdomain   string               `json:"subdomain"`
	Tiers       []CatalogAddonTier   `json:"tiers"`
}

type CatalogEnterprisePlatform struct {
	Product     entities.ProductSlug     `json:"product"`
	Tier        entities.EntitlementTier `json:"tier"`
	Name        string                   `json:"name"`
	Description string                   `json:"description"`
	Price       int64                    `json:"price"`
	Currency    string                   `json:"currency"`
	Interval    string                   `json:"interval"`
	LookupKey   string                   `json:"lookupKey"`
	Features    []string                 `json:"features"`
}

type BillingCatalog struct {
	Currency           string                     `json:"currency"`
	UnlimitedSeats     bool                       `json:"unlimitedSeats"`
	Plans              []CatalogSuitePlan         `json:"plans"`
	Addons             []CatalogProductAddon      `json:"addons"`
	EnterprisePlatform *CatalogEnterprisePlatform `json:"enterprisePlatform,omitempty"`
}

// DefaultBillingCatalog returns the single source of truth for Opsway's
// product-first EUR plans (Free / Pro / Scale per product, unlimited team members)
// and the workspace-level Enterprise Platform add-on.
func DefaultBillingCatalog() BillingCatalog {
	return BillingCatalog{
		Currency:       "eur",
		UnlimitedSeats: true,
		Plans:          []CatalogSuitePlan{},
		Addons: []CatalogProductAddon{
			{
				Product:     entities.ProductMonitoring,
				Name:        "Opsway Monitoring",
				Description: "Multi-location probes, anomaly detection, status pages, and on-call alerting.",
				Subdomain:   "https://monitoring.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Monitoring Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_monitoring_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductMonitoring, entities.EntitlementTierFree),
						QuotaUnit:    "monitors",
						Summary:      "5 monitors · 1 status page · 60s checks · 7d retention",
						Features: []string{
							"5 monitors & 5 heartbeats",
							"1 status page & 1 escalation policy",
							"60s minimum check interval (3 steps)",
							"7-day check history retention",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Monitoring Pro",
						Price:        9,
						Currency:     "eur",
						LookupKey:    "addon_monitoring_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductMonitoring, entities.EntitlementTierPro),
						QuotaUnit:    "monitors",
						Summary:      "50 monitors · 5 status pages · 30s checks · 30d retention",
						OverageRate:  "€1.00 / extra monitor",
						Features: []string{
							"50 monitors & 50 heartbeats",
							"5 status pages & 5 escalation policies",
							"30s minimum check interval (10 steps)",
							"30-day retention & PAYG overage protection",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Monitoring Scale",
						Price:        39,
						Currency:     "eur",
						LookupKey:    "addon_monitoring_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductMonitoring, entities.EntitlementTierScale),
						QuotaUnit:    "monitors",
						Summary:      "250 monitors · 25 status pages · 10s checks · 90d–365d retention",
						OverageRate:  "€1.00 / extra monitor",
						Features: []string{
							"250 monitors & 250 heartbeats",
							"25 status pages & 25 escalation policies",
							"10s minimum check interval (25 steps)",
							"90-day default retention (configurable up to 365d)",
						},
					},
				},
			},
			{
				Product:     entities.ProductLogSearch,
				Name:        "Opsway Log Search",
				Description: "Semantic vector & SQL log engine, OTLP ingestion, and built-in MCP server.",
				Subdomain:   "https://logs.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Log Search Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_log_search_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductLogSearch, entities.EntitlementTierFree),
						QuotaUnit:    "GB",
						Summary:      "1 GB / month · 7d hot / 14d cold retention",
						Features: []string{
							"1 GB / month log ingestion",
							"7-day hot & 14-day cold retention",
							"SQL & semantic vector log search",
							"Built-in MCP server",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Log Search Pro",
						Price:        12,
						Currency:     "eur",
						LookupKey:    "addon_log_search_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductLogSearch, entities.EntitlementTierPro),
						QuotaUnit:    "GB",
						Summary:      "50 GB / month · 30d retention · PAYG overage",
						OverageRate:  "€0.50 / extra GB",
						Features: []string{
							"50 GB / month log ingestion",
							"30-day hot & cold retention",
							"Pay-as-you-go overage protection (€0.50/GB)",
							"PII redaction & log-triggered investigations",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Log Search Scale",
						Price:        49,
						Currency:     "eur",
						LookupKey:    "addon_log_search_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductLogSearch, entities.EntitlementTierScale),
						QuotaUnit:    "GB",
						Summary:      "500 GB / month · 90d–365d retention · PAYG overage",
						OverageRate:  "€0.50 / extra GB",
						Features: []string{
							"500 GB / month Managed SaaS ingestion (unlimited on BYOC)",
							"90-day default retention (configurable up to 365d)",
							"500 MB/day cold spillover & PAYG overage (€0.50/GB)",
							"High-throughput OTLP & semantic indexing",
						},
					},
				},
			},
			{
				Product:     entities.ProductPantomath,
				Name:        "Agent Context",
				Description: "Git AST parsing & Kubernetes manifest GraphRAG for line-level root-cause diagnosis.",
				Subdomain:   "https://agent-context.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Agent Context Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_pantomath_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductPantomath, entities.EntitlementTierFree),
						QuotaUnit:    "projects",
						Summary:      "1 project · 3 repos · 25k vector chunks",
						Features: []string{
							"1 indexed project & up to 3 repositories",
							"25k GraphRAG vector chunks",
							"Git AST & Kubernetes manifest indexing",
							"MCP server integration",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Agent Context Pro",
						Price:        12,
						Currency:     "eur",
						LookupKey:    "addon_pantomath_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductPantomath, entities.EntitlementTierPro),
						QuotaUnit:    "projects",
						Summary:      "5 projects · 25 repos · 250k vector chunks",
						OverageRate:  "€10 / project · €2 / repo · €0.50 / 10k chunks",
						Features: []string{
							"5 indexed projects & up to 25 repositories",
							"250k GraphRAG vector chunks",
							"Pay-as-you-go overage protection",
							"Automated webhook re-indexing on push",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Agent Context Scale",
						Price:        49,
						Currency:     "eur",
						LookupKey:    "addon_pantomath_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductPantomath, entities.EntitlementTierScale),
						QuotaUnit:    "projects",
						Summary:      "25 projects · 150 repos · 2M vector chunks",
						OverageRate:  "€10 / project · €2 / repo · €0.50 / 10k chunks",
						Features: []string{
							"25 indexed projects & up to 150 repositories (unlimited on BYOC)",
							"2M GraphRAG vector chunks",
							"Pay-as-you-go overage protection",
							"Priority incremental graph synchronization",
						},
					},
				},
			},
			{
				Product:     entities.ProductManagedAgent,
				Name:        "Autonomous Agents",
				Description: "Managed AI SRE investigations, Unified MCP Gateway, and automated remediation.",
				Subdomain:   "https://agents.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Autonomous Agents Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_managed_agent_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductManagedAgent, entities.EntitlementTierFree),
						QuotaUnit:    "runs",
						Summary:      "3 AI runs / mo · 100k tokens · Unlimited BYOA & MCP",
						Features: []string{
							"3 Managed AI investigations / month",
							"100k monthly LLM tokens & 3 trigger rules",
							"Unlimited Bring-Your-Own-Agent (BYOA) & MCP Gateway",
							"14-day investigation history",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Autonomous Agents Pro",
						Price:        15,
						Currency:     "eur",
						LookupKey:    "addon_managed_agent_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductManagedAgent, entities.EntitlementTierPro),
						QuotaUnit:    "runs",
						Summary:      "30 AI runs / mo · 2M tokens · 1-click remediation",
						OverageRate:  "€0.25 / run · €5.00 / 1M tokens",
						Features: []string{
							"30 Managed AI investigations / month",
							"2M monthly LLM tokens & 25 trigger rules",
							"1-click remediation & 3 concurrent runs",
							"90-day investigation history & PAYG overage",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Autonomous Agents Scale",
						Price:        59,
						Currency:     "eur",
						LookupKey:    "addon_managed_agent_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductManagedAgent, entities.EntitlementTierScale),
						QuotaUnit:    "runs",
						Summary:      "250 AI runs / mo · 20M tokens · Auto-remediation",
						OverageRate:  "€0.25 / run · €5.00 / 1M tokens",
						Features: []string{
							"250 Managed AI investigations / month",
							"20M monthly LLM tokens & 100 trigger rules",
							"Autonomous auto-remediation & 10 concurrent runs",
							"180-day default history (up to 365d) & PAYG overage",
						},
					},
				},
			},
			{
				Product:     entities.ProductTraces,
				Name:        "Opsway Traces",
				Description: "OpenTelemetry distributed tracing, span waterfalls, RED metrics, and service dependency maps.",
				Subdomain:   "https://traces.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Traces Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_traces_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductTraces, entities.EntitlementTierFree),
						QuotaUnit:    "spans",
						Summary:      "500K spans / mo · 7d retention · OTLP/HTTP & Service Map",
						Features: []string{
							"500,000 spans / month",
							"OTLP/HTTP ingestion with gzip compression",
							"Span waterfall & service dependency map",
							"7-day trace retention & native MCP tools",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Traces Pro",
						Price:        19,
						Currency:     "eur",
						LookupKey:    "addon_traces_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductTraces, entities.EntitlementTierPro),
						QuotaUnit:    "spans",
						Summary:      "10M spans / mo · 30d retention · PAYG overage",
						OverageRate:  "€0.50 / 1M extra spans",
						Features: []string{
							"10M spans / month (ClickHouse-backed)",
							"30-day trace retention & P50/P95/P99 RED metrics",
							"Cross-product correlation with Monitoring, Logs & Agents",
							"Pay-as-you-go overage protection",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Traces Scale",
						Price:        79,
						Currency:     "eur",
						LookupKey:    "addon_traces_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductTraces, entities.EntitlementTierScale),
						QuotaUnit:    "spans",
						Summary:      "100M spans / mo · 90d retention · Unlimited BYOC",
						OverageRate:  "€0.30 / 1M extra spans",
						Features: []string{
							"100M spans / month (unlimited on BYOC Data Plane)",
							"Up to 90-day retention & custom sampling policies",
							"High-throughput OTLP shipper & outbound reverse tunnel",
							"Priority MCP federation & Autonomous Agent RCA",
						},
					},
				},
			},
			{
				Product:     entities.ProductIncidents,
				Name:        "Opsway Incidents",
				Description: "On-call rotation schedules, escalation policies, unified incident timelines, and AI-drafted blameless postmortems.",
				Subdomain:   "https://incidents.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Incidents Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_incidents_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductIncidents, entities.EntitlementTierFree),
						QuotaUnit:    "incidents",
						Summary:      "25 incidents / mo · 1 on-call schedule · Postmortem drafts",
						Features: []string{
							"25 incidents / month with alert deduplication",
							"1 on-call rotation schedule & 1 escalation policy",
							"Unified incident timeline across Opsway products",
							"1-click blameless postmortem drafting",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Incidents Pro",
						Price:        15,
						Currency:     "eur",
						LookupKey:    "addon_incidents_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductIncidents, entities.EntitlementTierPro),
						QuotaUnit:    "incidents",
						Summary:      "250 incidents / mo · Unlimited schedules · Multi-step escalations",
						Features: []string{
							"250 incidents / month across Monitoring, Logs & Traces",
							"Unlimited on-call schedules & multi-step escalations",
							"Slack/Teams war-room links & Hub notification dispatch",
							"Autonomous Agent RCA timeline integration via MCP",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Incidents Scale",
						Price:        59,
						Currency:     "eur",
						LookupKey:    "addon_incidents_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductIncidents, entities.EntitlementTierScale),
						QuotaUnit:    "incidents",
						Summary:      "Unlimited incidents · BYOC Data Plane · Compliance exports",
						Features: []string{
							"Unlimited incidents, schedules & escalation policies",
							"Enterprise BYOC Data Plane over outbound opsway-relay",
							"Custom webhook alert routing & SLA analytics",
							"Priority MCP federation & automated postmortems",
						},
					},
				},
			},
			{
				Product:     entities.ProductRunbooks,
				Name:        "Opsway Runbooks",
				Description: "Versioned executable remediation workflows with human-in-the-loop approval gates, dry-run checks, and BYOC execution.",
				Subdomain:   "https://runbooks.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Runbooks Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_runbooks_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductRunbooks, entities.EntitlementTierFree),
						QuotaUnit:    "executions",
						Summary:      "25 executions / mo · Approval gates · Dry-run & MCP",
						Features: []string{
							"25 runbook executions / month",
							"Human-in-the-loop approval gates & dry-run preflight",
							"Step-by-step execution audit logs",
							"Native MCP tools for Autonomous Agents",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Runbooks Pro",
						Price:        19,
						Currency:     "eur",
						LookupKey:    "addon_runbooks_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductRunbooks, entities.EntitlementTierPro),
						QuotaUnit:    "executions",
						Summary:      "500 executions / mo · Unlimited runbooks · Incident linking",
						Features: []string{
							"500 runbook executions / month",
							"Unlimited versioned runbooks & multi-step workflows",
							"Direct incident linking & Autonomous Agent triggering",
							"Full audit retention & RBAC approval enforcement",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Runbooks Scale",
						Price:        69,
						Currency:     "eur",
						LookupKey:    "addon_runbooks_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductRunbooks, entities.EntitlementTierScale),
						QuotaUnit:    "executions",
						Summary:      "Unlimited executions · BYOC VPC runner · Compliance audit",
						Features: []string{
							"Unlimited runbooks & executions",
							"Enterprise BYOC runner inside private VPC via opsway-relay",
							"Zero-inbound-port K8s, Flux, DB & cache remediations",
							"Priority MCP federation & SLA support",
						},
					},
				},
			},
			{
				Product:     entities.ProductChanges,
				Name:        "Opsway Change Intelligence",
				Description: "Unified production change timeline across PRs, deployments, Flux/ArgoCD syncs, and Terraform applies with automatic risk scoring.",
				Subdomain:   "https://changes.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Changes Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_changes_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductChanges, entities.EntitlementTierFree),
						QuotaUnit:    "changes",
						Summary:      "100 changes / mo · Risk scoring · MCP correlation",
						Features: []string{
							"100 tracked deployments & infra changes / month",
							"Automatic 0–100 change risk scoring",
							"Blast-radius correlation for Autonomous Agents",
							"CI/CD & GitHub webhook ingestion",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Changes Pro",
						Price:        15,
						Currency:     "eur",
						LookupKey:    "addon_changes_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductChanges, entities.EntitlementTierPro),
						QuotaUnit:    "changes",
						Summary:      "2,500 changes / mo · Rollback tracking · DORA metrics",
						Features: []string{
							"2,500 tracked changes / month across all environments",
							"Flux/ArgoCD, Terraform & feature flag timelines",
							"1-click rollback status & incident correlation",
							"90-day change audit history",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Changes Scale",
						Price:        59,
						Currency:     "eur",
						LookupKey:    "addon_changes_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductChanges, entities.EntitlementTierScale),
						QuotaUnit:    "changes",
						Summary:      "Unlimited changes · BYOC Data Plane · 365d audit",
						Features: []string{
							"Unlimited tracked deployments & releases",
							"Enterprise BYOC Data Plane over outbound opsway-relay",
							"365-day SOC2/ISO change compliance history",
							"Priority MCP federation & Autonomous Agent RCA",
						},
					},
				},
			},
		},
		EnterprisePlatform: &CatalogEnterprisePlatform{
			Product:     entities.ProductPlatform,
			Tier:        entities.EntitlementTierEnterprise,
			Name:        "Enterprise Platform",
			Description: "Workspace-wide add-on for self-hosted BYOC Data Planes, enterprise identity, compliance, and dedicated support.",
			Price:       99,
			Currency:    "eur",
			Interval:    "month",
			LookupKey:   "addon_platform_enterprise",
			Features: []string{
				"BYOC Data Plane (Model 2) — run product data planes in your own VPC/cluster via outbound reverse tunnel with unlimited self-hosted ingestion & repos",
				"SSO / SAML & SCIM workspace identity management",
				"Audit log export & up to 365-day compliance retention",
				"Priority 24/7 support & dedicated SLA",
			},
		},
	}
}

// ValidateReturnURL ensures Stripe redirect URLs only target trusted Opsway domains
// or localhost during development, preventing open-redirect abuse.
func ValidateReturnURL(requested, defaultDomain string) string {
	fallback := strings.TrimRight(defaultDomain, "/") + "/settings/billing"
	if strings.TrimSpace(defaultDomain) == "" {
		fallback = "https://my.opsway.eu/settings/billing"
	}

	candidate := strings.TrimSpace(requested)
	if candidate == "" {
		return fallback
	}

	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fallback
	}

	host := strings.ToLower(parsed.Hostname())
	switch {
	case (parsed.Scheme == "https") && (host == "opsway.eu" || strings.HasSuffix(host, ".opsway.eu")):
		return candidate
	case (parsed.Scheme == "http" || parsed.Scheme == "https") && (host == "localhost" || host == "127.0.0.1"):
		return candidate
	default:
		return fallback
	}
}
