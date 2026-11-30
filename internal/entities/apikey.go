package entities

import (
	"time"
)

type APIKey struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	TeamID     uint       `gorm:"index;not null" json:"teamId"`
	Name       string     `gorm:"not null" json:"name"`
	Prefix     string     `gorm:"default:''" json:"prefix"`
	KeyHash    string     `gorm:"not null" json:"-"`
	Scopes     []string   `gorm:"serializer:json" json:"scopes"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

func (APIKey) TableName() string {
	return "api_keys"
}
