package entities

import (
	"encoding/json"
	"strings"
	"time"
)

type ChangeEvent struct {
	ID              uint      `gorm:"primaryKey" json:"id"`
	TeamID          uint      `gorm:"index;not null" json:"teamId"`
	ServiceName     string    `gorm:"size:128;index;not null" json:"serviceName"`
	Environment     string    `gorm:"size:32;index;not null;default:'production'" json:"environment"`
	Kind            string    `gorm:"size:32;index;not null;default:'DEPLOYMENT'" json:"kind"` // DEPLOYMENT | PR_MERGE | FLUX_SYNC | TERRAFORM_APPLY | FEATURE_FLAG | CONFIG_CHANGE
	Title           string    `gorm:"size:255;not null" json:"title"`
	Description     string    `gorm:"type:text" json:"description,omitempty"`
	Author          string    `gorm:"size:128" json:"author,omitempty"`
	Repository      string    `gorm:"size:255" json:"repository,omitempty"`
	CommitSHA       string    `gorm:"size:64;index" json:"commitSha,omitempty"`
	PRURL           string    `gorm:"size:512" json:"prUrl,omitempty"`
	Version         string    `gorm:"size:64" json:"version,omitempty"`
	RiskScore       int       `gorm:"not null;default:0" json:"riskScore"`
	RiskLevel       string    `gorm:"size:16;index;not null;default:'LOW'" json:"riskLevel"` // LOW | MEDIUM | HIGH | CRITICAL
	Status          string    `gorm:"size:32;index;not null;default:'DEPLOYED'" json:"status"` // PLANNED | IN_PROGRESS | DEPLOYED | ROLLED_BACK | FAILED
	FilesChanged    int       `gorm:"not null;default:0" json:"filesChanged"`
	LinesChanged    int       `gorm:"not null;default:0" json:"linesChanged"`
	BlastRadiusJSON string    `gorm:"type:text;not null;default:'[]'" json:"-"`
	OccurredAt      time.Time `gorm:"index;not null" json:"occurredAt"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`

	BlastRadius []string `gorm:"-" json:"blastRadius"`
}

func (c *ChangeEvent) Hydrate() {
	var br []string
	_ = json.Unmarshal([]byte(c.BlastRadiusJSON), &br)
	if br == nil {
		br = []string{}
	}
	c.BlastRadius = br
}

// ComputeRiskScore calculates a deterministic 0-100 change risk score and risk level.
func (c *ChangeEvent) ComputeRiskScore() {
	score := 10
	env := strings.ToLower(strings.TrimSpace(c.Environment))
	if env == "production" || env == "prod" {
		score += 25
	} else if env == "staging" {
		score += 10
	}

	kind := strings.ToUpper(strings.TrimSpace(c.Kind))
	if kind == "TERRAFORM_APPLY" || kind == "CONFIG_CHANGE" {
		score += 20
	} else if kind == "FLUX_SYNC" || kind == "DEPLOYMENT" {
		score += 10
	}

	text := strings.ToLower(c.Title + " " + c.Description)
	for _, kw := range []string{"migration", "schema", "database", "auth", "billing", "ingress", "tls", "secret", "delete", "drop"} {
		if strings.Contains(text, kw) {
			score += 15
			break
		}
	}

	if c.FilesChanged >= 20 || c.LinesChanged >= 500 {
		score += 20
	} else if c.FilesChanged >= 8 || c.LinesChanged >= 150 {
		score += 10
	}

	if len(c.BlastRadius) >= 3 {
		score += 15
	} else if len(c.BlastRadius) >= 1 {
		score += 5
	}

	if score > 100 {
		score = 100
	}
	c.RiskScore = score
	switch {
	case score >= 75:
		c.RiskLevel = "CRITICAL"
	case score >= 55:
		c.RiskLevel = "HIGH"
	case score >= 35:
		c.RiskLevel = "MEDIUM"
	default:
		c.RiskLevel = "LOW"
	}
}
