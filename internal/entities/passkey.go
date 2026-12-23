package entities

import "time"

// Passkey is a WebAuthn credential a user can sign in with.
type Passkey struct {
	ID           uint
	UserID       uint   `gorm:"index;not null"`
	CredentialID []byte `gorm:"uniqueIndex;not null"`
	// Credential is the go-webauthn Credential as JSON (public key, flags, sign count).
	Credential []byte `gorm:"type:jsonb;not null"`
	Name       string `gorm:"type:text"`
	LastUsedAt *time.Time

	CreatedAt time.Time
	UpdatedAt time.Time
}

func (Passkey) TableName() string {
	return "passkeys"
}
