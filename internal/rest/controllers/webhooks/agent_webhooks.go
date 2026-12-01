package webhooks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/investigation"
)

func (h *Handlers) parseAndVerifyTeamID(c echo.Context) (uint, error) {
	teamIDStr := c.Param("teamId")
	teamID, err := strconv.ParseUint(teamIDStr, 10, 32)
	if err != nil || teamID == 0 {
		return 0, echo.NewHTTPError(http.StatusBadRequest, "invalid team id")
	}
	if _, err := h.TeamService.GetByID(c.Request().Context(), uint(teamID)); err != nil {
		return 0, echo.NewHTTPError(http.StatusNotFound, "team not found")
	}
	return uint(teamID), nil
}

// PostGitHubWebhook handles GitHub push, deployment_status, workflow_run, and release events.
func (h *Handlers) PostGitHubWebhook(c echo.Context) error {
	teamID, err := h.parseAndVerifyTeamID(c)
	if err != nil {
		return err
	}

	ghEvent := strings.ToLower(strings.TrimSpace(c.Request().Header.Get("X-GitHub-Event")))
	if ghEvent == "ping" {
		return c.JSON(http.StatusOK, map[string]string{"status": "pong"})
	}

	var body map[string]interface{}
	if err := json.NewDecoder(c.Request().Body).Decode(&body); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid github webhook payload")
	}

	repoName := ""
	repoFullName := ""
	if repo, ok := body["repository"].(map[string]interface{}); ok {
		repoName, _ = repo["name"].(string)
		repoFullName, _ = repo["full_name"].(string)
	}
	serviceName := repoName
	if serviceName == "" {
		serviceName = "github-repo"
	}

	// Infer event if X-GitHub-Event header wasn't forwarded
	if ghEvent == "" {
		if _, ok := body["workflow_run"]; ok {
			ghEvent = "workflow_run"
		} else if _, ok := body["deployment_status"]; ok {
			ghEvent = "deployment_status"
		} else if _, ok := body["release"]; ok {
			ghEvent = "release"
		} else {
			ghEvent = "push"
		}
	}

	var title, summary string
	triggerType := "webhook.github_deployment"
	product := entities.ProductWebhook
	metadata := map[string]interface{}{
		"github_event": ghEvent,
		"repository":   repoFullName,
	}

	switch ghEvent {
	case "workflow_run":
		wf, _ := body["workflow_run"].(map[string]interface{})
		conclusion, _ := wf["conclusion"].(string)
		action, _ := body["action"].(string)
		if strings.ToLower(action) != "completed" && conclusion == "" {
			return c.JSON(http.StatusOK, map[string]string{"status": "ignored", "reason": "workflow not completed"})
		}
		if strings.ToLower(conclusion) != "failure" && strings.ToLower(conclusion) != "timed_out" {
			return c.JSON(http.StatusOK, map[string]string{"status": "ignored", "conclusion": conclusion})
		}
		wfName, _ := wf["name"].(string)
		branch, _ := wf["head_branch"].(string)
		sha, _ := wf["head_sha"].(string)
		htmlURL, _ := wf["html_url"].(string)
		title = fmt.Sprintf("GitHub CI Failed: %s (%s)", wfName, serviceName)
		summary = fmt.Sprintf("GitHub Actions workflow %q failed (conclusion=%s) on repo %s branch %s (commit %s). URL: %s", wfName, conclusion, repoFullName, branch, sha, htmlURL)
		metadata["workflow"] = wfName
		metadata["branch"] = branch
		metadata["sha"] = sha
		metadata["url"] = htmlURL

	case "deployment_status":
		ds, _ := body["deployment_status"].(map[string]interface{})
		dep, _ := body["deployment"].(map[string]interface{})
		state, _ := ds["state"].(string)
		env, _ := dep["environment"].(string)
		sha, _ := dep["sha"].(string)
		lowerState := strings.ToLower(state)
		if lowerState != "success" && lowerState != "failure" && lowerState != "error" {
			return c.JSON(http.StatusOK, map[string]string{"status": "ignored", "state": state})
		}
		title = fmt.Sprintf("GitHub Deployment %s: %s (%s)", strings.ToUpper(state), serviceName, env)
		summary = fmt.Sprintf("GitHub deployment for %s to environment %q finished with state=%s (commit %s). Correlate recent code changes with live logs and probe latency.", repoFullName, env, state, sha)
		metadata["state"] = state
		metadata["environment"] = env
		metadata["sha"] = sha

	case "release":
		action, _ := body["action"].(string)
		if action != "" && action != "published" && action != "released" {
			return c.JSON(http.StatusOK, map[string]string{"status": "ignored", "action": action})
		}
		rel, _ := body["release"].(map[string]interface{})
		tag, _ := rel["tag_name"].(string)
		relName, _ := rel["name"].(string)
		title = fmt.Sprintf("GitHub Release %s: %s", tag, serviceName)
		summary = fmt.Sprintf("Release %q (%s) published on %s. Run post-release health verification across monitoring probes and error logs.", relName, tag, repoFullName)
		metadata["tag"] = tag

	case "push":
		ref, _ := body["ref"].(string)
		after, _ := body["after"].(string)
		headCommit, _ := body["head_commit"].(map[string]interface{})
		commitMsg, _ := headCommit["message"].(string)
		title = fmt.Sprintf("GitHub Push: %s (%s)", serviceName, ref)
		summary = fmt.Sprintf("Push to %s (%s, commit %s): %s. Correlate code changes with error logs and probe metrics.", repoFullName, ref, after, commitMsg)
		metadata["ref"] = ref
		metadata["sha"] = after

	default:
		return c.JSON(http.StatusOK, map[string]string{"status": "ignored", "event": ghEvent})
	}

	if h.InvestigationService == nil {
		return c.JSON(http.StatusOK, map[string]string{"status": "accepted"})
	}

	inv, err := h.InvestigationService.TriggerFromEvent(c.Request().Context(), investigation.AgentEventRequest{
		TeamID:        teamID,
		Product:       product,
		TriggerType:   triggerType,
		TriggerSource: "WEBHOOK",
		ServiceName:   serviceName,
		Title:         title,
		Summary:       summary,
		Metadata:      metadata,
	})
	if err != nil {
		c.Logger().Errorf("github webhook trigger failed: %v", err)
		return c.JSON(http.StatusAccepted, map[string]interface{}{"status": "accepted", "warning": err.Error()})
	}
	if inv == nil {
		return c.JSON(http.StatusAccepted, map[string]interface{}{"status": "skipped"})
	}
	return c.JSON(http.StatusCreated, inv)
}

// PostSentryWebhook handles Sentry Issue and Metric Alert webhooks.
func (h *Handlers) PostSentryWebhook(c echo.Context) error {
	teamID, err := h.parseAndVerifyTeamID(c)
	if err != nil {
		return err
	}

	var body map[string]interface{}
	if err := json.NewDecoder(c.Request().Body).Decode(&body); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid sentry webhook payload")
	}

	action, _ := body["action"].(string)
	if action != "" && action != "created" && action != "triggered" && action != "unresolved" {
		return c.JSON(http.StatusOK, map[string]string{"status": "ignored", "action": action})
	}

	project := ""
	issueTitle := ""
	culprit := ""
	level := "error"
	webURL := ""

	if data, ok := body["data"].(map[string]interface{}); ok {
		if issue, ok := data["issue"].(map[string]interface{}); ok {
			issueTitle, _ = issue["title"].(string)
			culprit, _ = issue["culprit"].(string)
			if l, ok := issue["level"].(string); ok && l != "" {
				level = l
			}
			webURL, _ = issue["permalink"].(string)
			if proj, ok := issue["project"].(map[string]interface{}); ok {
				project, _ = proj["slug"].(string)
			}
		} else if eventObj, ok := data["event"].(map[string]interface{}); ok {
			issueTitle, _ = eventObj["title"].(string)
			culprit, _ = eventObj["culprit"].(string)
			webURL, _ = eventObj["web_url"].(string)
		}
	}
	if project == "" {
		project, _ = body["project_slug"].(string)
	}
	if project == "" {
		project, _ = body["project"].(string)
	}
	if issueTitle == "" {
		issueTitle, _ = body["message"].(string)
	}
	if issueTitle == "" {
		issueTitle = "Sentry Issue Alert"
	}
	if project == "" {
		project = "sentry-service"
	}

	summary := fmt.Sprintf("Sentry %s alert in project `%s`: %s", strings.ToUpper(level), project, issueTitle)
	if culprit != "" {
		summary += fmt.Sprintf(" (culprit: %s)", culprit)
	}
	if webURL != "" {
		summary += fmt.Sprintf(" Link: %s", webURL)
	}

	if h.InvestigationService == nil {
		return c.JSON(http.StatusOK, map[string]string{"status": "accepted"})
	}

	inv, err := h.InvestigationService.TriggerFromEvent(c.Request().Context(), investigation.AgentEventRequest{
		TeamID:        teamID,
		Product:       entities.ProductWebhook,
		TriggerType:   "webhook.sentry_issue",
		TriggerSource: "WEBHOOK",
		ServiceName:   project,
		Title:         fmt.Sprintf("[Sentry] %s", issueTitle),
		Summary:       summary,
		Metadata: map[string]interface{}{
			"project": project,
			"culprit": culprit,
			"level":   level,
			"url":     webURL,
		},
	})
	if err != nil {
		c.Logger().Errorf("sentry webhook trigger failed: %v", err)
		return c.JSON(http.StatusAccepted, map[string]interface{}{"status": "accepted", "warning": err.Error()})
	}
	if inv == nil {
		return c.JSON(http.StatusAccepted, map[string]interface{}{"status": "skipped"})
	}
	return c.JSON(http.StatusCreated, inv)
}

// PostGitOpsWebhook handles Flux CD Notification Controller, ArgoCD, and Grafana Unified Alerting payloads.
func (h *Handlers) PostGitOpsWebhook(c echo.Context) error {
	teamID, err := h.parseAndVerifyTeamID(c)
	if err != nil {
		return err
	}

	var body map[string]interface{}
	if err := json.NewDecoder(c.Request().Body).Decode(&body); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid gitops webhook payload")
	}

	serviceName := "gitops"
	title := "GitOps / Cluster Event"
	summary := ""
	metadata := map[string]interface{}{}

	if involved, ok := body["involvedObject"].(map[string]interface{}); ok {
		// Flux CD Notification Controller payload
		kind, _ := involved["kind"].(string)
		name, _ := involved["name"].(string)
		ns, _ := involved["namespace"].(string)
		severity, _ := body["severity"].(string)
		reason, _ := body["reason"].(string)
		msg, _ := body["message"].(string)
		if name != "" {
			serviceName = name
		}
		title = fmt.Sprintf("[Flux %s] %s/%s (%s)", strings.ToUpper(severity), kind, name, reason)
		summary = fmt.Sprintf("Flux CD %s event on %s %s/%s (reason=%s): %s", severity, kind, ns, name, reason, msg)
		metadata["source"] = "flux"
		metadata["kind"] = kind
		metadata["namespace"] = ns
		metadata["severity"] = severity
		metadata["reason"] = reason
	} else if alerts, ok := body["alerts"].([]interface{}); ok && len(alerts) > 0 {
		// Grafana Unified Alerting payload
		status, _ := body["status"].(string)
		if strings.EqualFold(status, "resolved") {
			return c.JSON(http.StatusOK, map[string]string{"status": "ignored", "reason": "resolved"})
		}
		first, _ := alerts[0].(map[string]interface{})
		labels, _ := first["labels"].(map[string]interface{})
		annotations, _ := first["annotations"].(map[string]interface{})
		alertName, _ := labels["alertname"].(string)
		if svc, ok := labels["service"].(string); ok && svc != "" {
			serviceName = svc
		} else if app, ok := labels["app"].(string); ok && app != "" {
			serviceName = app
		} else if alertName != "" {
			serviceName = alertName
		}
		title = fmt.Sprintf("[Grafana] %s", alertName)
		if s, ok := annotations["summary"].(string); ok && s != "" {
			summary = s
		} else if d, ok := annotations["description"].(string); ok && d != "" {
			summary = d
		} else {
			summary = fmt.Sprintf("Grafana alert %q firing (%d alert(s)).", alertName, len(alerts))
		}
		metadata["source"] = "grafana"
		metadata["alertname"] = alertName
	} else {
		// ArgoCD / generic GitOps payload
		if appName, ok := body["app"].(string); ok && appName != "" {
			serviceName = appName
		} else if s, ok := body["serviceName"].(string); ok && s != "" {
			serviceName = s
		}
		if t, ok := body["title"].(string); ok && t != "" {
			title = t
		}
		if m, ok := body["message"].(string); ok && m != "" {
			summary = m
		} else if d, ok := body["description"].(string); ok && d != "" {
			summary = d
		} else {
			rawBytes, _ := json.Marshal(body)
			summary = string(rawBytes)
		}
		metadata["source"] = "gitops"
	}

	if h.InvestigationService == nil {
		return c.JSON(http.StatusOK, map[string]string{"status": "accepted"})
	}

	inv, err := h.InvestigationService.TriggerFromEvent(c.Request().Context(), investigation.AgentEventRequest{
		TeamID:        teamID,
		Product:       entities.ProductWebhook,
		TriggerType:   "webhook.gitops_sync",
		TriggerSource: "WEBHOOK",
		ServiceName:   serviceName,
		Title:         title,
		Summary:       summary,
		Metadata:      metadata,
	})
	if err != nil {
		c.Logger().Errorf("gitops webhook trigger failed: %v", err)
		return c.JSON(http.StatusAccepted, map[string]interface{}{"status": "accepted", "warning": err.Error()})
	}
	if inv == nil {
		return c.JSON(http.StatusAccepted, map[string]interface{}{"status": "skipped"})
	}
	return c.JSON(http.StatusCreated, inv)
}
