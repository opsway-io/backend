package entities

import (
	"strings"
	"time"
)

type DataPlaneMode string

const (
	// DataPlaneModeManagedSaaS routes traffic to Opsway-hosted multi-tenant infrastructure (Model 1).
	DataPlaneModeManagedSaaS DataPlaneMode = "managed_saas"
	// DataPlaneModeBYOCTunnel routes traffic over an outbound reverse tunnel to the customer's VPC/cluster (Model 2).
	DataPlaneModeBYOCTunnel DataPlaneMode = "byoc_tunnel"
)

func NormalizeDataPlaneMode(raw string) DataPlaneMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(DataPlaneModeBYOCTunnel), "byoc", "tunnel":
		return DataPlaneModeBYOCTunnel
	default:
		return DataPlaneModeManagedSaaS
	}
}

// SupportedDataPlaneProducts returns the canonical Opsway products that support
// dual-mode deployment (Model 1 Managed SaaS + Model 2 BYOC Data Plane).
func SupportedDataPlaneProducts() []ProductSlug {
	return []ProductSlug{
		ProductLogSearch,
		ProductMonitoring,
		ProductPantomath,
		ProductManagedAgent,
		ProductTraces,
		ProductIncidents,
		ProductRunbooks,
		ProductChanges,
		ProductClusters,
		ProductLLM,
		ProductFinOps,
		ProductSecurity,
		ProductBaaS,
	}
}

// IsSupportedDataPlaneProduct checks whether the given product slug can configure a BYOC data plane.
func IsSupportedDataPlaneProduct(product ProductSlug) bool {
	for _, p := range SupportedDataPlaneProducts() {
		if p == product {
			return true
		}
	}
	return false
}

// TeamDataPlane tracks per-team, per-product deployment mode and outbound reverse-tunnel credentials.
type TeamDataPlane struct {
	ID              uint          `gorm:"primaryKey" json:"id"`
	TeamID          uint          `gorm:"uniqueIndex:idx_team_product_dp;not null" json:"teamId"`
	Product         ProductSlug   `gorm:"uniqueIndex:idx_team_product_dp;not null" json:"product"`
	Mode            DataPlaneMode `gorm:"not null;default:'managed_saas'" json:"mode"`
	DisplayName     string        `gorm:"size:255" json:"displayName"`
	Region          string        `gorm:"size:128" json:"region"`
	TokenPrefix     string        `gorm:"size:32" json:"tokenPrefix,omitempty"`
	TokenHash       string        `gorm:"uniqueIndex;size:128" json:"-"`
	Status          string        `gorm:"size:32;not null;default:'disconnected'" json:"status"`
	AgentVersion    string        `gorm:"size:64" json:"agentVersion,omitempty"`
	LastConnectedAt *time.Time    `json:"lastConnectedAt,omitempty"`
	LastHeartbeatAt *time.Time    `json:"lastHeartbeatAt,omitempty"`
	CreatedAt       time.Time     `gorm:"index" json:"createdAt"`
	UpdatedAt       time.Time     `gorm:"index" json:"updatedAt"`
}

func (TeamDataPlane) TableName() string {
	return "team_data_planes"
}
