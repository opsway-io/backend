package events

import (
	"github.com/opsway-io/backend/internal/entities"
)

const (
	EventTypeIncidentOccurrence EventType = "incident:occurrence"
)

type IncidentOccurrenceEvent struct {
	Incident *entities.Incident `json:"incident"`
}

func (e IncidentOccurrenceEvent) Name() string {
	return string(EventTypeIncidentOccurrence)
}
