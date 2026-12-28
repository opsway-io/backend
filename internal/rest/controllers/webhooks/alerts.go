package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
)

// Third-party alert webhooks (Datadog, New Relic, Prometheus, CloudWatch and
// the generic inbound format) are normalized here and handed to the
// incidents product, which owns incidents. GitHub, Sentry and GitOps
// webhooks belong to the agents product and are passed through unchanged so
// agents can verify their per-team signature.

// alert is the incidents product's /v1/ingest/alert payload.
type alert struct {
	Title         string `json:"title"`
	Summary       string `json:"summary,omitempty"`
	Severity      string `json:"severity,omitempty"`
	SourceProduct string `json:"sourceProduct"`
	SourceRef     string `json:"sourceRef"`
	ServiceName   string `json:"serviceName,omitempty"`
	Status        string `json:"status,omitempty"`
}

// sourceRef identifies an alert across its firing and resolved notifications.
func sourceRef(provider, name string) string {
	return provider + ":" + strings.ToLower(strings.TrimSpace(name))
}

// severityFromLabel maps common provider severity labels to incident severities.
func severityFromLabel(label string) string {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "critical", "page", "p1", "sev1":
		return "SEV1"
	case "warning", "warn", "p3", "sev3":
		return "SEV3"
	case "info", "low", "p4", "sev4":
		return "SEV4"
	}
	return "SEV2"
}

func webhookKey(c echo.Context) string {
	if auth := strings.TrimSpace(c.Request().Header.Get("Authorization")); strings.HasPrefix(auth, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	}
	if key := strings.TrimSpace(c.Request().Header.Get("X-Opsway-Key")); key != "" {
		return key
	}
	// Some providers (e.g. CloudWatch via SNS) can only configure a URL.
	return strings.TrimSpace(c.QueryParam("key"))
}

// authorizeAlertWebhook requires a team API key with ingest scope for the
// :teamId in the path, so team IDs alone cannot be used to raise incidents.
func (h *Handlers) authorizeAlertWebhook(c echo.Context) (uint, error) {
	teamID, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
	if err != nil || teamID == 0 {
		return 0, echo.NewHTTPError(http.StatusBadRequest, "invalid team id")
	}
	raw := webhookKey(c)
	if !strings.HasPrefix(raw, "opsway_") || h.ApiKeyService == nil {
		return 0, echo.NewHTTPError(http.StatusUnauthorized, "an Opsway API key with ingest scope is required (Authorization: Bearer, X-Opsway-Key or ?key=)")
	}
	key, err := h.ApiKeyService.GetByPlaintext(c.Request().Context(), raw)
	if err != nil || key == nil || key.TeamID != uint(teamID) {
		return 0, echo.ErrUnauthorized
	}
	if !hasIngestScope(key.Scopes) {
		return 0, echo.NewHTTPError(http.StatusForbidden, "API key requires 'ingest', 'admin' or 'all' scope")
	}
	return uint(teamID), nil
}

func hasIngestScope(scopes []string) bool {
	if len(scopes) == 0 {
		return true
	}
	for _, s := range scopes {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "all", "ingest", "admin":
			return true
		}
	}
	return false
}

func (h *Handlers) httpClientOrDefault() *http.Client {
	if h.HTTPClient != nil {
		return h.HTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// forwardAlert sends one normalized alert to the incidents product.
func (h *Handlers) forwardAlert(ctx context.Context, teamID uint, a alert) error {
	ep, ok := h.Products.Endpoint(string(entities.ProductIncidents))
	if !ok {
		return echo.NewHTTPError(http.StatusServiceUnavailable, "incidents service is not configured")
	}
	body, err := json.Marshal(a)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL+"/v1/ingest/alert", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ep.InternalKey)
	req.Header.Set("X-Opsway-Tenant-ID", fmt.Sprintf("team_%d", teamID))
	resp, err := h.httpClientOrDefault().Do(req)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadGateway, "incidents service unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return echo.NewHTTPError(http.StatusBadGateway, fmt.Sprintf("incidents service returned %d: %s", resp.StatusCode, strings.TrimSpace(string(msg))))
	}
	return nil
}

// agentWebhookHeaders are passed through to agents; agents verifies the
// signature headers against the team's webhook secret.
var agentWebhookHeaders = []string{
	"Content-Type",
	"Authorization",
	"X-Opsway-Signature-256",
	"X-Hub-Signature-256",
	"X-GitHub-Event",
	"X-GitHub-Delivery",
	"Sentry-Hook-Resource",
	"Sentry-Hook-Signature",
	"X-Grafana-Signature",
}

// PostAgentWebhook forwards a provider webhook to the agents product.
func (h *Handlers) PostAgentWebhook(provider string) echo.HandlerFunc {
	return func(c echo.Context) error {
		teamID, err := strconv.ParseUint(c.Param("teamId"), 10, 64)
		if err != nil || teamID == 0 {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid team id")
		}
		ep, ok := h.Products.Endpoint(string(entities.ProductManagedAgent))
		if !ok {
			return echo.NewHTTPError(http.StatusServiceUnavailable, "autonomous agents service is not configured")
		}
		body, err := io.ReadAll(io.LimitReader(c.Request().Body, 1<<20))
		if err != nil {
			return echo.ErrBadRequest
		}
		target := fmt.Sprintf("%s/v1/webhooks/%s/%d", ep.URL, provider, teamID)
		req, err := http.NewRequestWithContext(c.Request().Context(), http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			return echo.ErrInternalServerError
		}
		for _, name := range agentWebhookHeaders {
			if v := c.Request().Header.Get(name); v != "" {
				req.Header.Set(name, v)
			}
		}
		resp, err := h.httpClientOrDefault().Do(req)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadGateway, "autonomous agents service unavailable")
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "application/json"
		}
		return c.Blob(resp.StatusCode, ct, respBody)
	}
}
