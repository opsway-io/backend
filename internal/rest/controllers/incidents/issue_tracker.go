package incidents

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/issuetracker"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
)

type PostIncidentIssueRequest struct {
	TeamID     uint   `param:"teamId" validate:"required,numeric,gte=0"`
	IncidentID uint   `param:"incidentId" validate:"required,numeric,gte=0"`
	Provider   string `json:"provider" validate:"required,oneof=GITHUB JIRA"`

	// GitHub fields
	Owner string `json:"owner,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Token string `json:"token,omitempty"`

	// Jira fields
	BaseURL    string `json:"baseUrl,omitempty"`
	Email      string `json:"email,omitempty"`
	APIToken   string `json:"apiToken,omitempty"`
	ProjectKey string `json:"projectKey,omitempty"`
	IssueType  string `json:"issueType,omitempty"`

	Labels []string `json:"labels,omitempty"`
}

func (h *Handlers) CreateIncidentIssue(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostIncidentIssueRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind PostIncidentIssueRequest")
		return echo.ErrBadRequest
	}

	ctx := c.Request().Context()
	in, err := h.IncidentService.GetByID(ctx, req.IncidentID)
	if err != nil {
		return echo.ErrNotFound
	}
	if in.TeamID != req.TeamID {
		return echo.ErrForbidden
	}

	title := fmt.Sprintf("[Opsway Incident #%d] %s", in.ID, in.Title)
	var bodyParts []string
	if in.Description != nil && strings.TrimSpace(*in.Description) != "" {
		bodyParts = append(bodyParts, *in.Description)
	}
	if in.RootCauseAnalysis != nil && strings.TrimSpace(*in.RootCauseAnalysis) != "" {
		bodyParts = append(bodyParts, "Root Cause Analysis:\n"+*in.RootCauseAnalysis)
	}
	body := strings.Join(bodyParts, "\n\n")
	if body == "" {
		body = fmt.Sprintf("Opsway incident #%d triggered at %s.", in.ID, in.CreatedAt.Format("2006-01-02T15:04:05Z07:00"))
	}

	tracker := issuetracker.NewClient()
	var created *issuetracker.CreatedIssue

	switch req.Provider {
	case "GITHUB":
		created, err = tracker.CreateGitHubIssue(ctx, issuetracker.GitHubIssueRequest{
			Owner:  req.Owner,
			Repo:   req.Repo,
			Token:  req.Token,
			Title:  title,
			Body:   body,
			Labels: req.Labels,
		})
	case "JIRA":
		created, err = tracker.CreateJiraIssue(ctx, issuetracker.JiraIssueRequest{
			BaseURL:     req.BaseURL,
			Email:       req.Email,
			APIToken:    req.APIToken,
			ProjectKey:  req.ProjectKey,
			IssueType:   req.IssueType,
			Summary:     title,
			Description: body,
			Labels:      req.Labels,
		})
	default:
		return echo.ErrBadRequest
	}

	if err != nil {
		c.Log.WithError(err).Error("failed to create issue in external tracker")
		return echo.NewHTTPError(http.StatusBadGateway, err.Error())
	}

	return c.JSON(http.StatusCreated, created)
}
