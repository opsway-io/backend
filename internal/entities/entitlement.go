package entities

import (
	"strings"
	"time"
)

type ProductSlug string

const (
	ProductMonitoring   ProductSlug = "monitoring"
	ProductLogSearch    ProductSlug = "log_search"
	ProductPantomath    ProductSlug = "pantomath"
	ProductManagedAgent ProductSlug = "managed_agent"
	ProductTraces       ProductSlug = "traces"
	ProductIncidents    ProductSlug = "incidents"
	ProductRunbooks     ProductSlug = "runbooks"
	ProductChanges      ProductSlug = "changes"
	ProductClusters     ProductSlug = "clusters"
	ProductLLM          ProductSlug = "llm"
	ProductFinOps       ProductSlug = "finops"
	ProductSecurity     ProductSlug = "security"
	ProductBaaS         ProductSlug = "baas"
	ProductSchedule     ProductSlug = "schedule"
	ProductPlatform     ProductSlug = "platform"
	ProductWebhook      ProductSlug = "webhook"
)

type EntitlementTier string

const (
	EntitlementTierFree       EntitlementTier = "FREE"
	EntitlementTierPro        EntitlementTier = "PRO"
	EntitlementTierScale      EntitlementTier = "SCALE"
	EntitlementTierEnterprise EntitlementTier = "ENTERPRISE"
)

type EntitlementSource string

const (
	EntitlementSourceProduct EntitlementSource = "PRODUCT"
	EntitlementSourceSuite   EntitlementSource = "SUITE"
	EntitlementSourceAddon   EntitlementSource = "ADDON"
)

// NormalizeTier maps legacy ("TEAM") and canonical ("FREE", "PRO", "SCALE", "ENTERPRISE")
// tier strings into a valid EntitlementTier.
func NormalizeTier(raw string) EntitlementTier {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "ENTERPRISE":
		return EntitlementTierEnterprise
	case "SCALE":
		return EntitlementTierScale
	case "PRO", "TEAM":
		return EntitlementTierPro
	default:
		return EntitlementTierFree
	}
}

// NormalizeProductTier maps a per-product tier string into one of FREE, PRO, or SCALE.
// Legacy "ENTERPRISE" product tiers map cleanly to SCALE.
func NormalizeProductTier(raw string) EntitlementTier {
	switch NormalizeTier(raw) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return EntitlementTierScale
	case EntitlementTierPro:
		return EntitlementTierPro
	default:
		return EntitlementTierFree
	}
}

// TierRank returns a numeric ordering for comparing tiers (FREE < PRO < SCALE/ENTERPRISE).
func TierRank(t EntitlementTier) int {
	switch NormalizeTier(string(t)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 2
	case EntitlementTierPro:
		return 1
	default:
		return 0
	}
}

// IsPaidTier returns true for any tier above FREE.
func IsPaidTier(t EntitlementTier) bool {
	return TierRank(t) > 0
}

type TeamEntitlement struct {
	ID                       uint              `gorm:"primaryKey" json:"id"`
	TeamID                   uint              `gorm:"uniqueIndex:idx_team_product;not null" json:"teamId"`
	Product                  ProductSlug       `gorm:"uniqueIndex:idx_team_product;not null" json:"product"`
	Tier                     EntitlementTier   `gorm:"not null;default:'FREE'" json:"tier"`
	Source                   EntitlementSource `gorm:"not null;default:'SUITE'" json:"source"`
	Enabled                  bool              `gorm:"not null;default:true" json:"enabled"`
	StripeSubscriptionItemID *string           `json:"stripeSubscriptionItemId,omitempty"`
	MonthlyQuota             int               `gorm:"not null;default:0" json:"monthlyQuota"`
	CurrentUsage             int               `gorm:"not null;default:0" json:"currentUsage"`
	UsageResetAt             *time.Time        `json:"usageResetAt,omitempty"`
	CreatedAt                time.Time         `gorm:"index" json:"createdAt"`
	UpdatedAt                time.Time         `gorm:"index" json:"updatedAt"`
}

func (TeamEntitlement) TableName() string {
	return "team_entitlements"
}

// DefaultTeamMemberLimit returns -1 (unlimited team members on all plans).
func DefaultTeamMemberLimit(_ EntitlementTier) int {
	return -1
}

func DefaultStatusPageLimit(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 5
	case EntitlementTierScale:
		return 25
	default:
		return 1
	}
}

func DefaultHeartbeatLimit(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 50
	case EntitlementTierScale:
		return 250
	default:
		return 5
	}
}

func DefaultEscalationPolicyLimit(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 5
	case EntitlementTierScale:
		return 25
	default:
		return 1
	}
}

func MinMonitorFrequencySeconds(tier EntitlementTier) uint64 {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 30
	case EntitlementTierScale:
		return 10
	default:
		return 60
	}
}

func MaxMonitorSteps(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 10
	case EntitlementTierScale:
		return 25
	default:
		return 3
	}
}

func AgentTokenLimitPerRun(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 100000
	case EntitlementTierScale:
		return 250000
	default:
		return 32000
	}
}

func AgentMonthlyTokenLimit(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 2000000
	case EntitlementTierScale:
		return 20000000
	default:
		return 100000
	}
}

func AgentTriggerRuleLimit(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 25
	case EntitlementTierScale:
		return 100
	default:
		return 3
	}
}

func MaxConcurrentInvestigations(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 3
	case EntitlementTierScale:
		return 10
	default:
		return 1
	}
}

func MCPGatewayRateLimitPerMin(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 300
	case EntitlementTierScale:
		return 1000
	default:
		return 60
	}
}

func PantomathRepoLimit(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 25
	case EntitlementTierScale:
		return 150
	default:
		return 3
	}
}

func PantomathVectorChunkLimit(tier EntitlementTier) int {
	switch NormalizeProductTier(string(tier)) {
	case EntitlementTierPro:
		return 250000
	case EntitlementTierScale:
		return 2000000
	default:
		return 25000
	}
}

func DefaultMonthlyQuota(product ProductSlug, tier EntitlementTier) int {
	norm := NormalizeProductTier(string(tier))
	switch product {
	case ProductMonitoring:
		switch norm {
		case EntitlementTierFree:
			return 5
		case EntitlementTierPro:
			return 50
		case EntitlementTierScale:
			return 250
		}
	case ProductLogSearch:
		switch norm {
		case EntitlementTierFree:
			return 1 // 1 GB / month
		case EntitlementTierPro:
			return 50 // 50 GB / month
		case EntitlementTierScale:
			return 500 // 500 GB / month (Managed SaaS; unlimited on BYOC)
		}
	case ProductManagedAgent:
		switch norm {
		case EntitlementTierFree:
			return 3 // 3 trial investigations / month
		case EntitlementTierPro:
			return 30 // 30 managed investigations / month
		case EntitlementTierScale:
			return 250 // 250 managed investigations / month
		}
	case ProductPantomath:
		switch norm {
		case EntitlementTierFree:
			return 1 // 1 indexed project
		case EntitlementTierPro:
			return 5 // 5 indexed projects
		case EntitlementTierScale:
			return 25 // 25 indexed projects (Managed SaaS; unlimited on BYOC)
		}
	case ProductTraces:
		switch norm {
		case EntitlementTierFree:
			return 500000 // 500K spans / month
		case EntitlementTierPro:
			return 10000000 // 10M spans / month
		case EntitlementTierScale:
			return 100000000 // 100M spans / month (Managed SaaS; unlimited on BYOC)
		}
	case ProductIncidents:
		switch norm {
		case EntitlementTierFree:
			return 25 // 25 incidents / month
		case EntitlementTierPro:
			return 250 // 250 incidents / month
		case EntitlementTierScale:
			return -1 // unlimited incidents
		}
	case ProductRunbooks:
		switch norm {
		case EntitlementTierFree:
			return 25 // 25 runbook executions / month
		case EntitlementTierPro:
			return 500 // 500 runbook executions / month
		case EntitlementTierScale:
			return -1 // unlimited executions
		}
	case ProductChanges:
		switch norm {
		case EntitlementTierFree:
			return 100 // 100 change events / month
		case EntitlementTierPro:
			return 2500 // 2,500 change events / month
		case EntitlementTierScale:
			return -1 // unlimited changes
		}
	case ProductClusters:
		switch norm {
		case EntitlementTierFree:
			return 5 // 5 Kubernetes nodes
		case EntitlementTierPro:
			return 50 // 50 Kubernetes nodes
		case EntitlementTierScale:
			return -1 // unlimited nodes
		}
	case ProductLLM:
		switch norm {
		case EntitlementTierFree:
			return 10000 // 10k LLM requests / month
		case EntitlementTierPro:
			return 500000 // 500k LLM requests / month
		case EntitlementTierScale:
			return -1 // unlimited requests
		}
	case ProductFinOps:
		switch norm {
		case EntitlementTierFree:
			return 10 // 10 tracked services
		case EntitlementTierPro:
			return 150 // 150 tracked services
		case EntitlementTierScale:
			return -1 // unlimited services
		}
	case ProductSecurity:
		switch norm {
		case EntitlementTierFree:
			return 250 // 250 tracked findings
		case EntitlementTierPro:
			return 5000 // 5,000 tracked findings
		case EntitlementTierScale:
			return -1 // unlimited findings
		}
	case ProductBaaS:
		switch norm {
		case EntitlementTierFree:
			return 1000 // 1,000 monthly active app users
		case EntitlementTierPro:
			return 25000 // 25,000 monthly active app users
		case EntitlementTierScale:
			return -1 // unlimited app users
		}
	case ProductPlatform:
		if NormalizeTier(string(tier)) == EntitlementTierEnterprise {
			return -1
		}
		return 0
	}
	return 0
}
