package entities

import (
	"errors"
	"regexp"
	"time"

	"gorm.io/gorm"
)

var (
	/*
		The regex allows:
		- lowercase letters
		- numbers
		- dashes
		it does not allow:
		- uppercase letters
		- underscores
		- spaces
		- special characters
		- empty string
		- two dashes in a row
		- a dash at the beginning or end
	*/
	NameFormatRegex = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

	ErrIllegalTeamNameFormat = errors.New("illegal name format")
)

type PaymentPlan string

const (
	PaymentPlanFree       PaymentPlan = "FREE"
	PaymentPlanPro        PaymentPlan = "PRO"
	PaymentPlanTeam       PaymentPlan = "TEAM" // Legacy alias for PRO
	PaymentPlanScale      PaymentPlan = "SCALE"
	PaymentPlanEnterprise PaymentPlan = "ENTERPRISE"
)

// NormalizePaymentPlan converts legacy "TEAM" to canonical "PRO".
func NormalizePaymentPlan(p PaymentPlan) PaymentPlan {
	switch NormalizeTier(string(p)) {
	case EntitlementTierEnterprise:
		return PaymentPlanEnterprise
	case EntitlementTierScale:
		return PaymentPlanScale
	case EntitlementTierPro:
		return PaymentPlanPro
	default:
		return PaymentPlanFree
	}
}

type Team struct {
	ID                       uint
	Name                     string      `gorm:"uniqueIndex;not null"`
	DisplayName              *string     `gorm:"index"`
	PaymentPlan              PaymentPlan `gorm:"default:FREE;not null"`
	StripeCustomerID         *string     `gorm:"index"`
	AllowOverage             bool        `gorm:"not null;default:false" json:"allowOverage"`
	OverageSpendCapCents     *int        `json:"overageSpendCapCents,omitempty"`
	SlackWebhookURL          *string     `gorm:"type:text"`
	DiscordWebhookURL        *string     `gorm:"type:text"`
	TelegramChatID           *string     `gorm:"type:text"`
	DatadogWebhookURL        *string     `gorm:"type:text"`
	NewRelicWebhookURL       *string     `gorm:"type:text"`
	MicrosoftTeamsWebhookURL *string     `gorm:"type:text"`
	WebhookURL               *string     `gorm:"type:text"`
	WeeklyReportEnabled      *bool       `gorm:"default:true" json:"weeklyReportEnabled,omitempty"`
	LogRetentionDays         *int        `json:"logRetentionDays,omitempty"`
	LogColdRetentionDays     *int        `json:"logColdRetentionDays,omitempty"`
	MonitoringRetentionDays  *int        `json:"monitoringRetentionDays,omitempty"`
	AgentRetentionDays       *int        `json:"agentRetentionDays,omitempty"`
	LogRedactPII             *bool       `gorm:"default:true" json:"logRedactPii,omitempty"`
	LogRedactCustomPatterns  []string    `gorm:"serializer:json" json:"logRedactCustomPatterns,omitempty"`
	LogDropDebug             bool        `gorm:"not null;default:false" json:"logDropDebug"`
	LogDropHealthchecks      bool        `gorm:"not null;default:false" json:"logDropHealthchecks"`
	HasAvatar                bool

	Users        []User            `gorm:"many2many:team_users;constraint:OnDelete:CASCADE;"`
	Entitlements []TeamEntitlement `gorm:"foreignKey:TeamID;constraint:OnDelete:CASCADE;" json:"entitlements,omitempty"`
	Monitors     []Monitor         `gorm:"constraint:OnDelete:CASCADE"`
	Maintenance  []Maintenance     `gorm:"constraint:OnDelete:CASCADE"`
	Incidents    []Incident        `gorm:"constraint:OnDelete:CASCADE"`
	Changelogs   []Changelog       `gorm:"constraint:OnDelete:CASCADE"`
	Invitations  []TeamInvitation  `gorm:"constraint:OnDelete:CASCADE"`

	CreatedAt time.Time `gorm:"index"`
	UpdatedAt time.Time `gorm:"index"`
}

func (Team) TableName() string {
	return "teams"
}

// EffectiveProductTier resolves the effective per-product tier (FREE, PRO, or SCALE).
// When team entitlements are loaded, each product strictly uses its own entitlement row
// (preventing one product's subscription from leaking into another). When no entitlement
// rows are loaded (e.g. lightweight queries or legacy callers), falls back to PaymentPlan.
func (t *Team) EffectiveProductTier(prod ProductSlug) EntitlementTier {
	if t == nil {
		return EntitlementTierFree
	}
	if len(t.Entitlements) > 0 {
		for _, ent := range t.Entitlements {
			if ent.Product == prod {
				return NormalizeProductTier(string(ent.Tier))
			}
		}
		return EntitlementTierFree
	}
	return NormalizeProductTier(string(t.PaymentPlan))
}

// HasPaidProduct returns true if the team has at least one paid product (PRO/SCALE)
// or the Enterprise Platform add-on.
func (t *Team) HasPaidProduct() bool {
	if t == nil {
		return false
	}
	for _, ent := range t.Entitlements {
		if IsPaidTier(ent.Tier) {
			return true
		}
	}
	return IsPaidTier(NormalizeTier(string(t.PaymentPlan)))
}

// HasEnterprisePlatform returns true if the team has the workspace-level Enterprise
// Platform add-on (BYOC Data Plane, SSO/SAML, audit export, priority 24/7 support).
func (t *Team) HasEnterprisePlatform() bool {
	if t == nil {
		return false
	}
	for _, ent := range t.Entitlements {
		if ent.Product == ProductPlatform && NormalizeTier(string(ent.Tier)) == EntitlementTierEnterprise && ent.Enabled {
			return true
		}
	}
	return NormalizeTier(string(t.PaymentPlan)) == EntitlementTierEnterprise
}

// HighestProductTier returns the highest tier across all loaded product entitlements
// (falling back to PaymentPlan if entitlements aren't loaded).
func (t *Team) HighestProductTier() EntitlementTier {
	if t == nil {
		return EntitlementTierFree
	}
	if len(t.Entitlements) == 0 {
		return NormalizeProductTier(string(t.PaymentPlan))
	}
	best := EntitlementTierFree
	for _, ent := range t.Entitlements {
		if !IsValidProduct(ent.Product) {
			continue
		}
		tier := NormalizeProductTier(string(ent.Tier))
		if TierRank(tier) > TierRank(best) {
			best = tier
		}
	}
	return best
}

func (t *Team) GetMonitorLimit() int {
	return DefaultMonthlyQuota(ProductMonitoring, t.EffectiveProductTier(ProductMonitoring))
}

func (t *Team) GetTeamMemberLimit() int {
	return DefaultTeamMemberLimit(EntitlementTierFree)
}

func (t *Team) GetStatusPageLimit() int {
	return DefaultStatusPageLimit(t.EffectiveProductTier(ProductMonitoring))
}

func (t *Team) GetManagedInvestigationLimit() int {
	return DefaultMonthlyQuota(ProductManagedAgent, t.EffectiveProductTier(ProductManagedAgent))
}

func (t *Team) GetAgentTokenLimitPerRun() int {
	return AgentTokenLimitPerRun(t.EffectiveProductTier(ProductManagedAgent))
}

func (t *Team) GetAgentMonthlyTokenLimit() int {
	return AgentMonthlyTokenLimit(t.EffectiveProductTier(ProductManagedAgent))
}

func (t *Team) GetAgentTriggerRuleLimit() int {
	return AgentTriggerRuleLimit(t.EffectiveProductTier(ProductManagedAgent))
}

func (t *Team) GetMCPGatewayRateLimitPerMin() int {
	return MCPGatewayRateLimitPerMin(t.HighestProductTier())
}

func (t *Team) GetPantomathRepoLimit() int {
	return PantomathRepoLimit(t.EffectiveProductTier(ProductPantomath))
}

func (t *Team) GetPantomathVectorChunkLimit() int {
	return PantomathVectorChunkLimit(t.EffectiveProductTier(ProductPantomath))
}

func (t *Team) GetMinMonitorFrequencySeconds() uint64 {
	return MinMonitorFrequencySeconds(t.EffectiveProductTier(ProductMonitoring))
}

func (t *Team) GetMaxMonitorSteps() int {
	return MaxMonitorSteps(t.EffectiveProductTier(ProductMonitoring))
}

func (t *Team) GetMaxConcurrentInvestigations() int {
	return MaxConcurrentInvestigations(t.EffectiveProductTier(ProductManagedAgent))
}

func (t *Team) MaxEntitlementTier() EntitlementTier {
	if t.HasEnterprisePlatform() {
		return EntitlementTierEnterprise
	}
	return t.HighestProductTier()
}

func DefaultLogRetentionDays(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 90
	case EntitlementTierPro:
		return 30
	default:
		return 7
	}
}

func MaxLogRetentionDays(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 365
	case EntitlementTierPro:
		return 30
	default:
		return 7
	}
}

func DefaultLogColdRetentionDays(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 90
	case EntitlementTierPro:
		return 30
	default:
		return 14
	}
}

func (t *Team) EffectiveLogRetentionDays(tier EntitlementTier) int {
	maxDays := MaxLogRetentionDays(tier)
	if t == nil || t.LogRetentionDays == nil || *t.LogRetentionDays <= 0 {
		return DefaultLogRetentionDays(tier)
	}
	if *t.LogRetentionDays > maxDays {
		return maxDays
	}
	return *t.LogRetentionDays
}

func (t *Team) EffectiveLogColdRetentionDays(tier EntitlementTier) int {
	maxDays := MaxLogRetentionDays(tier)
	if maxDays < 14 {
		maxDays = 14
	}
	if t == nil || t.LogColdRetentionDays == nil || *t.LogColdRetentionDays <= 0 {
		return DefaultLogColdRetentionDays(tier)
	}
	if *t.LogColdRetentionDays > maxDays {
		return maxDays
	}
	return *t.LogColdRetentionDays
}

// MaxLogColdSpilloverBytesPerDay caps daily cold-spillover disk usage per tenant
// based on their Log Search plan tier so Free/Pro tiers cannot exhaust storage.
func MaxLogColdSpilloverBytesPerDay(tier EntitlementTier) int64 {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 500 * 1024 * 1024 // 500 MB/day
	case EntitlementTierPro:
		return 100 * 1024 * 1024 // 100 MB/day
	default:
		return 10 * 1024 * 1024 // 10 MB/day
	}
}

func DefaultMonitoringRetentionDays(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 90
	case EntitlementTierPro:
		return 30
	default:
		return 7
	}
}

func MaxMonitoringRetentionDays(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 365
	case EntitlementTierPro:
		return 30
	default:
		return 7
	}
}

func (t *Team) EffectiveMonitoringRetentionDays(tier EntitlementTier) int {
	maxDays := MaxMonitoringRetentionDays(tier)
	if t == nil || t.MonitoringRetentionDays == nil || *t.MonitoringRetentionDays <= 0 {
		return DefaultMonitoringRetentionDays(tier)
	}
	if *t.MonitoringRetentionDays > maxDays {
		return maxDays
	}
	return *t.MonitoringRetentionDays
}

func DefaultAgentRetentionDays(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 180
	case EntitlementTierPro:
		return 90
	default:
		return 14
	}
}

func MaxAgentRetentionDays(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 365
	case EntitlementTierPro:
		return 90
	default:
		return 14
	}
}

func (t *Team) EffectiveAgentRetentionDays(tier EntitlementTier) int {
	maxDays := MaxAgentRetentionDays(tier)
	if t == nil || t.AgentRetentionDays == nil || *t.AgentRetentionDays <= 0 {
		return DefaultAgentRetentionDays(tier)
	}
	if *t.AgentRetentionDays > maxDays {
		return maxDays
	}
	return *t.AgentRetentionDays
}

// MaxPantomathVectorChunksForTier returns the per-product vector chunk cap for a given tier.
func MaxPantomathVectorChunksForTier(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 100000
	case EntitlementTierPro:
		return 25000
	default:
		return 2500
	}
}

func (t *Team) IsLogRedactPII() bool {
	if t == nil || t.LogRedactPII == nil {
		return true
	}
	return *t.LogRedactPII
}

func (t *Team) IsWeeklyReportEnabled() bool {
	if t == nil || t.WeeklyReportEnabled == nil {
		return true
	}
	return *t.WeeklyReportEnabled
}

func EntitlementTierRank(tier EntitlementTier) int {
	switch NormalizeTier(string(tier)) {
	case EntitlementTierScale, EntitlementTierEnterprise:
		return 3
	case EntitlementTierPro:
		return 2
	default:
		return 1
	}
}

func (t *Team) BeforeCreate(tx *gorm.DB) (err error) {
	if ok := checkTeamNameFormat(t.Name); !ok {
		return ErrIllegalTeamNameFormat
	}

	return nil
}

func (t *Team) BeforeUpdate(tx *gorm.DB) (err error) {
	if t.Name == "" {
		return nil
	}

	if ok := checkTeamNameFormat(t.Name); !ok {
		return ErrIllegalTeamNameFormat
	}

	return nil
}

func checkTeamNameFormat(name string) bool {
	return NameFormatRegex.MatchString(name)
}

type TeamRole string

const (
	TeamRoleOwner  TeamRole = "OWNER"
	TeamRoleAdmin  TeamRole = "ADMIN"
	TeamRoleMember TeamRole = "MEMBER"
)

func (r TeamRole) IsValid() bool {
	switch r {
	case TeamRoleOwner, TeamRoleAdmin, TeamRoleMember:
		return true
	default:
		return false
	}
}

func TeamRoleFrom(source any) (TeamRole, error) {
	s, ok := source.(string)
	if !ok {
		return "", errors.New("invalid team role type, must be string")
	}

	switch s {
	case "OWNER":
		return TeamRoleOwner, nil
	case "ADMIN":
		return TeamRoleAdmin, nil
	case "MEMBER":
		return TeamRoleMember, nil
	default:
		return "", errors.New("invalid team role")
	}
}

type TeamUser struct {
	UserID uint `gorm:"primaryKey;autoIncrement:false"`
	TeamID uint `gorm:"primaryKey;autoIncrement:false"`

	Role TeamRole `gorm:"index"`

	UpdatedAt time.Time
	CreatedAt time.Time
}

func (TeamUser) TableName() string {
	return "team_users"
}

func (tu *TeamUser) BeforeSave(tx *gorm.DB) error {
	if !tu.Role.IsValid() {
		return errors.New("invalid team role")
	}
	return nil
}

type TeamInvitation struct {
	ID        uint     `gorm:"primaryKey"`
	TeamID    uint     `gorm:"index;not null"`
	Email     string   `gorm:"index;not null"`
	Role      TeamRole `gorm:"not null"`
	Token     string   `gorm:"uniqueIndex;not null"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (TeamInvitation) TableName() string {
	return "team_invitations"
}

func (ti *TeamInvitation) BeforeSave(tx *gorm.DB) error {
	if !ti.Role.IsValid() {
		return errors.New("invalid team role")
	}
	return nil
}
