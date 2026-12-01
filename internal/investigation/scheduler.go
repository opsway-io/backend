package investigation

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/entities"
)

// ValidateCronExpression validates a standard 5-field cron expression or @-macro.
func ValidateCronExpression(expr string) error {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return errors.New("schedule cron expression is required")
	}
	if normalized, ok := expandCronMacro(trimmed); ok {
		if strings.HasPrefix(normalized, "@every ") {
			durStr := strings.TrimSpace(strings.TrimPrefix(normalized, "@every "))
			d, err := time.ParseDuration(durStr)
			if err != nil || d < time.Minute {
				return errors.New("invalid @every duration (minimum 1m)")
			}
			return nil
		}
		trimmed = normalized
	}
	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return errors.New("cron expression must have 5 fields (min hour dom month dow) or a valid @macro")
	}
	bounds := [][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	for i, f := range fields {
		if _, err := matchCronField(f, bounds[i][0], bounds[i][0], bounds[i][1]); err != nil {
			return fmt.Errorf("invalid cron field %d (%q): %w", i+1, f, err)
		}
	}
	return nil
}

// EvalCronMatch evaluates whether t (in UTC) matches expr at minute resolution.
func EvalCronMatch(expr string, t time.Time) bool {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return false
	}
	utc := t.UTC()
	if normalized, ok := expandCronMacro(trimmed); ok {
		if strings.HasPrefix(normalized, "@every ") {
			durStr := strings.TrimSpace(strings.TrimPrefix(normalized, "@every "))
			d, err := time.ParseDuration(durStr)
			if err != nil || d < time.Minute {
				return false
			}
			mins := int64(d / time.Minute)
			if mins <= 0 {
				mins = 1
			}
			epochMins := utc.Unix() / 60
			return epochMins%mins == 0
		}
		trimmed = normalized
	}

	fields := strings.Fields(trimmed)
	if len(fields) != 5 {
		return false
	}

	okMin, err := matchCronField(fields[0], utc.Minute(), 0, 59)
	if err != nil || !okMin {
		return false
	}
	okHour, err := matchCronField(fields[1], utc.Hour(), 0, 23)
	if err != nil || !okHour {
		return false
	}
	okDom, err := matchCronField(fields[2], utc.Day(), 1, 31)
	if err != nil || !okDom {
		return false
	}
	okMonth, err := matchCronField(fields[3], int(utc.Month()), 1, 12)
	if err != nil || !okMonth {
		return false
	}
	dow := int(utc.Weekday()) // Sunday = 0
	okDow, err := matchCronField(fields[4], dow, 0, 7)
	if err != nil {
		return false
	}
	if !okDow && dow == 0 {
		okDow, _ = matchCronField(fields[4], 7, 0, 7)
	}
	return okDow
}

func expandCronMacro(expr string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(expr))
	switch lower {
	case "@hourly":
		return "0 * * * *", true
	case "@daily", "@midnight":
		return "0 0 * * *", true
	case "@weekly":
		return "0 0 * * 0", true
	case "@monthly":
		return "0 0 1 * *", true
	default:
		if strings.HasPrefix(lower, "@every ") {
			return lower, true
		}
		return expr, false
	}
}

func matchCronField(field string, val int, minVal int, maxVal int) (bool, error) {
	parts := strings.Split(field, ",")
	matched := false
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return false, errors.New("empty cron token")
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			sub := strings.SplitN(part, "/", 2)
			rangePart = sub[0]
			s, err := strconv.Atoi(sub[1])
			if err != nil || s <= 0 {
				return false, errors.New("invalid step")
			}
			step = s
		}

		var start, end int
		if rangePart == "*" {
			start = minVal
			end = maxVal
		} else if strings.Contains(rangePart, "-") {
			bounds := strings.SplitN(rangePart, "-", 2)
			s, err1 := strconv.Atoi(bounds[0])
			e, err2 := strconv.Atoi(bounds[1])
			if err1 != nil || err2 != nil || s < minVal || e > maxVal || s > e {
				return false, errors.New("invalid range")
			}
			start = s
			end = e
		} else {
			n, err := strconv.Atoi(rangePart)
			if err != nil || n < minVal || n > maxVal {
				return false, errors.New("value out of range")
			}
			start = n
			if strings.Contains(part, "/") {
				end = maxVal
			} else {
				end = n
			}
		}

		if val >= start && val <= end && (val-start)%step == 0 {
			matched = true
		}
	}
	return matched, nil
}

func (s *serviceImpl) StartScheduler(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				s.EvaluateScheduledTriggers(ctx, now)
			}
		}
	}()
}

// EvaluateScheduledTriggers evaluates all enabled schedule.* trigger rules for the given minute
// and atomically claims execution across multiple API replicas via LastTriggeredAt.
func (s *serviceImpl) EvaluateScheduledTriggers(ctx context.Context, now time.Time) int {
	if s.db == nil {
		return 0
	}
	minuteUTC := now.UTC().Truncate(time.Minute)

	var rules []entities.AgentTriggerRule
	if err := s.db.WithContext(ctx).
		Where("enabled = ? AND product = ?", true, entities.ProductSchedule).
		Find(&rules).Error; err != nil {
		return 0
	}

	dispatched := 0
	for _, rule := range rules {
		cronExpr := strings.TrimSpace(rule.ScheduleCron)
		if cronExpr == "" || !EvalCronMatch(cronExpr, minuteUTC) {
			continue
		}

		// Atomic multi-replica claim for this UTC minute
		res := s.db.WithContext(ctx).Model(&entities.AgentTriggerRule{}).
			Where("id = ? AND enabled = ? AND (last_triggered_at IS NULL OR last_triggered_at < ?)",
				rule.ID, true, minuteUTC).
			Update("last_triggered_at", minuteUTC)
		if res.Error != nil || res.RowsAffected == 0 {
			continue
		}

		targetSvc := strings.TrimSpace(rule.ServiceFilter)
		if targetSvc == "" || targetSvc == "*" {
			targetSvc = "suite-wide"
		} else if idx := strings.Index(targetSvc, ","); idx != -1 {
			targetSvc = strings.TrimSpace(targetSvc[:idx])
		}

		summary := strings.TrimSpace(rule.CustomPrompt)
		if summary == "" {
			switch rule.TriggerType {
			case "schedule.health_audit":
				summary = "Scheduled SRE Health Audit: inspect active incidents, recent monitor probe timings, and application error summaries across services to surface emerging degradation before user impact."
			case "schedule.slo_review":
				summary = "Scheduled Weekly Reliability & Hygiene Review: correlate recent incidents, noisy error logs, SSL/TLS health, and service dependencies via Agent Context to recommend concrete reliability improvements."
			default:
				if strings.TrimSpace(rule.Description) != "" {
					summary = rule.Description
				} else {
					summary = fmt.Sprintf("Scheduled autonomous routine %q (%s) triggered via cron %q.", rule.Name, rule.TriggerType, cronExpr)
				}
			}
		}

		ruleIDCopy := rule.ID
		inv, err := s.TriggerFromEvent(ctx, AgentEventRequest{
			TeamID:         rule.TeamID,
			Product:        entities.ProductSchedule,
			TriggerType:    rule.TriggerType,
			TriggerRuleID:  &ruleIDCopy,
			TriggerSource:  "SCHEDULED",
			ServiceName:    targetSvc,
			Title:          fmt.Sprintf("[Scheduled] %s", rule.Name),
			Summary:        summary,
			CreateIncident: rule.CreateIncident,
			Metadata: map[string]interface{}{
				"schedule_cron": cronExpr,
				"scheduled_at":  minuteUTC.Format(time.RFC3339),
				"rule_name":     rule.Name,
			},
		})
		if err == nil && inv != nil {
			dispatched++
		}
	}
	return dispatched
}
