package entities

import (
	"time"
)

// WorkspaceAuditLog records security- and billing-relevant mutations across a team workspace.
type WorkspaceAuditLog struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	TeamID     uint      `gorm:"index;not null" json:"teamId"`
	UserID     *uint     `gorm:"index" json:"userId,omitempty"`
	ActorEmail string    `gorm:"size:255" json:"actorEmail,omitempty"`
	Action     string    `gorm:"size:128;index;not null" json:"action"`
	Resource   string    `gorm:"size:64;not null" json:"resource"`
	ResourceID string    `gorm:"size:128" json:"resourceId,omitempty"`
	Details    string    `gorm:"type:text" json:"details,omitempty"`
	IPAddress  string    `gorm:"size:64" json:"ipAddress,omitempty"`
	CreatedAt  time.Time `gorm:"index" json:"createdAt"`
}

func (WorkspaceAuditLog) TableName() string {
	return "workspace_audit_logs"
}
