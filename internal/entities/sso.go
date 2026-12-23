package entities

import "time"

// TeamSSOConfig is a team's OIDC identity provider.
type TeamSSOConfig struct {
	ID       uint
	TeamID   uint   `gorm:"uniqueIndex;not null"`
	Issuer   string `gorm:"type:text;not null"`
	ClientID string `gorm:"type:text;not null"`
	// ClientSecretSealed is the client secret encrypted with the Hub secret.
	ClientSecretSealed string `gorm:"type:text"`
	Enabled            bool   `gorm:"not null;default:false"`
	// Enforced blocks password, social and passkey sign-in for users in the
	// team's verified domains; team owners keep them as a break-glass path.
	Enforced    bool     `gorm:"not null;default:false"`
	DefaultRole TeamRole `gorm:"type:text;not null;default:'MEMBER'"`
	// SCIMTokenHash is the SHA-256 of the team's SCIM bearer token.
	SCIMTokenHash string `gorm:"type:text;index"`

	CreatedAt time.Time
	UpdatedAt time.Time
}

func (TeamSSOConfig) TableName() string { return "team_sso_configs" }

// SSODomain is an email domain a team claims for SSO. It routes sign-ins
// only after a DNS TXT record proves the team controls it.
type SSODomain struct {
	ID         uint
	TeamID     uint   `gorm:"not null;uniqueIndex:idx_sso_domain_team"`
	Domain     string `gorm:"type:text;not null;uniqueIndex:idx_sso_domain_team"`
	Token      string `gorm:"type:text;not null"`
	VerifiedAt *time.Time
	// VerifiedDomain is set on verification; its unique index keeps two teams
	// from both verifying one domain (NULL while unverified).
	VerifiedDomain *string `gorm:"type:text;uniqueIndex"`

	CreatedAt time.Time
}

func (SSODomain) TableName() string { return "sso_domains" }

// SCIMInactiveUser records a user an IdP deactivated (removed from the team),
// so SCIM can still return them as active=false and reactivate them.
type SCIMInactiveUser struct {
	TeamID    uint `gorm:"primaryKey;autoIncrement:false"`
	UserID    uint `gorm:"primaryKey;autoIncrement:false"`
	CreatedAt time.Time
}

func (SCIMInactiveUser) TableName() string { return "scim_inactive_users" }
