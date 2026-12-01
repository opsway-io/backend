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
	jwksURL    string
	httpClient *http.Client
	ttl        time.Duration

	mu        sync.RWMutex
	keys      map[string]*rsa.PublicKey
	fetchedAt time.Time
}

func NewJWKSVerifier(jwksURL string) *JWKSVerifier {
	return &JWKSVerifier{
		jwksURL:    strings.TrimSpace(jwksURL),
		httpClient: &http.Client{Timeout: 5 * time.Second},
		ttl:        5 * time.Minute,
		keys:       map[string]*rsa.PublicKey{},
	}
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

	v.mu.Lock()
	v.keys = parsed
	v.fetchedAt = time.Now()
	v.mu.Unlock()
	return nil
}

func (v *JWKSVerifier) getPublicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.RLock()
	expired := time.Since(v.fetchedAt) > v.ttl || len(v.keys) == 0
	var key *rsa.PublicKey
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
	v.mu.RUnlock()

	if key != nil {
		return key, nil
	}
	if err := v.Refresh(ctx); err != nil {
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
	claims := &ProductSessionClaims{}
	tok, err := jwt.ParseWithClaims(tokenStr, claims, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		kid, _ := token.Header["kid"].(string)
		return v.getPublicKey(ctx, kid)
	})
	if err != nil {
		return nil, err
	}
	if !tok.Valid || claims.Type != "product_session" || claims.TeamID == 0 {
		return nil, errors.New("hubsdk: invalid product session token")
	}
	return claims, nil
}
