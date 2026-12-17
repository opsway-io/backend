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
				Description: "Multi-location probes, anomaly detection, status pages, on-call schedules, and incident response.",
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
				Name:        "Opsway Logs & Traces",
				Description: "Semantic vector & SQL log engine, OpenTelemetry distributed tracing, service maps, and built-in MCP server.",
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
							"Autonomous auto-remediation, executable Runbooks & AI Gateway",
							"180-day default history (up to 365d) & PAYG overage",
						},
					},
				},
			},
			{
				Product:     entities.ProductClusters,
				Name:        "Opsway Kubernetes & FinOps",
				Description: "Multi-cluster Kubernetes health, workload crash/OOM/DiskPressure detection, Flux/ArgoCD GitOps drift, and cloud/K8s/LLM FinOps cost optimization.",
				Subdomain:   "https://clusters.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Kubernetes & FinOps Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_clusters_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductClusters, entities.EntitlementTierFree),
						QuotaUnit:    "nodes",
						Summary:      "Up to 5 K8s nodes · CrashLoop/OOM alerts · Spend anomaly visibility",
						Features: []string{
							"Up to 5 Kubernetes nodes across clusters",
							"CrashLoopBackOff, OOMKilled & DiskPressure detection",
							"Cloud, Kubernetes & LLM spend anomaly alerts",
							"MCP federation for Autonomous Agents",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Kubernetes & FinOps Pro",
						Price:        29,
						Currency:     "eur",
						LookupKey:    "addon_clusters_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductClusters, entities.EntitlementTierPro),
						QuotaUnit:    "nodes",
						Summary:      "Up to 50 K8s nodes · Fleet inventory · FinOps rightsizing engine",
						Features: []string{
							"Up to 50 Kubernetes nodes across multi-cloud fleets",
							"Namespace & workload health scoring + GitOps drift",
							"Automated FinOps rightsizing & idle-node recommendations",
							"90-day cluster event & 12-month cost trend history",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Kubernetes & FinOps Scale",
						Price:        99,
						Currency:     "eur",
						LookupKey:    "addon_clusters_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductClusters, entities.EntitlementTierScale),
						QuotaUnit:    "nodes",
						Summary:      "Unlimited K8s nodes · BYOC Data Plane · Executive chargeback",
						Features: []string{
							"Unlimited Kubernetes nodes, clusters & cloud accounts",
							"Enterprise BYOC Data Plane over outbound opsway-relay",
							"Zero inbound cluster firewall rules required",
							"Automated rightsizing workflows & multi-year FinOps audit",
						},
					},
				},
			},
			{
				Product:     entities.ProductSecurity,
				Name:        "Opsway Runtime Security",
				Description: "Runtime-reachable CVE prioritization, Git repository secret & IaC scanning, Kubernetes posture scoring, and automated remediation.",
				Subdomain:   "https://security.opsway.eu",
				Tiers: []CatalogAddonTier{
					{
						Tier:         entities.EntitlementTierFree,
						Name:         "Security Free",
						Price:        0,
						Currency:     "eur",
						LookupKey:    "addon_security_free",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductSecurity, entities.EntitlementTierFree),
						QuotaUnit:    "findings",
						Summary:      "250 findings · Posture score · Runtime reachability",
						Features: []string{
							"Up to 250 tracked security findings",
							"0–100 live workspace security posture score",
							"Runtime-reachable CVE prioritization",
							"MCP federation for Autonomous Security triage",
						},
					},
					{
						Tier:         entities.EntitlementTierPro,
						Name:         "Security Pro",
						Price:        35,
						Currency:     "eur",
						LookupKey:    "addon_security_pro",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductSecurity, entities.EntitlementTierPro),
						QuotaUnit:    "findings",
						Summary:      "5,000 findings · Secret & K8s posture · Fix tracking",
						Features: []string{
							"Up to 5,000 tracked CVEs, secrets & K8s misconfigs",
							"CI/CD & cluster scanner webhook ingestion",
							"Change Intelligence & Runbook remediation links",
							"90-day security posture audit history",
						},
					},
					{
						Tier:         entities.EntitlementTierScale,
						Name:         "Security Scale",
						Price:        119,
						Currency:     "eur",
						LookupKey:    "addon_security_scale",
						MonthlyQuota: entities.DefaultMonthlyQuota(entities.ProductSecurity, entities.EntitlementTierScale),
						QuotaUnit:    "findings",
						Summary:      "Unlimited findings · BYOC Data Plane · Compliance posture",
						Features: []string{
							"Unlimited findings across all repos & clusters",
							"Enterprise BYOC Data Plane over outbound opsway-relay",
							"SOC2 / ISO27001 / NIS2 continuous posture evidence",
							"Dedicated Autonomous Agent vulnerability patching",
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
