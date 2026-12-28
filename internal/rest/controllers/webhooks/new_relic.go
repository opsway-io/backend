package webhooks

import (
	"encoding/json"
	"net/http"

	"github.com/labstack/echo/v4"
)

type NewRelicWebhookPayload struct {
	ConditionName string `json:"condition_name"`
	Details       string `json:"details"`
}

func (h *Handlers) PostNewRelicWebhook(c echo.Context) error {
	teamID, err := h.authorizeAlertWebhook(c)
	if err != nil {
		return err
	}
	var payload NewRelicWebhookPayload
	if err := json.NewDecoder(c.Request().Body).Decode(&payload); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid payload")
	}
	if err := h.forwardAlert(c.Request().Context(), teamID, alert{
		Title:         "New Relic Alert: " + payload.ConditionName,
		Summary:       payload.Details,
		SourceProduct: "new_relic",
		SourceRef:     sourceRef("new_relic", payload.ConditionName),
	}); err != nil {
		return err
	}
	return c.String(http.StatusOK, "ok")
}
