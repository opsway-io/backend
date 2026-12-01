package authentication

import (
	"github.com/golang-jwt/jwt/v5"
)

type AccessClaims struct {
	jwt.RegisteredClaims
	Type string `json:"type"`
}

type RefreshClaims struct {
	jwt.RegisteredClaims
	Type string `json:"type"`
}

type ProductEntitlementClaim struct {
	Enabled bool   `json:"enabled"`
	Tier    string `json:"tier"`
}

// ProductSessionClaims is the canonical RS256 JWT issued by Opsway Hub and verified
// statelessly by every standalone product backend (Monitoring, Log Search, Agent Context,
// Autonomous Agents) using Hub's /.well-known/jwks.json endpoint.
type ProductSessionClaims struct {
	jwt.RegisteredClaims
	Type            string                             `json:"type"`
	UserID          uint                               `json:"user_id"`
	TeamID          uint                               `json:"team_id"`
	TenantID        string                             `json:"tenant_id"`
	Role            string                             `json:"role"`
	Plan            string                             `json:"plan"`
	IsPlatformOwner bool                               `json:"is_platform_owner"`
	Entitlements    map[string]ProductEntitlementClaim `json:"entitlements"`
	PlatformVisible []string                           `json:"platform_visible"`
}
