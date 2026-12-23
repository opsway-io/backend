package sso

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/user"
)

var (
	ErrSCIMNotFound = errors.New("scim: user not found")
	ErrSCIMConflict = errors.New("scim: user already exists")
	ErrSCIMInvalid  = errors.New("scim: invalid request")
)

// SCIMUser is the subset of the SCIM 2.0 core User schema Opsway maps:
// userName and the primary email are the account email, active is team
// membership.
type SCIMUser struct {
	ID          uint
	UserName    string
	GivenName   string
	FamilyName  string
	DisplayName string
	Active      bool
	Created     string
	Modified    string
}

func toSCIM(u *entities.User, active bool) SCIMUser {
	given, family, _ := strings.Cut(u.Name, " ")
	display := u.Name
	if u.DisplayName != nil && *u.DisplayName != "" {
		display = *u.DisplayName
	}
	return SCIMUser{
		ID: u.ID, UserName: u.Email, GivenName: given, FamilyName: family, DisplayName: display, Active: active,
		Created: u.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), Modified: u.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
}

func (s *Service) isInactive(ctx context.Context, teamID, userID uint) bool {
	var n int64
	s.db.WithContext(ctx).Model(&entities.SCIMInactiveUser{}).Where("team_id = ? AND user_id = ?", teamID, userID).Count(&n)
	return n > 0
}

func (s *Service) setInactive(ctx context.Context, teamID, userID uint, inactive bool) {
	row := entities.SCIMInactiveUser{TeamID: teamID, UserID: userID}
	if inactive {
		s.db.WithContext(ctx).Where(row).FirstOrCreate(&row)
	} else {
		s.db.WithContext(ctx).Where(row).Delete(&entities.SCIMInactiveUser{})
	}
}

func (s *Service) isMember(ctx context.Context, teamID, userID uint) bool {
	role, err := s.members.GetUserRole(ctx, teamID, userID)
	return err == nil && role != nil
}

// requireTeamDomain stops SCIM from adding accounts outside the team's
// verified domains.
func (s *Service) requireTeamDomain(ctx context.Context, teamID uint, email string) error {
	var n int64
	s.db.WithContext(ctx).Model(&entities.SSODomain{}).
		Where("team_id = ? AND verified_domain = ?", teamID, emailDomain(email)).Count(&n)
	if n == 0 {
		return fmt.Errorf("%w: %s is not a verified domain of this team", ErrSCIMInvalid, emailDomain(email))
	}
	return nil
}

// SCIMList returns the team's members, optionally only the one whose
// userName equals filterUserName.
func (s *Service) SCIMList(ctx context.Context, teamID uint, filterUserName string, offset, limit int) ([]SCIMUser, int64, error) {
	q := s.db.WithContext(ctx).Model(&entities.User{}).
		Joins("JOIN team_users ON team_users.user_id = users.id AND team_users.team_id = ?", teamID)
	if filterUserName != "" {
		q = q.Where("LOWER(users.email) = ?", strings.ToLower(filterUserName))
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var users []entities.User
	if err := q.Order("users.id").Offset(offset).Limit(limit).Find(&users).Error; err != nil {
		return nil, 0, err
	}
	out := make([]SCIMUser, 0, len(users))
	for i := range users {
		out = append(out, toSCIM(&users[i], true))
	}
	return out, total, nil
}

func (s *Service) SCIMGet(ctx context.Context, teamID, userID uint) (*SCIMUser, error) {
	active := s.isMember(ctx, teamID, userID)
	if !active && !s.isInactive(ctx, teamID, userID) {
		return nil, ErrSCIMNotFound
	}
	u, err := s.users.GetUserByID(ctx, userID)
	if err != nil || u == nil {
		return nil, ErrSCIMNotFound
	}
	out := toSCIM(u, active)
	return &out, nil
}

type SCIMUserInput struct {
	UserName    string
	GivenName   string
	FamilyName  string
	DisplayName string
	Active      *bool
}

func (in SCIMUserInput) fullName() string {
	return strings.TrimSpace(in.GivenName + " " + in.FamilyName)
}

// SCIMCreate provisions a user into the team (creating the account if needed).
func (s *Service) SCIMCreate(ctx context.Context, teamID uint, in SCIMUserInput) (*SCIMUser, error) {
	email := strings.ToLower(strings.TrimSpace(in.UserName))
	if email == "" || !strings.Contains(email, "@") {
		return nil, fmt.Errorf("%w: userName must be an email address", ErrSCIMInvalid)
	}
	if err := s.requireTeamDomain(ctx, teamID, email); err != nil {
		return nil, err
	}
	c, err := s.GetConfig(ctx, teamID)
	if err != nil {
		return nil, err
	}
	existing, err := s.users.GetUserAndTeamsByEmailAddress(ctx, email)
	if err != nil && !errors.Is(err, user.ErrNotFound) {
		return nil, err
	}
	if existing != nil && s.isMember(ctx, teamID, existing.ID) {
		return nil, ErrSCIMConflict
	}
	name := in.fullName()
	if name == "" {
		name = in.DisplayName
	}
	u, err := s.provision(ctx, c, email, name)
	if err != nil {
		return nil, err
	}
	if in.Active != nil && !*in.Active {
		_ = s.members.RemoveUser(ctx, teamID, u.ID)
		s.setInactive(ctx, teamID, u.ID, true)
		out := toSCIM(u, false)
		return &out, nil
	}
	s.setInactive(ctx, teamID, u.ID, false)
	out := toSCIM(u, true)
	return &out, nil
}

// SCIMUpdate applies name changes and active to a team member or to a user
// the IdP deactivated earlier. active=false removes the team membership;
// active=true restores it.
func (s *Service) SCIMUpdate(ctx context.Context, teamID, userID uint, in SCIMUserInput) (*SCIMUser, error) {
	member := s.isMember(ctx, teamID, userID)
	if !member && !s.isInactive(ctx, teamID, userID) {
		return nil, ErrSCIMNotFound
	}
	u, err := s.users.GetUserByID(ctx, userID)
	if err != nil || u == nil {
		return nil, ErrSCIMNotFound
	}
	changed := false
	if name := in.fullName(); name != "" && name != u.Name {
		u.Name, changed = name, true
	}
	if in.DisplayName != "" && (u.DisplayName == nil || *u.DisplayName != in.DisplayName) {
		d := in.DisplayName
		u.DisplayName, changed = &d, true
	}
	if changed {
		if err := s.users.Update(ctx, u); err != nil {
			return nil, err
		}
	}
	active := member
	if in.Active != nil && *in.Active != member {
		if *in.Active {
			if err := s.requireTeamDomain(ctx, teamID, u.Email); err != nil {
				return nil, err
			}
			c, err := s.GetConfig(ctx, teamID)
			if err != nil {
				return nil, err
			}
			if err := s.members.AddUser(ctx, teamID, userID, c.DefaultRole); err != nil {
				return nil, err
			}
			s.setInactive(ctx, teamID, userID, false)
		} else {
			if err := s.deprovision(ctx, teamID, userID); err != nil {
				return nil, err
			}
			s.setInactive(ctx, teamID, userID, true)
		}
		active = *in.Active
	}
	out := toSCIM(u, active)
	return &out, nil
}

// SCIMDelete removes the user from the team for good. The account itself
// stays, since it may belong to other teams.
func (s *Service) SCIMDelete(ctx context.Context, teamID, userID uint) error {
	if !s.isMember(ctx, teamID, userID) {
		if s.isInactive(ctx, teamID, userID) {
			s.setInactive(ctx, teamID, userID, false)
			return nil
		}
		return ErrSCIMNotFound
	}
	return s.deprovision(ctx, teamID, userID)
}

// deprovision removes a member; the team's last owner cannot be removed.
func (s *Service) deprovision(ctx context.Context, teamID, userID uint) error {
	role, err := s.members.GetUserRole(ctx, teamID, userID)
	if err != nil || role == nil {
		return ErrSCIMNotFound
	}
	if *role == entities.TeamRoleOwner {
		var owners int64
		s.db.WithContext(ctx).Model(&entities.TeamUser{}).Where("team_id = ? AND role = ?", teamID, entities.TeamRoleOwner).Count(&owners)
		if owners <= 1 {
			return fmt.Errorf("%w: cannot deprovision the team's last owner", ErrSCIMInvalid)
		}
	}
	return s.members.RemoveUser(ctx, teamID, userID)
}
