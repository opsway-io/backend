package suite

import (
	"context"
	"testing"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/stretchr/testify/assert"
)

type stubUsers struct {
	user.Service
	byID map[uint]*entities.User
}

func (s stubUsers) GetUserByID(_ context.Context, id uint) (*entities.User, error) {
	return s.byID[id], nil
}

type stubTeams struct{ team.Service }

func (stubTeams) GetUserRole(context.Context, uint, uint) (*entities.TeamRole, error) {
	role := entities.TeamRoleMember
	return &role, nil
}

type fakePager struct{ sms, calls []string }

func (p *fakePager) SendSMS(_ context.Context, to, _ string) error {
	p.sms = append(p.sms, to)
	return nil
}

func (p *fakePager) Call(_ context.Context, to, _ string) error {
	p.calls = append(p.calls, to)
	return nil
}

func TestDispatchDeliversRequestedChannelsToTargetUsers(t *testing.T) {
	phone := "+4512345678"
	users := stubUsers{byID: map[uint]*entities.User{
		1: {ID: 1, Name: "On-call", PhoneNumber: &phone},
		2: {ID: 2, Name: "No phone"},
	}}
	teams := stubTeams{}

	p := &fakePager{}
	h := &Handlers{UserService: users, TeamService: teams, Pager: p}
	dispatched, failed := h.executeNotificationDispatch(context.Background(), &entities.Team{ID: 9}, 9, InternalNotificationDispatchRequest{
		Product:        "monitoring",
		Title:          "API down",
		Body:           "503s",
		TargetUserIDs:  []uint{1, 2},
		TargetChannels: []string{"sms", "voice"},
	})

	assert.ElementsMatch(t, []string{"sms:1", "voice:1"}, dispatched)
	assert.ElementsMatch(t, []string{"sms:2", "voice:2"}, failed, "users without a phone number cannot be paged by SMS/voice")
	assert.Equal(t, []string{phone}, p.sms)
	assert.Equal(t, []string{phone}, p.calls)
}
