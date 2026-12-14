package hubsdk

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type jwksDocument struct {
	Keys []jwkEntry `json:"keys"`
}

type jwkEntry struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type JWKSVerifier struct {
	jwksURL          string
	httpClient       *http.Client
	ttl              time.Duration
	refreshCooldown  time.Duration
	expectedIssuer   string
	expectedAudience string

	// refreshMu serializes and coalesces concurrent JWKS fetches (singleflight-like)
	// and enforces refreshCooldown against unknown-kid DoS amplification.
	refreshMu          sync.Mutex
	lastRefreshAttempt time.Time

	mu        sync.RWMutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
}

func NewJWKSVerifier(jwksURL string) *JWKSVerifier {
	return &JWKSVerifier{
		jwksURL:          strings.TrimSpace(jwksURL),
		httpClient:       &http.Client{Timeout: 5 * time.Second},
		ttl:              5 * time.Minute,
		refreshCooldown:  15 * time.Second,
		expectedIssuer:   strings.TrimSpace(os.Getenv("OPSWAY_JWT_ISSUER")),
		expectedAudience: strings.TrimSpace(os.Getenv("OPSWAY_JWT_AUDIENCE")),
		keys:             map[string]*rsa.PublicKey{},
	}
}

func (v *JWKSVerifier) SetExpectedIssuer(iss string) {
	v.mu.Lock()
	v.expectedIssuer = strings.TrimSpace(iss)
	v.mu.Unlock()
}

func (v *JWKSVerifier) SetExpectedAudience(aud string) {
	v.mu.Lock()
	v.expectedAudience = strings.TrimSpace(aud)
	v.mu.Unlock()
}

func (v *JWKSVerifier) Refresh(ctx context.Context) error {
	if v.jwksURL == "" {
		return errors.New("hubsdk: jwks URL not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("hubsdk: jwks fetch returned %d", resp.StatusCode)
	}

	var doc jwksDocument
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return err
	}
	parsed := make(map[string]*rsa.PublicKey, len(doc.Keys))
	for _, entry := range doc.Keys {
		if entry.Kty != "RSA" || entry.N == "" || entry.E == "" {
			continue
		}
		nBytes, err := base64.RawURLEncoding.DecodeString(entry.N)
		if err != nil {
			continue
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(entry.E)
		if err != nil {
			continue
		}
		eInt := 0
		for _, b := range eBytes {
			eInt = (eInt << 8) | int(b)
		}
		if eInt == 0 {
			continue
		}
		kid := entry.Kid
		if kid == "" {
			kid = "default"
		}
		parsed[kid] = &rsa.PublicKey{
			N: new(big.Int).SetBytes(nBytes),
			E: eInt,
		}
	}
	if len(parsed) == 0 {
		return errors.New("hubsdk: no valid RSA keys in JWKS")
	}

	now := time.Now()
	v.mu.Lock()
	v.keys = parsed
	v.fetchedAt = now
	v.mu.Unlock()
	return nil
}

func (v *JWKSVerifier) lookupCachedKey(kid string) (key *rsa.PublicKey, expired bool, hasKeys bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	hasKeys = len(v.keys) > 0
	expired = !hasKeys || time.Since(v.fetchedAt) > v.ttl
	if !expired {
		if kid != "" {
			key = v.keys[kid]
		} else {
			for _, k := range v.keys {
				key = k
				break
			}
		}
	}
	return key, expired, hasKeys
}

func (v *JWKSVerifier) getPublicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if key, _, _ := v.lookupCachedKey(kid); key != nil {
		return key, nil
	}

	// Coalesce concurrent refreshes and rate-limit unknown-kid JWKS fetches to prevent DoS amplification.
	v.refreshMu.Lock()
	if key, _, _ := v.lookupCachedKey(kid); key != nil {
		v.refreshMu.Unlock()
		return key, nil
	}

	_, expired, hasKeys := v.lookupCachedKey(kid)
	cooldown := v.refreshCooldown
	if cooldown <= 0 {
		cooldown = 15 * time.Second
	}
	if hasKeys && !expired && time.Since(v.lastRefreshAttempt) < cooldown {
		v.refreshMu.Unlock()
		if kid != "" {
			return nil, fmt.Errorf("hubsdk: unknown kid %q", kid)
		}
		return nil, errors.New("hubsdk: no RSA keys available")
	}

	v.lastRefreshAttempt = time.Now()
	err := v.Refresh(ctx)
	v.refreshMu.Unlock()
	if err != nil {
		return nil, err
	}

	v.mu.RLock()
	defer v.mu.RUnlock()
	if kid != "" {
		if k, ok := v.keys[kid]; ok {
			return k, nil
		}
		return nil, fmt.Errorf("hubsdk: unknown kid %q", kid)
	}
	for _, k := range v.keys {
		return k, nil
	}
	return nil, errors.New("hubsdk: no RSA keys available")
}

func (v *JWKSVerifier) Verify(ctx context.Context, tokenStr string) (*ProductSessionClaims, error) {
	v.mu.RLock()
	iss := v.expectedIssuer
	aud := v.expectedAudience
	v.mu.RUnlock()

	var opts []jwt.ParserOption
	if iss != "" {
		opts = append(opts, jwt.WithIssuer(iss))
	}
	if aud != "" {
		opts = append(opts, jwt.WithAudience(aud))
	}

	claims := &ProductSessionClaims{}
	tok, err := jwt.ParseWithClaims(tokenStr, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		kid, _ := token.Header["kid"].(string)
		return v.getPublicKey(ctx, kid)
	}, opts...)
	if err != nil {
		return nil, err
	}
	if !tok.Valid || claims.Type != "product_session" || claims.TeamID == 0 {
		return nil, errors.New("hubsdk: invalid product session token")
	}
	return claims, nil
}
