package teams

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
	"github.com/opsway-io/backend/internal/team"
	"k8s.io/utils/pointer"
)

type GetTeamRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gt=0"`
}

type GetTeamResponse struct {
	ID                       uint      `json:"id"`
	Name                     string    `json:"name"`
	DisplayName              *string   `json:"displayName"`
	PaymentPlan              string    `json:"paymentPlan"`
	AvatarURL                *string   `json:"avatarUrl"`
	SlackWebhookURL          *string   `json:"slackWebhookUrl"`
	DiscordWebhookURL        *string   `json:"discordWebhookUrl"`
	TelegramChatID           *string   `json:"telegramChatId"`
	DatadogWebhookURL        *string   `json:"datadogWebhookUrl"`
	NewRelicWebhookURL       *string   `json:"newRelicWebhookUrl"`
	MicrosoftTeamsWebhookURL *string   `json:"microsoftTeamsWebhookUrl"`
	WebhookURL               *string   `json:"webhookUrl"`
	WeeklyReportEnabled      bool      `json:"weeklyReportEnabled"`
	CreatedAt                time.Time `json:"createdAt"`
	UpdatedAt                time.Time `json:"updatedAt"`
}

func (h *Handlers) GetTeam(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[GetTeamRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind GetTeamRequest")

		return echo.ErrBadRequest
	}

	team, err := h.TeamService.GetByID(c.Request().Context(), req.TeamID)
	if err != nil {
		c.Log.WithError(err).Debug("failed to get team")

		return echo.ErrInternalServerError
	}

	return c.JSON(http.StatusOK, newGetTeamResponse(team, h.TeamService))
}

func newGetTeamResponse(t *entities.Team, teamService team.Service) GetTeamResponse {
	team := GetTeamResponse{
		ID:                       t.ID,
		Name:                     t.Name,
		DisplayName:              t.DisplayName,
		PaymentPlan:              string(t.PaymentPlan),
		SlackWebhookURL:          t.SlackWebhookURL,
		DiscordWebhookURL:        t.DiscordWebhookURL,
		TelegramChatID:           t.TelegramChatID,
		DatadogWebhookURL:        t.DatadogWebhookURL,
		NewRelicWebhookURL:       t.NewRelicWebhookURL,
		MicrosoftTeamsWebhookURL: t.MicrosoftTeamsWebhookURL,
		WebhookURL:               t.WebhookURL,
		WeeklyReportEnabled:      t.IsWeeklyReportEnabled(),
		CreatedAt:                t.CreatedAt,
		UpdatedAt:                t.UpdatedAt,
	}

	if t.HasAvatar {
		team.AvatarURL = pointer.String(teamService.GetAvatarURLByID(t.ID))
	}

	return team
}

func normalizeOptionalField(raw *string) (*string, bool) {
	if raw == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, true
	}
	return &trimmed, true
}

type PutTeamRequest struct {
	TeamID                   uint    `param:"teamId" validate:"required,numeric,gt=0"`
	DisplayName              string  `json:"displayName" validate:"max=255"`
	SlackWebhookURL          *string `json:"slackWebhookUrl"`
	DiscordWebhookURL        *string `json:"discordWebhookUrl"`
	TelegramChatID           *string `json:"telegramChatId"`
	DatadogWebhookURL        *string `json:"datadogWebhookUrl"`
	NewRelicWebhookURL       *string `json:"newRelicWebhookUrl"`
	MicrosoftTeamsWebhookURL *string `json:"microsoftTeamsWebhookUrl"`
	WebhookURL               *string `json:"webhookUrl"`
	WeeklyReportEnabled      *bool   `json:"weeklyReportEnabled"`
}

func (h *Handlers) PutTeam(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PutTeamRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind PutTeamRequest")

		return echo.ErrBadRequest
	}

	team, err := h.TeamService.GetByID(c.Request().Context(), req.TeamID)
	if err != nil {
		c.Log.WithError(err).Debug("failed to get team")
		return echo.ErrInternalServerError
	}

	team.DisplayName = &req.DisplayName
	if val, ok := normalizeOptionalField(req.SlackWebhookURL); ok {
		team.SlackWebhookURL = val
	}
	if val, ok := normalizeOptionalField(req.DiscordWebhookURL); ok {
		team.DiscordWebhookURL = val
	}
	if val, ok := normalizeOptionalField(req.TelegramChatID); ok {
		team.TelegramChatID = val
	}
	if val, ok := normalizeOptionalField(req.DatadogWebhookURL); ok {
		team.DatadogWebhookURL = val
	}
	if val, ok := normalizeOptionalField(req.NewRelicWebhookURL); ok {
		team.NewRelicWebhookURL = val
	}
	if val, ok := normalizeOptionalField(req.MicrosoftTeamsWebhookURL); ok {
		team.MicrosoftTeamsWebhookURL = val
	}
	if val, ok := normalizeOptionalField(req.WebhookURL); ok {
		team.WebhookURL = val
	}
	if req.WeeklyReportEnabled != nil {
		team.WeeklyReportEnabled = req.WeeklyReportEnabled
	}

	if err = h.TeamService.UpdateTeam(
		c.Request().Context(),
		team,
	); err != nil {
		c.Log.WithError(err).Debug("failed to update team")

		return echo.ErrInternalServerError
	}

	return c.NoContent(http.StatusNoContent)
}

type PostTestTeamIntegrationRequest struct {
	TeamID  uint   `param:"teamId" validate:"required,numeric,gt=0"`
	Channel string `json:"channel" validate:"required"`
	Target  string `json:"target"`
}

func isSafeWebhookTarget(rawURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return false
		}
	}
	return true
}

func (h *Handlers) PostTestTeamIntegration(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostTestTeamIntegrationRequest](c)
	if err != nil {
		return echo.ErrBadRequest
	}
	team, err := h.TeamService.GetByID(c.Request().Context(), req.TeamID)
	if err != nil {
		return echo.ErrInternalServerError
	}

	target := strings.TrimSpace(req.Target)
	if target == "" {
		switch req.Channel {
		case "slackWebhookUrl", "slack":
			if team.SlackWebhookURL != nil {
				target = *team.SlackWebhookURL
			}
		case "discordWebhookUrl", "discord":
			if team.DiscordWebhookURL != nil {
				target = *team.DiscordWebhookURL
			}
		case "microsoftTeamsWebhookUrl", "msteams":
			if team.MicrosoftTeamsWebhookURL != nil {
				target = *team.MicrosoftTeamsWebhookURL
			}
		case "datadogWebhookUrl", "datadog":
			if team.DatadogWebhookURL != nil {
				target = *team.DatadogWebhookURL
			}
		case "newRelicWebhookUrl", "newrelic":
			if team.NewRelicWebhookURL != nil {
				target = *team.NewRelicWebhookURL
			}
		case "webhookUrl", "webhook":
			if team.WebhookURL != nil {
				target = *team.WebhookURL
			}
		case "telegramChatId", "telegram":
			if team.TelegramChatID != nil {
				target = *team.TelegramChatID
			}
		}
	}

	if target == "" {
		return echo.NewHTTPError(http.StatusBadRequest, "No integration target configured for this channel")
	}
	if req.Channel == "telegramChatId" || req.Channel == "telegram" {
		botToken := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
		if botToken == "" {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "Telegram bot token is not configured on this Hub server")
		}
		teamLabel := team.Name
		if team.DisplayName != nil && *team.DisplayName != "" {
			teamLabel = *team.DisplayName
		}
		tgBody, _ := json.Marshal(map[string]string{
			"chat_id": target,
			"text":    "[Opsway Test] Workspace Telegram integration verified for " + teamLabel + ".",
		})
		tgReq, reqErr := http.NewRequestWithContext(c.Request().Context(), http.MethodPost, "https://api.telegram.org/bot"+botToken+"/sendMessage", bytes.NewReader(tgBody))
		if reqErr != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "Failed to build Telegram API request")
		}
		tgReq.Header.Set("Content-Type", "application/json")
		tgResp, tgErr := (&http.Client{Timeout: 8 * time.Second}).Do(tgReq)
		if tgErr != nil {
			return echo.NewHTTPError(http.StatusBadGateway, "Telegram API request failed: "+tgErr.Error())
		}
		defer tgResp.Body.Close()
		if tgResp.StatusCode >= 400 {
			return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("Telegram rejected chat ID %s (HTTP %d)", target, tgResp.StatusCode))
		}
		return c.JSON(http.StatusOK, map[string]interface{}{
			"status":  "sent",
			"channel": req.Channel,
			"message": "Test message delivered to Telegram chat " + target + ".",
		})
	}
	if !isSafeWebhookTarget(target) {
		return echo.NewHTTPError(http.StatusBadRequest, "Webhook URL must be a public HTTPS endpoint")
	}

	teamLabel := team.Name
	if team.DisplayName != nil && *team.DisplayName != "" {
		teamLabel = *team.DisplayName
	}
	msgText := "[Opsway Test] Workspace integration verified for " + teamLabel + "."
	var payload interface{}
	switch req.Channel {
	case "discordWebhookUrl", "discord":
		payload = map[string]string{"content": msgText}
	case "webhookUrl", "webhook":
		payload = map[string]interface{}{
			"event":     "integration.test",
			"teamId":    team.ID,
			"teamName":  team.Name,
			"message":   msgText,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		}
	default:
		payload = map[string]string{"text": msgText}
	}

	bodyBytes, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(c.Request().Context(), http.MethodPost, target, bytes.NewReader(bodyBytes))
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "Invalid webhook URL")
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadGateway, "Failed to reach webhook endpoint: "+err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return echo.NewHTTPError(http.StatusBadGateway, "Webhook endpoint returned HTTP "+resp.Status)
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"status":  "sent",
		"channel": req.Channel,
	})
}

type DeleteTeamRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gt=0"`
}

func (h *Handlers) DeleteTeam(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[DeleteTeamRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind DeleteTeamRequest")

		return echo.ErrBadRequest
	}

	if err = h.TeamService.Delete(c.Request().Context(), req.TeamID); err != nil {
		c.Log.WithError(err).Debug("failed to delete team")

		return echo.ErrInternalServerError
	}

	if h.DataPlaneCleaner != nil {
		if dpErr := h.DataPlaneCleaner.DeleteAllForTeam(c.Request().Context(), req.TeamID); dpErr != nil {
			c.Log.WithError(dpErr).Warn("failed to clean up BYOC data planes on team delete")
		}
	}

	if h.LifecyclePublisher != nil {
		if pubErr := h.LifecyclePublisher.PublishTeamDeleted(c.Request().Context(), req.TeamID); pubErr != nil {
			c.Log.WithError(pubErr).Warn("failed to publish hub.team.deleted lifecycle event")
		}
	}

	return c.NoContent(http.StatusNoContent)
}

type PostTeamRequest struct {
	Name        string  `json:"name" validate:"required,max=255"`
	DisplayName *string `json:"displayName" validate:"max=255"`
}

type PostTeamResponse struct {
	ID          uint      `json:"id"`
	Name        string    `json:"name"`
	DisplayName *string   `json:"displayName"`
	AvatarURL   *string   `json:"avatarUrl"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func (h *Handlers) PostTeam(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostTeamRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind PostTeamRequest")

		return echo.ErrBadRequest
	}

	t := entities.Team{
		Name:        req.Name,
		DisplayName: req.DisplayName,
	}

	if err := h.TeamService.CreateWithOwnerUserID(c.Request().Context(), &t, c.UserID); err != nil {
		c.Log.WithError(err).Debug("failed to create team")

		return echo.ErrInternalServerError
	}

	res := PostTeamResponse{
		ID:          t.ID,
		Name:        t.Name,
		DisplayName: t.DisplayName,
		CreatedAt:   t.CreatedAt,
		UpdatedAt:   t.UpdatedAt,
	}

	if t.HasAvatar {
		res.AvatarURL = pointer.String(h.TeamService.GetAvatarURLByID(t.ID))
	}

	return c.JSON(http.StatusCreated, res)
}
