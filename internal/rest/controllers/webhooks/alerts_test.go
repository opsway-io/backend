package webhooks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/notification/email/templates"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/team"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeKeys struct{ keys map[string]*entities.APIKey }

func (f *fakeKeys) Create(context.Context, uint, string) (string, error) { return "", nil }
func (f *fakeKeys) CreateWithOptions(context.Context, uint, string, []string, *time.Time) (string, error) {
	return "", nil
}
func (f *fakeKeys) CreateWithMetadata(context.Context, uint, string, []string, *time.Time, string, []string) (string, error) {
	return "", nil
}
func (f *fakeKeys) GetByTeamID(context.Context, uint) (*[]entities.APIKey, error) { return nil, nil }
func (f *fakeKeys) Delete(context.Context, uint, uint) error                      { return nil }
func (f *fakeKeys) GetByPlaintext(_ context.Context, raw string) (*entities.APIKey, error) {
	if k, ok := f.keys[raw]; ok {
		return k, nil
	}
	return nil, errors.New("not found")
}

type captured struct {
	path, auth, tenant string
	headers            http.Header
	body               map[string]any
}

func upstream(t *testing.T, got *[]captured) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		*got = append(*got, captured{path: r.URL.Path, auth: r.Header.Get("Authorization"), tenant: r.Header.Get("X-Opsway-Tenant-ID"), headers: r.Header.Clone(), body: body})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newHandlers(incidentsURL, agentsURL string) *Handlers {
	return &Handlers{
		ApiKeyService: &fakeKeys{keys: map[string]*entities.APIKey{
			"opsway_ingest": {TeamID: 7, Scopes: []string{"ingest"}},
			"opsway_read":   {TeamID: 7, Scopes: []string{"read"}},
			"opsway_other":  {TeamID: 8, Scopes: []string{"all"}},
		}},
		Products: products.NewRegistry(map[string]products.Endpoint{
			"incidents":     {URL: incidentsURL, InternalKey: "incidents-key"},
			"managed_agent": {URL: agentsURL, InternalKey: "agents-key"},
		}, ""),
	}
}

func call(h echo.HandlerFunc, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	c.SetParamNames("teamId")
	c.SetParamValues("7")
	if err := h(c); err != nil {
		e.HTTPErrorHandler(err, c)
	}
	return rec
}

func TestAlertWebhooksRequireTeamIngestKey(t *testing.T) {
	var got []captured
	h := newHandlers(upstream(t, &got).URL, "")
	body := `{"title":"CPU high","body":"95%"}`

	assert.Equal(t, http.StatusUnauthorized, call(h.PostDatadogWebhook, "/webhooks/datadog/7", body, nil).Code)
	assert.Equal(t, http.StatusUnauthorized, call(h.PostDatadogWebhook, "/webhooks/datadog/7", body, map[string]string{"Authorization": "Bearer opsway_other"}).Code, "key of another team")
	assert.Equal(t, http.StatusForbidden, call(h.PostDatadogWebhook, "/webhooks/datadog/7", body, map[string]string{"X-Opsway-Key": "opsway_read"}).Code, "read-only key")
	assert.Empty(t, got)

	rec := call(h.PostDatadogWebhook, "/webhooks/datadog/7?key=opsway_ingest", body, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, got, 1)
	assert.Equal(t, "/v1/ingest/alert", got[0].path)
	assert.Equal(t, "Bearer incidents-key", got[0].auth)
	assert.Equal(t, "team_7", got[0].tenant)
	assert.Equal(t, "Datadog Alert: CPU high", got[0].body["title"])
	assert.Equal(t, "datadog:cpu high", got[0].body["sourceRef"])
}

func TestPrometheusWebhookForwardsFiringAndResolved(t *testing.T) {
	var got []captured
	h := newHandlers(upstream(t, &got).URL, "")
	auth := map[string]string{"Authorization": "Bearer opsway_ingest"}
	payload := `{"status":"%s","alerts":[{"status":"%s","labels":{"alertname":"DiskFull","instance":"db-1","severity":"critical","job":"postgres"}}]}`

	rec := call(h.PostPrometheusWebhook, "/webhooks/prometheus/7", strings.NewReplacer("%s", "firing").Replace(payload), auth)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = call(h.PostPrometheusWebhook, "/webhooks/prometheus/7", strings.NewReplacer("%s", "resolved").Replace(payload), auth)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	require.Len(t, got, 2)
	assert.Equal(t, "SEV1", got[0].body["severity"])
	assert.Equal(t, "postgres", got[0].body["serviceName"])
	assert.Nil(t, got[0].body["status"])
	assert.Equal(t, "resolved", got[1].body["status"])
	assert.Equal(t, got[0].body["sourceRef"], got[1].body["sourceRef"], "firing and resolved share a sourceRef")
}

func TestCloudWatchAndGenericWebhooksMapResolvedStates(t *testing.T) {
	var got []captured
	h := newHandlers(upstream(t, &got).URL, "")
	auth := map[string]string{"Authorization": "Bearer opsway_ingest"}

	require.Equal(t, http.StatusOK, call(h.PostCloudWatchWebhook, "/", `{"AlarmName":"5xx","NewStateValue":"OK","Region":"eu-west-1"}`, auth).Code)
	require.Equal(t, http.StatusOK, call(h.PostGenericInboundWebhook, "/", `{"title":"API","status":"down","source":"Pingdom"}`, auth).Code)
	require.Len(t, got, 2)
	assert.Equal(t, "resolved", got[0].body["status"])
	assert.Equal(t, "[Pingdom] API", got[1].body["title"])
	assert.Nil(t, got[1].body["status"])
}

func TestAgentWebhookPassesSignatureThrough(t *testing.T) {
	var got []captured
	h := newHandlers("", upstream(t, &got).URL)

	rec := call(h.PostAgentWebhook("github"), "/webhooks/github/7", `{"repository":{"name":"api"}}`, map[string]string{
		"X-Hub-Signature-256": "sha256=abc",
		"X-GitHub-Event":      "deployment_status",
		"Cookie":              "session=secret",
	})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Len(t, got, 1)
	assert.Equal(t, "/v1/webhooks/github/7", got[0].path)
	assert.Equal(t, "sha256=abc", got[0].headers.Get("X-Hub-Signature-256"))
	assert.Equal(t, "deployment_status", got[0].headers.Get("X-GitHub-Event"))
	assert.Empty(t, got[0].headers.Get("Cookie"), "unrelated headers are not forwarded")
}

func TestWebhooksFailWhenProductNotDeployed(t *testing.T) {
	h := &Handlers{ApiKeyService: &fakeKeys{keys: map[string]*entities.APIKey{"opsway_ingest": {TeamID: 7}}}, Products: products.NewRegistry(nil, "")}
	assert.Equal(t, http.StatusServiceUnavailable, call(h.PostGenericInboundWebhook, "/", `{"title":"x"}`, map[string]string{"Authorization": "Bearer opsway_ingest"}).Code)
	assert.Equal(t, http.StatusServiceUnavailable, call(h.PostAgentWebhook("sentry"), "/", `{}`, nil).Code)
}

type fakeEmailSender struct {
	mu   sync.Mutex
	sent []string
	done chan struct{}
}

func (f *fakeEmailSender) Send(_ context.Context, _ string, to string, _ templates.Template) error {
	f.mu.Lock()
	f.sent = append(f.sent, to)
	f.mu.Unlock()
	select {
	case f.done <- struct{}{}:
	default:
	}
	return nil
}

type fakeTeamService struct {
	team.Service
	users []team.TeamUser
}

func (f *fakeTeamService) GetUsersByID(_ context.Context, _ uint, _ *int, _ *int, _ *string, _ *entities.TeamRole) (*[]team.TeamUser, error) {
	return &f.users, nil
}

func TestPrometheusCriticalAlertEmailsAdminsOnly(t *testing.T) {
	var got []captured
	mailer := &fakeEmailSender{done: make(chan struct{}, 4)}
	h := newHandlers(upstream(t, &got).URL, "")
	h.EmailSender = mailer
	h.TeamService = &fakeTeamService{users: []team.TeamUser{
		{User: entities.User{Name: "Owner", Email: "owner@opsway.eu"}, Role: entities.TeamRoleOwner},
		{User: entities.User{Name: "Member", Email: "member@opsway.eu"}, Role: entities.TeamRoleMember},
	}}
	auth := map[string]string{"Authorization": "Bearer opsway_ingest"}

	// Warning & resolved alerts must not send critical email
	require.Equal(t, http.StatusOK, call(h.PostPrometheusWebhook, "/webhooks/prometheus/7",
		`{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"Warn","severity":"warning"}}]}`, auth).Code)
	require.Equal(t, http.StatusOK, call(h.PostPrometheusWebhook, "/webhooks/prometheus/7",
		`{"status":"resolved","alerts":[{"status":"resolved","labels":{"alertname":"DiskFull","severity":"critical"}}]}`, auth).Code)

	// Critical firing alert must email Owner (not Member)
	require.Equal(t, http.StatusOK, call(h.PostPrometheusWebhook, "/webhooks/prometheus/7",
		`{"status":"firing","alerts":[{"status":"firing","labels":{"alertname":"OpswayRustFSDown","severity":"critical","namespace":"rustfs"},"annotations":{"summary":"RustFS down"}}]}`, auth).Code)

	select {
	case <-mailer.done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for critical alert email")
	}
	mailer.mu.Lock()
	defer mailer.mu.Unlock()
	assert.Equal(t, []string{"owner@opsway.eu"}, mailer.sent)
}
