package hubsdk

import (
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type EntitlementClaim struct {
	Enabled bool   `json:"enabled"`
	Tier    string `json:"tier"`
}

type ProductSessionClaims struct {
	jwt.RegisteredClaims
	Type            string                      `json:"type"`
	UserID          uint                        `json:"user_id"`
	TeamID          uint                        `json:"team_id"`
	TenantID        string                      `json:"tenant_id"`
	Role            string                      `json:"role"`
	Plan            string                      `json:"plan"`
	IsPlatformOwner bool                        `json:"is_platform_owner"`
	Entitlements    map[string]EntitlementClaim `json:"entitlements"`
	PlatformVisible []string                    `json:"platform_visible"`
}

type Identity struct {
	AuthMethod      string // "jwt" | "api_key" | "internal"
	UserID          uint
	TeamID          uint
	TenantID        string
	Role            string
	Plan            string
	IsPlatformOwner bool
	Scopes          []string
	AppID           string
	AllowedOrigins  []string
	Entitlements    map[string]EntitlementClaim
	PlatformVisible []string
}

func (id *Identity) HasProductAccess(product string) bool {
	if id == nil {
		return false
	}
	if id.AuthMethod == "internal" || id.IsPlatformOwner {
		return true
	}
	if len(id.Entitlements) > 0 {
		ent, ok := id.Entitlements[product]
		return ok && ent.Enabled
	}
	return false
}

func (id *Identity) HasScope(required string) bool {
	if id == nil {
		return false
	}
	if id.AuthMethod != "api_key" {
		return true
	}
	for _, s := range id.Scopes {
		if s == "all" || s == "admin" || s == required {
			return true
		}
	}
	return false
}

// IsClientIngestOnly reports whether this identity comes from a publishable
// write-only client token (opsway_pub_...) restricted to client ingestion endpoints.
func (id *Identity) IsClientIngestOnly() bool {
	if id == nil || id.AuthMethod != "api_key" {
		return false
	}
	return isClientIngestScopes(id.Scopes)
}

func isClientIngestScopes(scopes []string) bool {
	if len(scopes) == 0 {
		return false
	}
	for _, s := range scopes {
		if s != "client_ingest" {
			return false
		}
	}
	return true
}

type ValidateAPIKeyResponse struct {
	Valid          bool                        `json:"valid"`
	TeamID         uint                        `json:"teamId"`
	Tenant         string                      `json:"tenant"`
	Scopes         []string                    `json:"scopes"`
	AppID          string                      `json:"appId,omitempty"`
	AllowedOrigins []string                    `json:"allowedOrigins,omitempty"`
	Entitlements   map[string]EntitlementClaim `json:"entitlements"`
}

func (v *ValidateAPIKeyResponse) IsClientIngestOnly() bool {
	return v != nil && isClientIngestScopes(v.Scopes)
}

type QuotaStateResponse struct {
	TeamID                  uint                   `json:"teamId"`
	Tenant                  string                 `json:"tenant"`
	Product                 string                 `json:"product"`
	State                   string                 `json:"state"` // NORMAL | WARNING | GRACE | THROTTLED | OVERAGE_BILLING
	Limits                  map[string]interface{} `json:"limits"`
	AllowedProducts         []string               `json:"allowedProducts,omitempty"`
	ScheduledDeleteProducts []string               `json:"scheduledDeleteProducts,omitempty"`
}

// ProductUsageSnapshot is the canonical pull contract exposed by every product at
// GET /v1/internal/usage?tenant=team_<id>&from=<RFC3339>&to=<RFC3339>.
type ProductUsageSnapshot struct {
	Product      string                   `json:"product"`
	Tenant       string                   `json:"tenant"`
	TeamID       uint                     `json:"teamId"`
	UsedQuotas   map[string]float64       `json:"usedQuotas"`
	Stats        map[string]int64         `json:"stats"`
	DailySeries  []DailyProductMetric     `json:"dailySeries"`
	TopConsumers []map[string]interface{} `json:"topConsumers"`
	// Breakdowns holds additional ranked lists keyed by dimension, e.g.
	// "triggers" for agents (rows with name, runs, tokens, avgDurationMs).
	Breakdowns map[string][]map[string]interface{} `json:"breakdowns,omitempty"`
}

type DailyProductMetric struct {
	Date    string           `json:"date"`
	Metrics map[string]int64 `json:"metrics"`
}

type UsageIngestPayload struct {
	TeamID  uint             `json:"teamId,omitempty"`
	Tenant  string           `json:"tenant,omitempty"`
	Product string           `json:"product"`
	Metrics map[string]int64 `json:"metrics"`
}

type NotificationEnvelope struct {
	TeamID              uint   `json:"teamId,omitempty"`
	Tenant              string `json:"tenant,omitempty"`
	Product             string `json:"product"`
	EventType           string `json:"eventType"`
	Severity            string `json:"severity"`
	Title               string `json:"title"`
	Body                string `json:"body"`
	URL                 string `json:"url,omitempty"`
	UseTeamIntegrations bool   `json:"useTeamIntegrations"`
	TargetUserIDs       []uint `json:"targetUserIds,omitempty"`
	// TargetChannels are the channels used for TargetUserIDs ("email",
	// "sms", "voice"). Empty means email.
	TargetChannels []string               `json:"targetChannels,omitempty"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
}

type TeamMember struct {
	ID          uint    `json:"id"`
	Name        string  `json:"name"`
	DisplayName *string `json:"displayName,omitempty"`
	Email       string  `json:"email"`
	PhoneNumber *string `json:"phoneNumber,omitempty"`
	Role        string  `json:"role"`
	// NotificationRules are the user's paging preferences from Hub account
	// settings: notify on Channel after Delay minutes.
	NotificationRules []NotificationRule `json:"notificationRules,omitempty"`
}

// NotificationRule is one step of a user's personal paging preferences.
type NotificationRule struct {
	Channel string `json:"channel"`
	Delay   int    `json:"delay"`
}

type LifecycleEvent struct {
	Type      string                 `json:"type"`
	TeamID    uint                   `json:"teamId,omitempty"`
	Tenant    string                 `json:"tenant,omitempty"`
	UserID    uint                   `json:"userId,omitempty"`
	Product   string                 `json:"product,omitempty"`
	KeyPrefix string                 `json:"keyPrefix,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	Timestamp time.Time              `json:"timestamp"`
}

type AgentEventPayload struct {
	TeamID         uint                   `json:"teamId"`
	Product        string                 `json:"product"`
	TriggerType    string                 `json:"triggerType"`
	TriggerRuleID  *uint                  `json:"triggerRuleId,omitempty"`
	TriggerSource  string                 `json:"triggerSource,omitempty"`
	ServiceName    string                 `json:"serviceName"`
	Title          string                 `json:"title"`
	Summary        string                 `json:"summary"`
	UserPrompt     string                 `json:"userPrompt,omitempty"`
	IncidentID     *uint                  `json:"incidentId,omitempty"`
	MonitorID      *uint                  `json:"monitorId,omitempty"`
	CreateIncident bool                   `json:"createIncident,omitempty"`
	Force          bool                   `json:"force,omitempty"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
}
