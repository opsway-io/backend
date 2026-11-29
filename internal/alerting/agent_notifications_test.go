package alerting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/event/events"
	"github.com/opsway-io/backend/internal/notification/email/templates"
	"github.com/opsway-io/backend/internal/team"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubTeamService struct {
	team.Service
	t     *entities.Team
	users []team.TeamUser
}

func (s *stubTeamService) GetByID(ctx context.Context, id uint) (*entities.Team, error) {
	return s.t, nil
}

func (s *stubTeamService) GetUsersByID(ctx context.Context, teamID uint, offset *int, limit *int, query *string, role *entities.TeamRole) (*[]team.TeamUser, error) {
	return &s.users, nil
}

type stubEmailSender struct {
	mu   sync.Mutex
	sent []struct {
		name    string
		email   string
		subject string
	}
}

func (s *stubEmailSender) Send(ctx context.Context, name string, to string, tpl templates.Template) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, struct {
		name    string
		email   string
		subject string
	}{name: name, email: to, subject: tpl.Subject()})
	return nil
}

func TestProcessAgentActionRequiredMessage_MultiChannel(t *testing.T) {
	var mu sync.Mutex
	received := map[string]map[string]interface{}{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		received[r.URL.Path] = body
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	slackURL := srv.URL + "/slack"
	discordURL := srv.URL + "/discord"
	teamsURL := srv.URL + "/teams"
	webhookURL := srv.URL + "/webhook"
	displayName := "Alice SRE"

	emailStub := &stubEmailSender{}
	w := &worker{
		config: WorkerConfig{ApplicationURL: "https://my.opsway.eu"},
		teamService: &stubTeamService{
			t: &entities.Team{
				ID:                       7,
				SlackWebhookURL:          &slackURL,
				DiscordWebhookURL:        &discordURL,
				MicrosoftTeamsWebhookURL: &teamsURL,
				WebhookURL:               &webhookURL,
			},
			users: []team.TeamUser{
				{User: entities.User{ID: 1, Email: "alice@opsway.eu", DisplayName: &displayName}},
			},
		},
		emailSender: emailStub,
		logger:      logrus.NewEntry(logrus.New()),
	}

	incID := uint(42)
	ev := events.AgentActionRequiredEvent{
		TeamID:            7,
		InvestigationID:   101,
		InvestigationUUID: "inv-uuid-101",
		IncidentID:        &incID,
		ServiceName:       "checkout-api",
		RootCauseSummary:  "Redis timeout causing 503 responses",
		Actions: []events.AgentActionSummary{
			{
				ID:            9,
				Title:         "Restart checkout-api pods",
				ActionType:    "K8S_ROLLOUT_RESTART",
				DiffOrCommand: "kubectl rollout restart deploy/checkout-api",
			},
		},
		Channels: []string{"email", "slack", "discord", "microsoft_teams", "webhook"},
	}

	raw, err := json.Marshal(ev)
	require.NoError(t, err)

	w.processAgentActionRequiredMessage(context.Background(), raw)

	// Verify email sent
	require.Len(t, emailStub.sent, 1)
	assert.Equal(t, "alice@opsway.eu", emailStub.sent[0].email)
	assert.Contains(t, emailStub.sent[0].subject, "checkout-api")

	// Verify Slack, Discord, Teams, and Generic Webhook payloads
	require.Contains(t, received, "/slack")
	assert.NotEmpty(t, received["/slack"]["blocks"])

	require.Contains(t, received, "/discord")
	assert.NotEmpty(t, received["/discord"]["embeds"])

	require.Contains(t, received, "/teams")
	assert.Equal(t, "MessageCard", received["/teams"]["@type"])

	require.Contains(t, received, "/webhook")
	assert.Equal(t, "agent.action_required", received["/webhook"]["event"])
	assert.Equal(t, "https://my.opsway.eu/incidents/42", received["/webhook"]["dashboardUrl"])
}
