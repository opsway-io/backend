package entities

import (
	"time"

	"gorm.io/gorm"
)

type MonitorState int

const (
	MonitorStateInactive    MonitorState = 0
	MonitorStateActive      MonitorState = 1
	MonitorStateMaintenance MonitorState = 2
)

type Monitor struct {
	ID     uint `json:"id"`
	TeamID uint `gorm:"index;not null" json:"teamId"`

	State MonitorState `gorm:"not null;default:0" json:"state"`
	Name  string       `gorm:"index;not null" json:"name"`

	Settings  MonitorSettings `gorm:"not null;constraint:OnDelete:CASCADE" json:"settings"`
	Steps     []MonitorStep   `gorm:"constraint:OnDelete:CASCADE" json:"steps"`
	Incidents []Incident      `gorm:"constraint:OnDelete:CASCADE" json:"incidents"`

	CreatedAt time.Time `gorm:"index" json:"createdAt"`
	UpdatedAt time.Time `gorm:"index" json:"updatedAt"`
}

func (Monitor) TableName() string {
	return "monitors"
}

func (m *Monitor) GetStateString() string {
	switch m.State {
	case MonitorStateInactive:
		return "INACTIVE"
	case MonitorStateActive:
		return "ACTIVE"
	case MonitorStateMaintenance:
		return "MAINTENANCE"
	default:
		return "UNKNOWN"
	}
}

func (m *Monitor) SetStateString(state string) error {
	switch state {
	case "INACTIVE":
		m.State = MonitorStateInactive
	case "ACTIVE":
		m.State = MonitorStateActive
	case "MAINTENANCE":
		m.State = MonitorStateMaintenance
	}

	return nil
}

func GetMonitorStateEnumFromString(state string) MonitorState {
	switch state {
	case "INACTIVE":
		return MonitorStateInactive
	case "ACTIVE":
		return MonitorStateActive
	case "MAINTENANCE":
		return MonitorStateMaintenance
	default:
		return -1
	}
}

type MonitorSettings struct {
	ID        uint
	MonitorID uint `gorm:"uniqueIndex;not null"`

	Auth      MonitorSettingsAuth `gorm:"embedded;embeddedPrefix:auth_"`
	TLS       MonitorSettingsTLS  `gorm:"embedded;embeddedPrefix:tls_"`
	Frequency time.Duration       `gorm:"not null;serializer:timeDurationSeconds"`
	Locations []string            `gorm:"serializer:json"`

	LogSearchServices    []string `gorm:"serializer:json" json:"logSearchServices"`
	LogSearchQueryFilter *string  `json:"logSearchQueryFilter,omitempty"`
	InvestigationPolicy  string   `gorm:"not null;default:'AUTO'" json:"investigationPolicy"`

	TimeoutSeconds          *uint  `gorm:"default:null" json:"timeoutSeconds,omitempty"`
	RetryCount              *uint  `gorm:"default:null" json:"retryCount,omitempty"`
	FailureThreshold        *uint  `gorm:"default:null" json:"failureThreshold,omitempty"`
	RecoveryThreshold       *uint  `gorm:"default:null" json:"recoveryThreshold,omitempty"`
	ConsensusLocations      *uint  `gorm:"default:null" json:"consensusLocations,omitempty"`
	AnomalyDetectionEnabled *bool  `gorm:"default:null" json:"anomalyDetectionEnabled,omitempty"`
	AnomalySensitivity      string `gorm:"not null;default:'MEDIUM'" json:"anomalySensitivity"`

	SslExpiryNotifiedAt    *time.Time `gorm:"index"`
	DomainExpiryNotifiedAt *time.Time `gorm:"index"`

	UpdatedAt time.Time `gorm:"index"`
}

type MonitorStep struct {
	ID        uint
	MonitorID uint `gorm:"index;not null"`

	OrderIndex int    `gorm:"not null;default:0"`
	Name       string `gorm:"not null;default:'Step'"`

	Method  string              `gorm:"not null"`
	URL     string              `gorm:"not null"`
	Headers []MonitorStepHeader `gorm:"serializer:json"`
	Body    MonitorStepBody     `gorm:"embedded;embeddedPrefix:body_"`

	Assertions []MonitorAssertion `gorm:"constraint:OnDelete:CASCADE"`
	Variables  []MonitorVariable  `gorm:"constraint:OnDelete:CASCADE"`

	UpdatedAt time.Time `gorm:"index"`
}

func (MonitorStep) TableName() string {
	return "monitor_steps"
}

func (ms *MonitorStep) BeforeSave(tx *gorm.DB) error {
	for i := range ms.Assertions {
		if ms.MonitorID != 0 {
			ms.Assertions[i].MonitorID = ms.MonitorID
		}
	}
	for i := range ms.Variables {
		if ms.MonitorID != 0 {
			ms.Variables[i].MonitorID = ms.MonitorID
		}
	}
	return nil
}

type MonitorStepHeader struct {
	Key   string `gorm:"not null"`
	Value string `gorm:"not null"`
}

type MonitorStepBody struct {
	Content *[]byte `gorm:"type:bytea"`
	Type    string  `gorm:"not null;default:'NONE'"`
}

func (m *MonitorStepBody) SetContentString(body *string) {
	if body == nil {
		m.Content = nil

		return
	}

	b := []byte(*body)
	m.Content = &b
}

func (m *MonitorStepBody) GetContentString() *string {
	if m.Content == nil {
		return nil
	}

	body := string(*m.Content)

	return &body
}

type MonitorSettingsTLS struct {
	Enabled                 bool  `gorm:"not null;default:false"`
	VerifyHostname          *bool `gorm:"default:null"`
	CheckExpiration         *bool `gorm:"default:null"`
	ExpirationThresholdDays *uint `gorm:"default:null"`
}

type MonitorSettingsAuth struct {
	Method       string `gorm:"not null;default:'NONE'"` // NONE, BASIC, OAUTH2_CLIENT_CREDENTIALS
	TokenURL     string
	ClientID     string
	ClientSecret string
	Username     string
	Password     string
}

func (MonitorSettings) TableName() string {
	return "monitor_settings"
}

func (ms *MonitorSettings) GetFrequencySeconds() uint64 {
	return uint64(ms.Frequency / time.Second)
}

func (ms *MonitorSettings) SetFrequencySeconds(seconds uint64) {
	ms.Frequency = time.Duration(seconds) * time.Second
}

func (ms *MonitorSettings) GetTimeoutSeconds() uint {
	if ms == nil || ms.TimeoutSeconds == nil || *ms.TimeoutSeconds == 0 {
		return 5
	}
	if *ms.TimeoutSeconds > 60 {
		return 60
	}
	return *ms.TimeoutSeconds
}

func (ms *MonitorSettings) GetRetryCount() uint {
	if ms == nil || ms.RetryCount == nil {
		return 2
	}
	if *ms.RetryCount > 5 {
		return 5
	}
	return *ms.RetryCount
}

func (ms *MonitorSettings) GetFailureThreshold() uint {
	if ms == nil || ms.FailureThreshold == nil || *ms.FailureThreshold == 0 {
		return 3
	}
	if *ms.FailureThreshold > 10 {
		return 10
	}
	return *ms.FailureThreshold
}

func (ms *MonitorSettings) GetRecoveryThreshold() uint {
	if ms == nil || ms.RecoveryThreshold == nil || *ms.RecoveryThreshold == 0 {
		return 2
	}
	if *ms.RecoveryThreshold > 10 {
		return 10
	}
	return *ms.RecoveryThreshold
}

func (ms *MonitorSettings) GetConsensusLocations() uint {
	if ms == nil || ms.ConsensusLocations == nil || *ms.ConsensusLocations == 0 {
		return 2
	}
	if *ms.ConsensusLocations > 10 {
		return 10
	}
	return *ms.ConsensusLocations
}

func (ms *MonitorSettings) IsAnomalyDetectionEnabled() bool {
	if ms == nil || ms.AnomalyDetectionEnabled == nil {
		return true
	}
	return *ms.AnomalyDetectionEnabled
}

func (ms *MonitorSettings) GetAnomalySensitivity() string {
	if ms == nil {
		return "MEDIUM"
	}
	switch ms.AnomalySensitivity {
	case "LOW", "MEDIUM", "HIGH":
		return ms.AnomalySensitivity
	default:
		return "MEDIUM"
	}
}

type MonitorAssertion struct {
	ID            uint
	MonitorID     uint `gorm:"index;not null"`
	MonitorStepID uint `gorm:"index"`

	Source   string `gorm:"not null"`
	Property string
	Operator string `gorm:"not null"`
	Target   string

	UpdatedAt time.Time `gorm:"index"`
}

func (MonitorAssertion) TableName() string {
	return "monitor_assertions"
}

type MonitorVariable struct {
	ID            uint
	MonitorID     uint `gorm:"index;not null"`
	MonitorStepID uint `gorm:"index"`

	Name     string `gorm:"not null"`
	Source   string `gorm:"not null"`
	Property string `gorm:"not null"`

	UpdatedAt time.Time `gorm:"index"`
}

func (MonitorVariable) TableName() string {
	return "monitor_variables"
}
