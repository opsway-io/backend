package templates

import (
	_ "embed"
	"fmt"
)

//go:embed agent_action_required.hbs
var AgentActionRequiredTemplateSource string

type AgentActionRequiredTemplate struct {
	BaseTemplate

	Name           string
	ServiceName    string
	RootCause      string
	ActionCount    int
	ActionsSummary string
	DashboardURL   string
	IsTest         bool
}

func (t *AgentActionRequiredTemplate) Subject() string {
	prefix := ""
	if t.IsTest {
		prefix = "[TEST] "
	}
	return fmt.Sprintf("%sAction Required: Opsway Agent awaiting approval for %s", prefix, t.ServiceName)
}

func (t *AgentActionRequiredTemplate) HTML() string {
	return t.Render(AgentActionRequiredTemplateSource, map[string]any{
		"title":           "Agent Action Required",
		"name":            t.Name,
		"service_name":    t.ServiceName,
		"root_cause":      t.RootCause,
		"action_count":    t.ActionCount,
		"actions_summary": t.ActionsSummary,
		"dashboard_url":   t.DashboardURL,
	})
}

func (t *AgentActionRequiredTemplate) PlainText() string {
	return fmt.Sprintf(`Hi %s,

An Opsway Autonomous Agent investigation for "%s" requires your approval before executing remediation actions.

Root Cause Summary: %s

Pending Actions (%d):
%s

Review & approve actions here: %s
`,
		t.Name,
		t.ServiceName,
		t.RootCause,
		t.ActionCount,
		t.ActionsSummary,
		t.DashboardURL,
	)
}
