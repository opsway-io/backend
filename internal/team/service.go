package team

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/notification/email/templates"
	"github.com/opsway-io/backend/internal/storage"
	"github.com/pkg/errors"
)

var (
	ErrAlreadyOnTeam          = errors.New("user is already on team")
	ErrInvalidInvitationToken = errors.New("invalid invitation token")
	ErrInvitationNotFound     = errors.New("invitation not found or expired")
	ErrEmailMismatch          = errors.New("token email does not match user email")
	ErrInvalidRole            = errors.New("invalid role")
	ErrInvalidTeamID          = errors.New("invalid team ID")
)

type Config struct {
	AvatarBucket     string        `mapstructure:"avatars" default:"avatars"`
	InvitationExpiry time.Duration `mapstructure:"invitation_expiry" default:"168h"` // 7 days default
	InvitationSecret string        `mapstructure:"invitation_secret" required:"true"`
	ApplicationURL   string        `mapstructure:"application_url" required:"true"`
}

type Service interface {
	CreateWithOwnerUserID(ctx context.Context, team *entities.Team, ownerUserID uint) error

	GetByID(ctx context.Context, teamId uint) (*entities.Team, error)

	GetByStripeID(ctx context.Context, stripeID string) (*entities.Team, error)

	GetTeamsAndRoleByUserID(ctx context.Context, userID uint) (*[]TeamAndRole, error)
	GetUsersByID(ctx context.Context, teamId uint, offset *int, limit *int, query *string, role *entities.TeamRole) (*[]TeamUser, error)
	GetTeamUserCount(ctx context.Context, teamId uint) (int64, error)
	GetUserRole(ctx context.Context, teamID, userID uint) (*entities.TeamRole, error)
	UpdateUserRole(ctx context.Context, teamID, userID uint, role entities.TeamRole) error

	UpdateBilling(ctx context.Context, teamID uint, customerID string, plan string) error
	UpdateTeam(ctx context.Context, team *entities.Team) error

	RemoveUser(ctx context.Context, teamID, userID uint) error
	UpdateDisplayName(ctx context.Context, teamID uint, displayName string) error

	Delete(ctx context.Context, id uint) error
	UploadAvatar(ctx context.Context, teamID uint, file io.Reader) error
	DeleteAvatar(ctx context.Context, teamID uint) error
	GetAvatarURLByID(teamID uint) (URL string)

	IsNameAvailable(ctx context.Context, name string) (bool, error)

	GetTeamInvitations(ctx context.Context, teamID uint) (*[]entities.TeamInvitation, error)
	DeleteTeamInvitation(ctx context.Context, teamID uint, email string) error
	InviteByEmail(ctx context.Context, teamID uint, role entities.TeamRole, email string) error
	// AddUser makes userID a member with role (used by SSO/SCIM provisioning).
	AddUser(ctx context.Context, teamID, userID uint, role entities.TeamRole) error
	GenerateInviteLink(ctx context.Context, teamID uint, role entities.TeamRole, email string) (string, error)
	AcceptInviteByToken(ctx context.Context, token string, user *entities.User) error
}

type ServiceImpl struct {
	config     Config
	repository Repository
	storage    storage.Service
	email      email.Sender
	cache      Cache
}

func NewService(cfg Config, repository Repository, storage storage.Service, email email.Sender, cache Cache) Service {
	return &ServiceImpl{
		config:     cfg,
		repository: repository,
		storage:    storage,
		email:      email,
		cache:      cache,
	}
}

func (s *ServiceImpl) GetByID(ctx context.Context, id uint) (*entities.Team, error) {
	if cachedTeam, err := s.cache.GetTeam(ctx, id); err == nil && cachedTeam != nil {
		return cachedTeam, nil
	}
	team, err := s.repository.GetByID(ctx, id)
	if err == nil {
		_ = s.cache.SetTeam(ctx, team, 5*time.Minute)
	}
	return team, err
}

func (s *ServiceImpl) GetByStripeID(ctx context.Context, stripeID string) (*entities.Team, error) {
	return s.repository.GetByStripeID(ctx, stripeID)
}

func (s *ServiceImpl) CreateWithOwnerUserID(ctx context.Context, team *entities.Team, ownerUserID uint) error {
	return s.repository.CreateWithOwnerUserID(ctx, team, ownerUserID)
}

func (s *ServiceImpl) UpdateDisplayName(ctx context.Context, teamID uint, displayName string) error {
	err := s.repository.UpdateDisplayName(ctx, teamID, displayName)
	if err == nil {
		_ = s.cache.DeleteTeam(ctx, teamID)
	}
	return err
}

func (s *ServiceImpl) Delete(ctx context.Context, id uint) error {
	if err := s.DeleteAvatar(ctx, id); err != nil {
		if !errors.Is(err, storage.ErrNotFound) {
			return errors.Wrap(err, "failed to delete avatar")
		}
	}

	err := s.repository.Delete(ctx, id)
	if err == nil {
		_ = s.cache.DeleteTeam(ctx, id)
		_ = s.cache.DeleteTeamUserCount(ctx, id)
	}
	return err
}

func (s *ServiceImpl) GetTeamUserCount(ctx context.Context, teamId uint) (int64, error) {
	if cachedCount, err := s.cache.GetTeamUserCount(ctx, teamId); err == nil {
		return cachedCount, nil
	}
	count, err := s.repository.GetTeamUserCount(ctx, teamId)
	if err == nil {
		_ = s.cache.SetTeamUserCount(ctx, teamId, count, 5*time.Minute)
	}
	return count, err
}

func (s *ServiceImpl) GetUsersByID(ctx context.Context, teamId uint, offset *int, limit *int, query *string, role *entities.TeamRole) (*[]TeamUser, error) {
	return s.repository.GetUsersByID(ctx, teamId, offset, limit, query, role)
}

func (s *ServiceImpl) GetUserRole(ctx context.Context, teamID, userID uint) (*entities.TeamRole, error) {
	return s.repository.GetUserRole(ctx, teamID, userID)
}

func (s *ServiceImpl) AddUser(ctx context.Context, teamID, userID uint, role entities.TeamRole) error {
	err := s.repository.AddUser(ctx, teamID, userID, role)
	if err == nil {
		_ = s.cache.DeleteTeamUserCount(ctx, teamID)
	}
	return err
}

func (s *ServiceImpl) RemoveUser(ctx context.Context, teamID, userID uint) error {
	err := s.repository.RemoveUser(ctx, teamID, userID)
	if err == nil {
		_ = s.cache.DeleteTeamUserCount(ctx, teamID)
	}
	return err
}

func (s *ServiceImpl) UploadAvatar(ctx context.Context, teamID uint, file io.Reader) error {
	key := s.getAvatarKey(teamID)

	err := s.storage.PutFile(ctx, "avatars", key, file)
	if err != nil {
		return errors.Wrap(err, "failed to upload avatar to storage")
	}

	if err := s.repository.Update(ctx, &entities.Team{
		ID:        teamID,
		HasAvatar: true,
	}); err != nil {
		return errors.Wrap(err, "failed to update team")
	}

	_ = s.cache.DeleteTeam(ctx, teamID)

	return nil
}

func (s *ServiceImpl) DeleteAvatar(ctx context.Context, teamID uint) error {
	if err := s.repository.Update(ctx, &entities.Team{
		ID:        teamID,
		HasAvatar: false,
	}); err != nil {
		return errors.Wrap(err, "failed to update team")
	}

	key := s.getAvatarKey(teamID)

	err := s.storage.DeleteFile(ctx, "avatars", key)
	if err != nil {
		return errors.Wrap(err, "failed to delete avatar from storage")
	}

	_ = s.cache.DeleteTeam(ctx, teamID)

	return nil
}

func (s *ServiceImpl) GetAvatarURLByID(teamID uint) string {
	key := s.getAvatarKey(teamID)

	return s.storage.GetPublicFileURL("avatars", key)
}

func (s *ServiceImpl) UpdateUserRole(ctx context.Context, teamID, userID uint, role entities.TeamRole) error {
	err := s.repository.UpdateUserRole(ctx, teamID, userID, role)
	if err != nil {
		return err
	}

	if role == entities.TeamRoleAdmin || role == entities.TeamRoleOwner {
		team, err := s.GetByID(ctx, teamID)
		if err == nil {
			offset, limit := 0, 100
			users, err := s.GetUsersByID(ctx, teamID, &offset, &limit, nil, nil)
			if err == nil && users != nil {
				for _, u := range *users {
					if u.ID == userID {
						userName := u.Name
						if u.DisplayName != nil {
							userName = *u.DisplayName
						}

						_ = s.email.Send(
							ctx,
							"",
							u.Email,
							&templates.RoleChangedTemplate{
								UserName:     userName,
								NewRole:      string(role),
								TeamName:     team.Name,
								DashboardURL: fmt.Sprintf("%s/dashboard", s.config.ApplicationURL),
							},
						)
						break
					}
				}
			}
		}
	}

	return nil
}

func (s *ServiceImpl) UpdateBilling(ctx context.Context, teamID uint, customerID string, plan string) error {
	err := s.repository.UpdateBilling(ctx, teamID, customerID, plan)
	if err == nil {
		_ = s.cache.DeleteTeam(ctx, teamID)
	}
	return err
}

func (s *ServiceImpl) UpdateTeam(ctx context.Context, team *entities.Team) error {
	err := s.repository.UpdateTeam(ctx, team)
	if err == nil {
		_ = s.cache.DeleteTeam(ctx, team.ID)
	}
	return err
}

func (s *ServiceImpl) GetTeamsAndRoleByUserID(ctx context.Context, userID uint) (*[]TeamAndRole, error) {
	return s.repository.GetTeamsAndRoleByUserID(ctx, userID)
}

func (s *ServiceImpl) IsNameAvailable(ctx context.Context, name string) (bool, error) {
	return s.repository.IsNameAvailable(ctx, name)
}

func (s *ServiceImpl) InviteByEmail(ctx context.Context, teamID uint, role entities.TeamRole, email string) error {
	// Check if user is already on the team
	isOnTeam, err := s.repository.IsUserOnTeamByEmail(ctx, teamID, email)
	if err != nil {
		return errors.Wrap(err, "failed to check if user is on team")
	}
	if isOnTeam {
		return ErrAlreadyOnTeam
	}

	// Get team name
	team, err := s.repository.GetByID(ctx, teamID)
	if err != nil {
		return errors.Wrap(err, "failed to get team")
	}

	// Generate invite link
	link, err := s.GenerateInviteLink(ctx, teamID, role, email)
	if err != nil {
		return errors.Wrap(err, "failed to generate invite link")
	}

	// Extract the token part from the link to store in DB
	// The link looks like: URL/login/team/invite?token=TOKEN
	token := link[len(fmt.Sprintf("%s/login/team/invite?token=", s.config.ApplicationURL)):]

	invitation := &entities.TeamInvitation{
		TeamID: teamID,
		Email:  email,
		Role:   role,
		Token:  token,
	}

	if err := s.repository.CreateTeamInvitation(ctx, invitation); err != nil {
		return errors.Wrap(err, "failed to create team invitation")
	}

	// Send email
	if err := s.email.Send(
		ctx,
		"",
		email,
		&templates.TeamInvitationTemplate{
			TeamName:       team.Name,
			ActivationLink: link,
		},
	); err != nil {
		return errors.Wrap(err, "failed to send email")
	}

	return nil
}

func (s *ServiceImpl) GenerateInviteLink(ctx context.Context, teamID uint, role entities.TeamRole, email string) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"exp":     time.Now().Add(s.config.InvitationExpiry).Unix(),
		"type":    "team-invite",
		"sub":     email,
		"team_id": teamID,
		"role":    role,
	})

	tokenString, err := token.SignedString([]byte(s.config.InvitationSecret))
	if err != nil {
		return "", errors.Wrap(err, "failed to sign token")
	}

	return fmt.Sprintf("%s/login/team/invite?token=%s", s.config.ApplicationURL, tokenString), nil
}

func (s *ServiceImpl) AcceptInviteByToken(ctx context.Context, tokenString string, user *entities.User) error {
	// Parse and validate token
	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}

		return []byte(s.config.InvitationSecret), nil
	})
	if err != nil {
		return errors.Wrap(ErrInvalidInvitationToken, err.Error())
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok || !token.Valid {
		return ErrInvalidInvitationToken
	}

	// Verify the token exists in the database
	invitation, err := s.repository.GetTeamInvitationByToken(ctx, tokenString)
	if err != nil {
		return ErrInvitationNotFound
	}

	// Check token type
	if claims["type"] != "team-invite" {
		return ErrInvalidInvitationToken
	}

	// Check user email matches token email (case-insensitive)
	sub, ok := claims["sub"].(string)
	if !ok || !strings.EqualFold(strings.TrimSpace(sub), strings.TrimSpace(user.Email)) {
		return ErrEmailMismatch
	}

	// Get role
	role, err := entities.TeamRoleFrom(claims["role"])
	if err != nil {
		return errors.Wrap(ErrInvalidRole, err.Error())
	}

	// Get team ID
	teamIDFloat64, ok := claims["team_id"].(float64)
	if !ok {
		return ErrInvalidTeamID
	}

	teamID := uint(teamIDFloat64)

	// Add user to team
	if err := s.repository.AddUser(
		ctx,
		uint(teamID),
		user.ID,
		role,
	); err != nil {
		return errors.Wrap(err, "failed to add user to team")
	}

	_ = s.cache.DeleteTeamUserCount(ctx, teamID)

	// Delete the invitation since it has been accepted
	_ = s.repository.DeleteTeamInvitation(ctx, invitation.TeamID, invitation.Email)

	return nil
}

func (s *ServiceImpl) GetTeamInvitations(ctx context.Context, teamID uint) (*[]entities.TeamInvitation, error) {
	return s.repository.GetTeamInvitations(ctx, teamID)
}

func (s *ServiceImpl) DeleteTeamInvitation(ctx context.Context, teamID uint, email string) error {
	return s.repository.DeleteTeamInvitation(ctx, teamID, email)
}

func (s *ServiceImpl) getAvatarKey(teamID uint) string {
	return fmt.Sprintf("teams/%d", teamID)
}
