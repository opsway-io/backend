package issuetracker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type CreatedIssue struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	URL      string `json:"url"`
}

type GitHubIssueRequest struct {
	APIBaseURL string   // optional, defaults to https://api.github.com
	Owner      string
	Repo       string
	Token      string
	Title      string
	Body       string
	Labels     []string
}

type JiraIssueRequest struct {
	BaseURL     string // e.g. https://yourorg.atlassian.net
	Email       string
	APIToken    string
	ProjectKey  string
	IssueType   string // defaults to Bug
	Summary     string
	Description string
	Labels      []string
}

type Client struct {
	HTTPClient *http.Client
}

func NewClient() *Client {
	return &Client{
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
	}
}

func (c *Client) CreateGitHubIssue(ctx context.Context, req GitHubIssueRequest) (*CreatedIssue, error) {
	if strings.TrimSpace(req.Owner) == "" || strings.TrimSpace(req.Repo) == "" {
		return nil, errors.New("github owner and repo are required")
	}
	if strings.TrimSpace(req.Token) == "" {
		return nil, errors.New("github token is required")
	}
	if strings.TrimSpace(req.Title) == "" {
		return nil, errors.New("issue title is required")
	}

	baseURL := strings.TrimRight(strings.TrimSpace(req.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}

	labels := req.Labels
	if len(labels) == 0 {
		labels = []string{"opsway", "incident"}
	}

	payload, err := json.Marshal(map[string]any{
		"title":  req.Title,
		"body":   req.Body,
		"labels": labels,
	})
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/repos/%s/%s/issues", baseURL, req.Owner, req.Repo)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+req.Token)
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("Content-Type", "application/json")

	res, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("github api returned %d: %s", res.StatusCode, string(body))
	}

	var parsed struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}

	return &CreatedIssue{
		Provider: "GITHUB",
		Key:      fmt.Sprintf("#%d", parsed.Number),
		URL:      parsed.HTMLURL,
	}, nil
}

func (c *Client) CreateJiraIssue(ctx context.Context, req JiraIssueRequest) (*CreatedIssue, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	if baseURL == "" {
		return nil, errors.New("jira baseURL is required")
	}
	if strings.TrimSpace(req.Email) == "" || strings.TrimSpace(req.APIToken) == "" {
		return nil, errors.New("jira email and apiToken are required")
	}
	if strings.TrimSpace(req.ProjectKey) == "" {
		return nil, errors.New("jira projectKey is required")
	}
	if strings.TrimSpace(req.Summary) == "" {
		return nil, errors.New("jira summary is required")
	}

	issueType := strings.TrimSpace(req.IssueType)
	if issueType == "" {
		issueType = "Bug"
	}

	labels := req.Labels
	if len(labels) == 0 {
		labels = []string{"opsway", "incident"}
	}

	payload, err := json.Marshal(map[string]any{
		"fields": map[string]any{
			"project":   map[string]string{"key": req.ProjectKey},
			"summary":   req.Summary,
			"issuetype": map[string]string{"name": issueType},
			"labels":    labels,
			"description": map[string]any{
				"type":    "doc",
				"version": 1,
				"content": []map[string]any{
					{
						"type": "paragraph",
						"content": []map[string]any{
							{"type": "text", "text": req.Description},
						},
					},
				},
			},
		},
	})
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/rest/api/3/issue", baseURL)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	creds := base64.StdEncoding.EncodeToString([]byte(req.Email + ":" + req.APIToken))
	httpReq.Header.Set("Authorization", "Basic "+creds)
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Content-Type", "application/json")

	res, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("jira api returned %d: %s", res.StatusCode, string(body))
	}

	var parsed struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}

	return &CreatedIssue{
		Provider: "JIRA",
		Key:      parsed.Key,
		URL:      fmt.Sprintf("%s/browse/%s", baseURL, parsed.Key),
	}, nil
}
