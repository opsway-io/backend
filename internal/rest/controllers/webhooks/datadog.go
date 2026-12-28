package webhooks

import (
	"encoding/json"
	"net/http"

	"github.com/labstack/echo/v4"
)

type DatadogWebhookPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (h *Handlers) PostDatadogWebhook(c echo.Context) error {
	teamID, err := h.authorizeAlertWebhook(c)
	if err != nil {
		return err
	}
	var payload DatadogWebhookPayload
	if err := json.NewDecoder(c.Request().Body).Decode(&payload); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid payload")
	}
	if err := h.forwardAlert(c.Request().Context(), teamID, alert{
		Title:         "Datadog Alert: " + payload.Title,
		Summary:       payload.Body,
		SourceProduct: "datadog",
		SourceRef:     sourceRef("datadog", payload.Title),
	}); err != nil {
		return err
	}
	return c.String(http.StatusOK, "ok")
}
