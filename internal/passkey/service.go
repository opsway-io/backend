// Package passkey implements WebAuthn passkey registration and sign-in.
package passkey

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

type Config struct {
	// RPID is the registrable domain passkeys are bound to, e.g. "opsway.eu".
	RPID          string   `mapstructure:"rp_id"`
	RPDisplayName string   `mapstructure:"rp_display_name"`
	RPOrigins     []string `mapstructure:"rp_origins"`
}

func (c Config) Enabled() bool {
	return strings.TrimSpace(c.RPID) != "" && len(c.RPOrigins) > 0
}

var (
	ErrDisabled   = errors.New("passkey: not configured")
	ErrSession    = errors.New("passkey: ceremony expired or invalid")
	ErrCredential = errors.New("passkey: credential rejected")
	ErrNotFound   = errors.New("passkey: not found")
)

const sessionTTL = 5 * time.Minute

type Service interface {
	BeginRegistration(ctx context.Context, u *entities.User) (*protocol.CredentialCreation, error)
	FinishRegistration(ctx context.Context, u *entities.User, name string, credential []byte) (*entities.Passkey, error)
	// BeginLogin starts a usernameless sign-in and returns a ceremony ID to send back with the assertion.
	BeginLogin(ctx context.Context) (*protocol.CredentialAssertion, string, error)
	// FinishLogin verifies the assertion and returns the signed-in user's ID.
	FinishLogin(ctx context.Context, ceremonyID string, assertion []byte) (uint, error)
	List(ctx context.Context, userID uint) ([]entities.Passkey, error)
	Delete(ctx context.Context, userID, passkeyID uint) error
}

type ServiceImpl struct {
	db     *gorm.DB
	redis  *redis.Client
	wa     *webauthn.WebAuthn
	secret []byte
}

// NewService returns ErrDisabled when cfg lacks an RP ID or origins.
func NewService(db *gorm.DB, redisClient *redis.Client, cfg Config, secret string) (Service, error) {
	if !cfg.Enabled() {
		return nil, ErrDisabled
	}
	if secret == "" {
		return nil, errors.New("passkey: missing secret")
	}
	name := cfg.RPDisplayName
	if name == "" {
		name = "Opsway"
	}
	wa, err := webauthn.New(&webauthn.Config{RPID: cfg.RPID, RPDisplayName: name, RPOrigins: cfg.RPOrigins})
	if err != nil {
		return nil, err
	}
	return &ServiceImpl{db: db, redis: redisClient, wa: wa, secret: []byte(secret)}, nil
}

// userHandle is an opaque, stable WebAuthn user ID that does not reveal the account ID.
func (s *ServiceImpl) userHandle(userID uint) []byte {
	m := hmac.New(sha256.New, s.secret)
	fmt.Fprintf(m, "passkey-user:%d", userID)
	return m.Sum(nil)
}

type waUser struct {
	handle []byte
	u      *entities.User
	creds  []webauthn.Credential
}

func (w *waUser) WebAuthnID() []byte                         { return w.handle }
func (w *waUser) WebAuthnName() string                       { return w.u.Email }
func (w *waUser) WebAuthnCredentials() []webauthn.Credential { return w.creds }
func (w *waUser) WebAuthnDisplayName() string {
	if w.u.DisplayName != nil && *w.u.DisplayName != "" {
		return *w.u.DisplayName
	}
	return w.u.Name
}

func (s *ServiceImpl) loadUser(ctx context.Context, u *entities.User) (*waUser, []entities.Passkey, error) {
	rows, err := s.List(ctx, u.ID)
	if err != nil {
		return nil, nil, err
	}
	w := &waUser{handle: s.userHandle(u.ID), u: u}
	for _, r := range rows {
		var c webauthn.Credential
		if err := json.Unmarshal(r.Credential, &c); err == nil {
			w.creds = append(w.creds, c)
		}
	}
	return w, rows, nil
}

func (s *ServiceImpl) putSession(ctx context.Context, key string, sd *webauthn.SessionData) error {
	b, err := json.Marshal(sd)
	if err != nil {
		return err
	}
	return s.redis.Set(ctx, key, b, sessionTTL).Err()
}

// takeSession reads and deletes a ceremony, so each can be completed once.
func (s *ServiceImpl) takeSession(ctx context.Context, key string) (*webauthn.SessionData, error) {
	b, err := s.redis.GetDel(ctx, key).Bytes()
	if err != nil {
		return nil, ErrSession
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal(b, &sd); err != nil {
		return nil, ErrSession
	}
	return &sd, nil
}

func regKey(userID uint) string { return fmt.Sprintf("passkey:reg:%d", userID) }
func loginKey(id string) string { return "passkey:login:" + id }

func (s *ServiceImpl) BeginRegistration(ctx context.Context, u *entities.User) (*protocol.CredentialCreation, error) {
	w, _, err := s.loadUser(ctx, u)
	if err != nil {
		return nil, err
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(w.creds))
	for _, c := range w.creds {
		exclude = append(exclude, c.Descriptor())
	}
	creation, sd, err := s.wa.BeginRegistration(w,
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithExclusions(exclude),
	)
	if err != nil {
		return nil, err
	}
	if err := s.putSession(ctx, regKey(u.ID), sd); err != nil {
		return nil, err
	}
	return creation, nil
}

func (s *ServiceImpl) FinishRegistration(ctx context.Context, u *entities.User, name string, credential []byte) (*entities.Passkey, error) {
	sd, err := s.takeSession(ctx, regKey(u.ID))
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(credential)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCredential, err)
	}
	w, _, err := s.loadUser(ctx, u)
	if err != nil {
		return nil, err
	}
	cred, err := s.wa.CreateCredential(w, *sd, parsed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCredential, err)
	}
	data, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Passkey"
	}
	if len(name) > 100 {
		name = name[:100]
	}
	row := &entities.Passkey{UserID: u.ID, CredentialID: cred.ID, Credential: data, Name: name}
	if err := s.db.WithContext(ctx).Create(row).Error; err != nil {
		return nil, err
	}
	return row, nil
}

func (s *ServiceImpl) BeginLogin(ctx context.Context) (*protocol.CredentialAssertion, string, error) {
	assertion, sd, err := s.wa.BeginDiscoverableLogin()
	if err != nil {
		return nil, "", err
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, "", err
	}
	id := hex.EncodeToString(b)
	if err := s.putSession(ctx, loginKey(id), sd); err != nil {
		return nil, "", err
	}
	return assertion, id, nil
}

func (s *ServiceImpl) FinishLogin(ctx context.Context, ceremonyID string, assertion []byte) (uint, error) {
	sd, err := s.takeSession(ctx, loginKey(ceremonyID))
	if err != nil {
		return 0, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(assertion)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrCredential, err)
	}

	var row entities.Passkey
	var owner *entities.User
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		if err := s.db.WithContext(ctx).Where("credential_id = ?", rawID).First(&row).Error; err != nil {
			return nil, ErrCredential
		}
		var u entities.User
		if err := s.db.WithContext(ctx).First(&u, row.UserID).Error; err != nil {
			return nil, ErrCredential
		}
		owner = &u
		w, _, err := s.loadUser(ctx, &u)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(userHandle, w.handle) {
			return nil, ErrCredential
		}
		return w, nil
	}
	cred, err := s.wa.ValidateDiscoverableLogin(handler, *sd, parsed)
	if err != nil || owner == nil {
		return 0, fmt.Errorf("%w: %v", ErrCredential, err)
	}
	if cred.Authenticator.CloneWarning {
		return 0, fmt.Errorf("%w: sign counter went backwards (possible cloned authenticator)", ErrCredential)
	}
	data, _ := json.Marshal(cred)
	now := time.Now().UTC()
	s.db.WithContext(ctx).Model(&entities.Passkey{}).Where("id = ?", row.ID).
		Updates(map[string]interface{}{"credential": data, "last_used_at": now})
	return owner.ID, nil
}

func (s *ServiceImpl) List(ctx context.Context, userID uint) ([]entities.Passkey, error) {
	var rows []entities.Passkey
	err := s.db.WithContext(ctx).Where("user_id = ?", userID).Order("id").Find(&rows).Error
	return rows, err
}

func (s *ServiceImpl) Delete(ctx context.Context, userID, passkeyID uint) error {
	res := s.db.WithContext(ctx).Where("user_id = ? AND id = ?", userID, passkeyID).Delete(&entities.Passkey{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}
