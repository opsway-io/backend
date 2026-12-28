package hubsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type cachedAPIKey struct {
	resp      ValidateAPIKeyResponse
	fetchedAt time.Time
}

type cachedQuota struct {
	resp      QuotaStateResponse
	fetchedAt time.Time
}

type Client struct {
	hubURL      string
	internalKey string
	httpClient  *http.Client
	cacheTTL    time.Duration
	JWKS        *JWKSVerifier

	mu          sync.RWMutex
	apiKeyCache map[string]cachedAPIKey
	quotaCache  map[string]cachedQuota
}

func NewClient(hubURL, internalKey string) *Client {
	base := strings.TrimRight(strings.TrimSpace(hubURL), "/")
	return &Client{
		hubURL:      base,
		internalKey: strings.TrimSpace(internalKey),
		httpClient:  &http.Client{Timeout: 5 * time.Second},
		cacheTTL:    60 * time.Second,
		JWKS:        NewJWKSVerifier(base + "/.well-known/jwks.json"),
		apiKeyCache: map[string]cachedAPIKey{},
		quotaCache:  map[string]cachedQuota{},
	}
}

func (c *Client) InternalKey() string {
	return c.internalKey
}

func (c *Client) HubURL() string {
	return c.hubURL
}

func (c *Client) InvalidateTenant(tenant string) {
	tenant = strings.TrimSpace(tenant)
	c.mu.Lock()
	defer c.mu.Unlock()
	if tenant == "" {
		c.quotaCache = map[string]cachedQuota{}
		c.apiKeyCache = map[string]cachedAPIKey{}
		return
	}
	for k := range c.quotaCache {
		if strings.HasPrefix(k, tenant+":") {
			delete(c.quotaCache, k)
		}
	}
	for k, entry := range c.apiKeyCache {
		if entry.resp.Tenant == tenant || (entry.resp.TeamID > 0 && fmt.Sprintf("team_%d", entry.resp.TeamID) == tenant) {
			delete(c.apiKeyCache, k)
		}
	}
}

func (c *Client) InvalidateAPIKeyPrefix(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if prefix == "" {
		c.apiKeyCache = map[string]cachedAPIKey{}
		return
	}
	for k := range c.apiKeyCache {
		if strings.HasPrefix(k, prefix) {
			delete(c.apiKeyCache, k)
		}
	}
}

func (c *Client) ValidateAPIKey(ctx context.Context, rawKey string) (*ValidateAPIKeyResponse, error) {
	rawKey = strings.TrimSpace(rawKey)
	if rawKey == "" {
		return nil, errors.New("empty api key")
	}

	c.mu.RLock()
	if cached, ok := c.apiKeyCache[rawKey]; ok && time.Since(cached.fetchedAt) < c.cacheTTL {
		resp := cached.resp
		c.mu.RUnlock()
		return &resp, nil
	}
	c.mu.RUnlock()

	body, _ := json.Marshal(map[string]string{"apiKey": rawKey})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.hubURL+"/v1/internal/validate-api-key", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.internalKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hubsdk: api key validation failed with status %d", resp.StatusCode)
	}

	var parsed ValidateAPIKeyResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	if !parsed.Valid {
		return nil, errors.New("invalid api key")
	}

	c.mu.Lock()
	if len(c.apiKeyCache) > 2048 {
		c.apiKeyCache = map[string]cachedAPIKey{}
	}
	c.apiKeyCache[rawKey] = cachedAPIKey{resp: parsed, fetchedAt: time.Now()}
	c.mu.Unlock()

	return &parsed, nil
}

func (c *Client) GetQuotaState(ctx context.Context, tenant, product string) (*QuotaStateResponse, error) {
	cacheKey := tenant + ":" + product
	c.mu.RLock()
	if cached, ok := c.quotaCache[cacheKey]; ok && time.Since(cached.fetchedAt) < c.cacheTTL {
		resp := cached.resp
		c.mu.RUnlock()
		return &resp, nil
	}
	c.mu.RUnlock()

	qURL := fmt.Sprintf("%s/v1/internal/quota-state?tenant=%s&product=%s",
		c.hubURL, url.QueryEscape(tenant), url.QueryEscape(product))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qURL, nil)
	if err != nil {
		return nil, err
	}
	if c.internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.internalKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hubsdk: quota state returned %d", resp.StatusCode)
	}

	var parsed QuotaStateResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}

	c.mu.Lock()
	c.quotaCache[cacheKey] = cachedQuota{resp: parsed, fetchedAt: time.Now()}
	c.mu.Unlock()
	return &parsed, nil
}

func (c *Client) IngestUsage(ctx context.Context, payload UsageIngestPayload) error {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.hubURL+"/v1/internal/usage/ingest", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.internalKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("hubsdk: usage ingest returned %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) DispatchNotification(ctx context.Context, env NotificationEnvelope) error {
	body, _ := json.Marshal(env)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.hubURL+"/v1/internal/notifications/dispatch", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.internalKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("hubsdk: notification dispatch returned %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) EmitAgentEvent(ctx context.Context, payload AgentEventPayload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.hubURL+"/v1/internal/agent-events", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.internalKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("hubsdk: agent event dispatch returned %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) GetTeamMembers(ctx context.Context, teamID uint) ([]TeamMember, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/v1/internal/teams/%d/members", c.hubURL, teamID), nil)
	if err != nil {
		return nil, err
	}
	if c.internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.internalKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hubsdk: team members returned %d", resp.StatusCode)
	}
	var parsed struct {
		Members []TeamMember `json:"members"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	return parsed.Members, nil
}

type TeamIntegrations struct {
	TeamID                   uint   `json:"teamId"`
	TeamName                 string `json:"teamName"`
	SlackWebhookURL          string `json:"slackWebhookUrl"`
	DiscordWebhookURL        string `json:"discordWebhookUrl"`
	MicrosoftTeamsWebhookURL string `json:"microsoftTeamsWebhookUrl"`
	WebhookURL               string `json:"webhookUrl"`
	TelegramChatID           string `json:"telegramChatId"`
	DatadogWebhookURL        string `json:"datadogWebhookUrl"`
	NewRelicWebhookURL       string `json:"newRelicWebhookUrl"`
	GitHubOwner              string `json:"githubOwner"`
	GitHubRepo               string `json:"githubRepo"`
	GitHubToken              string `json:"githubToken"`
	JiraBaseURL              string `json:"jiraBaseUrl"`
	JiraEmail                string `json:"jiraEmail"`
	JiraAPIToken             string `json:"jiraApiToken"`
	JiraProjectKey           string `json:"jiraProjectKey"`
}

func (c *Client) GetTeamIntegrations(ctx context.Context, teamID uint) (*TeamIntegrations, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/v1/internal/teams/%d/integrations", c.hubURL, teamID), nil)
	if err != nil {
		return nil, err
	}
	if c.internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.internalKey)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hubsdk: team integrations returned %d", resp.StatusCode)
	}
	var parsed TeamIntegrations
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}
