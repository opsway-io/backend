package events

const (
	EventTypeAgentActionRequired EventType = "agent:action_required"
)

type AgentActionSummary struct {
	ID            uint   `json:"id"`
	Title         string `json:"title"`
	Description   string `json:"description,omitempty"`
	ActionType    string `json:"actionType"`
	TargetService string `json:"targetService,omitempty"`
	DiffOrCommand string `json:"diffOrCommand,omitempty"`
}

type AgentActionRequiredEvent struct {
	TeamID            uint                 `json:"teamId"`
	InvestigationID   uint                 `json:"investigationId"`
	InvestigationUUID string               `json:"investigationUuid"`
	IncidentID        *uint                `json:"incidentId,omitempty"`
	ServiceName       string               `json:"serviceName"`
	SourceProduct     string               `json:"sourceProduct,omitempty"`
	RootCauseSummary  string               `json:"rootCauseSummary,omitempty"`
	ConfidenceScore   *float64             `json:"confidenceScore,omitempty"`
	Actions           []AgentActionSummary `json:"actions"`
	Channels          []string             `json:"channels"`
	IsTest            bool                 `json:"isTest,omitempty"`
}

func (e AgentActionRequiredEvent) Name() string {
	return string(EventTypeAgentActionRequired)
}
