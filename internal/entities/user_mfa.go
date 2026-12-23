package entities

import "time"

// UserMFA holds a user's TOTP enrolment. The secret is encrypted at rest and
// recovery codes are stored as bcrypt hashes; used codes are removed.
type UserMFA struct {
	ID              uint
	UserID          uint     `gorm:"uniqueIndex;not null"`
	SecretEncrypted string   `gorm:"type:text;not null"`
	Enabled         bool     `gorm:"not null;default:false"`
	RecoveryHashes  []string `gorm:"serializer:json;type:text"`
	LastUsedStep    int64    `gorm:"not null;default:0"`
	EnabledAt       *time.Time

	CreatedAt time.Time
	UpdatedAt time.Time
}

func (UserMFA) TableName() string {
	return "user_mfa"
}
