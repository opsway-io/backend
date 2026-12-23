package entities

import "time"

// PushSubscription is one browser's Web Push subscription for a user.
type PushSubscription struct {
	ID        uint
	UserID    uint   `gorm:"index;not null"`
	Endpoint  string `gorm:"type:text;uniqueIndex;not null"`
	P256dh    string `gorm:"type:text;not null"`
	Auth      string `gorm:"type:text;not null"`
	UserAgent string `gorm:"type:text"`

	CreatedAt time.Time
	UpdatedAt time.Time
}

func (PushSubscription) TableName() string {
	return "push_subscriptions"
}
