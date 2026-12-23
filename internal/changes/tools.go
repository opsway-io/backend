package changes

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ToolSpec describes a changes.* MCP tool served by the Hub itself.
type ToolSpec struct {
	Name        string
	Description string
	InputSchema map[string]any
}

func Tools() []ToolSpec {
	obj := func(required []string, props map[string]any) map[string]any {
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "number"}
	return []ToolSpec{
		{"changes.list_changes", "List recent production changes (deploys, Flux syncs, config and Terraform changes), optionally for one service.", obj(nil, map[string]any{"service": str})},
		{"changes.correlate_changes", "Find the riskiest changes shortly before a time (default now), optionally for one service and its blast radius. Use when diagnosing an incident.", obj(nil, map[string]any{"service": str, "around": map[string]any{"type": "string", "description": "RFC3339 timestamp"}, "windowMinutes": num})},
		{"changes.get_change", "Get one change by ID.", obj([]string{"changeId"}, map[string]any{"changeId": num})},
		{"changes.record_change", "Record a change (deploy, config change, feature flag) with an automatic 0-100 risk score.", obj([]string{"title"}, map[string]any{"serviceName": str, "environment": str, "kind": str, "title": str, "author": str, "commitSha": str, "version": str})},
		{"changes.get_summary", "Count total changes, production deploys, high-risk changes and rollbacks.", obj(nil, map[string]any{})},
	}
}

func argString(args map[string]any, key string) string {
	if v, ok := args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func argInt(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

// CallTool runs a changes.* tool. handled is false for other tool names.
func CallTool(ctx context.Context, svc Service, teamID uint, name string, args map[string]any) (res any, handled bool, err error) {
	switch name {
	case "changes.list_changes":
		res, err = svc.List(ctx, teamID, ListFilter{Service: argString(args, "service"), Limit: 50})
	case "changes.correlate_changes":
		around := time.Now().UTC()
		if t, perr := time.Parse(time.RFC3339, argString(args, "around")); perr == nil {
			around = t.UTC()
		}
		res, err = svc.Correlate(ctx, teamID, argString(args, "service"), around, argInt(args, "windowMinutes"))
	case "changes.get_change":
		id := argInt(args, "changeId")
		if id <= 0 {
			return nil, true, fmt.Errorf("changeId is required")
		}
		res, err = svc.Get(ctx, teamID, uint(id))
	case "changes.record_change":
		res, err = svc.Record(ctx, teamID, Input{
			ServiceName: argString(args, "serviceName"),
			Environment: argString(args, "environment"),
			Kind:        argString(args, "kind"),
			Title:       argString(args, "title"),
			Author:      argString(args, "author"),
			CommitSHA:   argString(args, "commitSha"),
			Version:     argString(args, "version"),
		})
	case "changes.get_summary":
		res, err = svc.Summary(ctx, teamID)
	default:
		return nil, false, nil
	}
	return res, true, err
}
