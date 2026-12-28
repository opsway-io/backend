package entities

import (
	"strings"
	"time"
)

type APIKey struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	TeamID         uint       `gorm:"index;not null" json:"teamId"`
	Name           string     `gorm:"not null" json:"name"`
	Prefix         string     `gorm:"default:''" json:"prefix"`
	KeyHash        string     `gorm:"not null" json:"-"`
	Scopes         []string   `gorm:"serializer:json" json:"scopes"`
	AppID          string     `gorm:"default:''" json:"appId,omitempty"`
	AllowedOrigins []string   `gorm:"serializer:json" json:"allowedOrigins,omitempty"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt     *time.Time `json:"lastUsedAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
}

func (APIKey) TableName() string {
	return "api_keys"
}

// IsClientIngestOnly reports whether the key is a publishable write-only client token.
func (k *APIKey) IsClientIngestOnly() bool {
	if k == nil || len(k.Scopes) == 0 {
		return false
	}
	for _, s := range k.Scopes {
		if strings.ToLower(strings.TrimSpace(s)) != "client_ingest" {
			return false
		}
	}
	return true
}
