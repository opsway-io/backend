package mfa

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/redis/go-redis/v9"
)

// Runs against a real Redis when MFA_TEST_REDIS_ADDR is set.
func TestLoginChallengeAgainstRedis(t *testing.T) {
	addr := os.Getenv("MFA_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("MFA_TEST_REDIS_ADDR not set")
	}
	now := time.Unix(1_800_000_000, 0)
	svc := newTestService(t, now)
	svc.redis = redis.NewClient(&redis.Options{Addr: addr})
	ctx := context.Background()

	setup, err := svc.BeginSetup(ctx, &entities.User{ID: 3, Email: "a@b.c"})
	if err != nil {
		t.Fatal(err)
	}
	codes, err := svc.Enable(ctx, 3, currentCode(t, setup.Secret, now))
	if err != nil {
		t.Fatal(err)
	}

	token, err := svc.NewChallenge(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CompleteChallenge(ctx, token, "000000"); err != ErrInvalidCode {
		t.Fatalf("wrong code: %v", err)
	}
	uid, err := svc.CompleteChallenge(ctx, token, codes[0])
	if err != nil || uid != 3 {
		t.Fatalf("complete: %d %v", uid, err)
	}
	if _, err := svc.CompleteChallenge(ctx, token, codes[1]); err != ErrChallenge {
		t.Fatalf("challenge must be single-use, got %v", err)
	}

	// Brute force: the challenge dies after challengeMaxTries attempts.
	token, _ = svc.NewChallenge(ctx, 3)
	for i := 0; i < challengeMaxTries; i++ {
		_, _ = svc.CompleteChallenge(ctx, token, "111111")
	}
	if _, err := svc.CompleteChallenge(ctx, token, codes[2]); err != ErrChallenge {
		t.Fatalf("challenge should be locked after %d tries, got %v", challengeMaxTries, err)
	}
	if ttl := svc.redis.TTL(ctx, challengeKeyPrefix+token).Val(); ttl > 0 {
		t.Fatalf("locked challenge should be deleted, ttl %v", ttl)
	}
}
