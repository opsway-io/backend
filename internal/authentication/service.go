package authentication

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/pkg/errors"
)

const (
	redisRSAKeyName        = "hub:auth:rsa_private_key_pem"
	productSessionLifetime = 15 * time.Minute
)

type Service interface {
	Generate(ctx context.Context, user *entities.User) (newAccessToken string, newRefreshToken string, err error)
	Refresh(ctx context.Context, refreshToken string) (newAccessToken string, newRefreshToken string, err error)
	Verify(ctx context.Context, accessToken string) (valid bool, claims *AccessClaims, err error)
	GenerateProductSessionToken(ctx context.Context, claims ProductSessionClaims) (string, time.Duration, error)
	VerifyProductSessionToken(ctx context.Context, tokenStr string) (*ProductSessionClaims, error)
	GetJWKS(ctx context.Context) (map[string]interface{}, error)
}

type Config struct {
	Secret           string        `mapstructure:"secret"`
	RSAPrivateKeyPEM string        `mapstructure:"rsa_private_key_pem"`
	ExpiresIn        time.Duration `mapstructure:"expires_in"`
	RefreshExpiresIn time.Duration `mapstructure:"refresh_expires_in"`
	Issuer           string        `mapstructure:"issuer"`
	Audience         string        `mapstructure:"audience"`
	CookieDomain     string        `mapstructure:"cookie_domain"`
	CookieSecure     bool          `mapstructure:"cookie_secure" default:"false"`
	Passkeys         PasskeyConfig `mapstructure:"passkeys"`
	SSO              SSOConfig     `mapstructure:"sso"`
}

// SSOConfig sets the URLs of the OIDC single sign-on flow.
type SSOConfig struct {
	// CallbackURL is this API's /v1/auth/sso/callback; teams register it at their IdP.
	CallbackURL string `mapstructure:"callback_url"`
	// SuccessURL and FailureURL are where the browser lands afterwards.
	SuccessURL string `mapstructure:"success_url"`
	FailureURL string `mapstructure:"failure_url"`
}

// PasskeyConfig sets the WebAuthn relying party. Passkeys are off without an
// RP ID and at least one origin.
type PasskeyConfig struct {
	RPID          string   `mapstructure:"rp_id"`
	RPDisplayName string   `mapstructure:"rp_display_name"`
	RPOrigins     []string `mapstructure:"rp_origins"`
}

type ServiceImpl struct {
	Config      Config
	Repository  Repository
	redisClient *redis.Client

	rsaMu  sync.RWMutex
	rsaKey *rsa.PrivateKey
	rsaKID string
}

func NewService(conf Config, redisClient *redis.Client) Service {
	var repo Repository
	if redisClient != nil {
		repo = NewRepository(redisClient)
	}
	return &ServiceImpl{
		Config:      conf,
		Repository:  repo,
		redisClient: redisClient,
	}
}

func (s *ServiceImpl) Generate(ctx context.Context, user *entities.User) (accessToken string, refreshToken string, err error) {
	subject := fmt.Sprintf("%d", user.ID)

	return s.generateTokenPair(ctx, subject)
}

func (s *ServiceImpl) Refresh(ctx context.Context, refreshToken string) (string, string, error) {
	valid, claims, err := s.verifyRefreshToken(ctx, refreshToken)
	if err != nil {
		return "", "", errors.Wrap(err, "failed to verify token")
	}

	if !valid {
		return "", "", errors.New("invalid token")
	}

	return s.generateTokenPair(ctx, claims.Subject)
}

func (s *ServiceImpl) Verify(ctx context.Context, accessToken string) (bool, *AccessClaims, error) {
	claims := &AccessClaims{}
	token, err := jwt.ParseWithClaims(accessToken, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(s.Config.Secret), nil
	})
	if err != nil {
		return false, nil, errors.Wrap(err, "failed to parse token")
	}

	if claims.Type != "access_token" {
		return false, nil, errors.New("invalid token type")
	}

	if !token.Valid {
		return false, nil, nil
	}

	return true, claims, nil
}

func (s *ServiceImpl) verifyRefreshToken(ctx context.Context, refreshToken string) (bool, *RefreshClaims, error) {
	claims := &RefreshClaims{}
	token, err := jwt.ParseWithClaims(refreshToken, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(s.Config.Secret), nil
	})
	if err != nil {
		return false, nil, errors.Wrap(err, "failed to parse token")
	}

	if claims.Type != "refresh_token" {
		return false, nil, errors.New("invalid token type")
	}

	if !token.Valid {
		return false, nil, nil
	}

	ok, err := s.Repository.UseRefreshToken(ctx, refreshToken)
	if err != nil {
		return false, nil, errors.Wrap(err, "failed to check refresh token")
	}

	if !ok {
		return false, nil, nil
	}

	return true, claims, nil
}

func (s *ServiceImpl) generateTokenPair(ctx context.Context, subject string) (string, string, error) {
	accessTokenClaims := s.newAccessTokenClaims(subject)
	accessTokenString, err := s.signClaims(accessTokenClaims)
	if err != nil {
		return "", "", errors.Wrap(err, "failed to generate token")
	}

	refreshTokenClaims := s.newRefreshTokenClaims(subject)
	refreshTokenString, err := s.signClaims(refreshTokenClaims)
	if err != nil {
		return "", "", errors.Wrap(err, "failed to generate token")
	}

	return accessTokenString, refreshTokenString, nil
}

func (s *ServiceImpl) signClaims(claims jwt.Claims) (string, error) {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)

	return token.SignedString([]byte(s.Config.Secret))
}

func (s *ServiceImpl) newAccessTokenClaims(subject string) AccessClaims {
	return AccessClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.New().String(),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(s.Config.ExpiresIn)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()),
			Issuer:    s.Config.Issuer,
			Subject:   subject,
			Audience:  jwt.ClaimStrings{s.Config.Audience},
		},
		Type: "access_token",
	}
}

func (s *ServiceImpl) newRefreshTokenClaims(subject string) RefreshClaims {
	return RefreshClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.New().String(),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(s.Config.RefreshExpiresIn)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()),
			Issuer:    s.Config.Issuer,
			Subject:   subject,
			Audience:  jwt.ClaimStrings{s.Config.Audience},
		},
		Type: "refresh_token",
	}
}

func parseRSAPrivateKeyPEM(pemStr string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(pemStr)))
	if block == nil {
		return nil, errors.New("invalid RSA PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse RSA private key")
	}
	rsaKey, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("parsed private key is not RSA")
	}
	return rsaKey, nil
}

func computeRSAKeyID(pub *rsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "opsway-hub-rsa-1"
	}
	sum := sha256.Sum256(der)
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

func (s *ServiceImpl) ensureRSAKey(ctx context.Context) (*rsa.PrivateKey, string, error) {
	s.rsaMu.RLock()
	if s.rsaKey != nil {
		k, kid := s.rsaKey, s.rsaKID
		s.rsaMu.RUnlock()
		return k, kid, nil
	}
	s.rsaMu.RUnlock()

	s.rsaMu.Lock()
	defer s.rsaMu.Unlock()
	if s.rsaKey != nil {
		return s.rsaKey, s.rsaKID, nil
	}

	// 1. Explicit PEM from config/secrets takes highest priority.
	if strings.TrimSpace(s.Config.RSAPrivateKeyPEM) != "" {
		key, err := parseRSAPrivateKeyPEM(s.Config.RSAPrivateKeyPEM)
		if err != nil {
			return nil, "", err
		}
		s.rsaKey = key
		s.rsaKID = computeRSAKeyID(&key.PublicKey)
		return s.rsaKey, s.rsaKID, nil
	}

	// 2. Load shared auto-generated PEM from Redis so all replicas sign with the same keypair.
	if s.redisClient != nil {
		if existingPEM, err := s.redisClient.Get(ctx, redisRSAKeyName).Result(); err == nil && strings.TrimSpace(existingPEM) != "" {
			if key, parseErr := parseRSAPrivateKeyPEM(existingPEM); parseErr == nil {
				s.rsaKey = key
				s.rsaKID = computeRSAKeyID(&key.PublicKey)
				return s.rsaKey, s.rsaKID, nil
			}
		}
	}

	// 3. Generate a fresh 2048-bit RSA keypair and atomically publish to Redis (SetNX) so replicas converge.
	generated, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, "", errors.Wrap(err, "failed to generate RSA keypair")
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(generated),
	})
	if s.redisClient != nil {
		setOK, setErr := s.redisClient.SetNX(ctx, redisRSAKeyName, string(pemBytes), 0).Result()
		if setErr == nil && !setOK {
			if winnerPEM, getErr := s.redisClient.Get(ctx, redisRSAKeyName).Result(); getErr == nil {
				if winnerKey, parseErr := parseRSAPrivateKeyPEM(winnerPEM); parseErr == nil {
					generated = winnerKey
				}
			}
		}
	}

	s.rsaKey = generated
	s.rsaKID = computeRSAKeyID(&generated.PublicKey)
	return s.rsaKey, s.rsaKID, nil
}

func (s *ServiceImpl) GenerateProductSessionToken(ctx context.Context, claims ProductSessionClaims) (string, time.Duration, error) {
	key, kid, err := s.ensureRSAKey(ctx)
	if err != nil {
		return "", 0, err
	}

	now := time.Now().UTC()
	issuer := strings.TrimSpace(s.Config.Issuer)
	if issuer == "" {
		issuer = "https://api.opsway.eu"
	}
	claims.Type = "product_session"
	claims.RegisteredClaims = jwt.RegisteredClaims{
		ID:        uuid.New().String(),
		Issuer:    issuer,
		Subject:   fmt.Sprintf("%d", claims.UserID),
		Audience:  jwt.ClaimStrings{"opsway-products"},
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(productSessionLifetime)),
	}

	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = kid
	signed, err := tok.SignedString(key)
	if err != nil {
		return "", 0, errors.Wrap(err, "failed to sign RS256 product session token")
	}
	return signed, productSessionLifetime, nil
}

func (s *ServiceImpl) VerifyProductSessionToken(ctx context.Context, tokenStr string) (*ProductSessionClaims, error) {
	key, _, err := s.ensureRSAKey(ctx)
	if err != nil {
		return nil, err
	}

	claims := &ProductSessionClaims{}
	tok, err := jwt.ParseWithClaims(tokenStr, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return &key.PublicKey, nil
	})
	if err != nil {
		return nil, errors.Wrap(err, "failed to verify product session token")
	}
	if !tok.Valid || claims.Type != "product_session" {
		return nil, errors.New("invalid product session token")
	}
	return claims, nil
}

func (s *ServiceImpl) GetJWKS(ctx context.Context) (map[string]interface{}, error) {
	key, kid, err := s.ensureRSAKey(ctx)
	if err != nil {
		return nil, err
	}
	pub := &key.PublicKey
	n := base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
	return map[string]interface{}{
		"keys": []map[string]interface{}{
			{
				"kty": "RSA",
				"use": "sig",
				"alg": "RS256",
				"kid": kid,
				"n":   n,
				"e":   e,
			},
		},
	}, nil
}
