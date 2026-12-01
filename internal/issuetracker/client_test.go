package issuetracker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateGitHubIssue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/opsway-io/backend/issues" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer ghp_secret" {
			t.Fatalf("unexpected auth header: %s", r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":   42,
			"html_url": "https://github.com/opsway-io/backend/issues/42",
		})
	}))
	defer srv.Close()

	c := NewClient()
	got, err := c.CreateGitHubIssue(context.Background(), GitHubIssueRequest{
		APIBaseURL: srv.URL,
		Owner:      "opsway-io",
		Repo:       "backend",
		Token:      "ghp_secret",
		Title:      "[Opsway] Target Down",
		Body:       "Incident details",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Provider != "GITHUB" || got.Key != "#42" || got.URL != "https://github.com/opsway-io/backend/issues/42" {
		t.Fatalf("unexpected created issue: %+v", got)
	}
}

func TestCreateJiraIssue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/3/issue" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") == "" {
			t.Fatal("missing Basic auth header")
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":  "10001",
			"key": "OPS-123",
		})
	}))
	defer srv.Close()

	c := NewClient()
	got, err := c.CreateJiraIssue(context.Background(), JiraIssueRequest{
		BaseURL:     srv.URL,
		Email:       "ops@opsway.eu",
		APIToken:    "jira_token",
		ProjectKey:  "OPS",
		Summary:     "[Opsway] Target Down",
		Description: "Incident details",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Provider != "JIRA" || got.Key != "OPS-123" || got.URL != srv.URL+"/browse/OPS-123" {
		t.Fatalf("unexpected created issue: %+v", got)
	}
}
