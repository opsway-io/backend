package mfa

import (
	"context"
	"encoding/base32"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestValidateRFC6238Vector(t *testing.T) {
	// RFC 6238 appendix B, SHA-1, T=59s: 94287082 -> last 6 digits.
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("12345678901234567890"))
	if _, ok := Validate(secret, "287082", time.Unix(59, 0)); !ok {
		t.Fatal("RFC 6238 vector rejected")
	}
	if _, ok := Validate(secret, "287082", time.Unix(59+120, 0)); ok {
		t.Fatal("code accepted two steps later")
	}
	if _, ok := Validate(secret, "12345", time.Unix(59, 0)); ok {
		t.Fatal("short code accepted")
	}
}

func currentCode(t *testing.T, secret string, now time.Time) string {
	t.Helper()
	key, err := b32.DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	return codeAt(key, now.Unix()/period)
}

func newTestService(t *testing.T, now time.Time) *ServiceImpl {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&entities.UserMFA{}); err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(db, nil, "test-secret")
	if err != nil {
		t.Fatal(err)
	}
	impl := svc.(*ServiceImpl)
	impl.now = func() time.Time { return now }
	return impl
}

func TestEnrolVerifyRecoveryAndDisable(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	svc := newTestService(t, now)
	ctx := context.Background()
	user := &entities.User{ID: 7, Email: "ops@example.com"}

	setup, err := svc.BeginSetup(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	var stored entities.UserMFA
	svc.db.First(&stored)
	if stored.SecretEncrypted == setup.Secret || stored.Enabled {
		t.Fatal("secret must be encrypted and 2FA off until enabled")
	}
	if on, _ := svc.IsEnabled(ctx, 7); on {
		t.Fatal("not enabled yet")
	}
	if _, err := svc.Enable(ctx, 7, "000000"); err != ErrInvalidCode {
		t.Fatalf("wrong code should fail, got %v", err)
	}
	codes, err := svc.Enable(ctx, 7, currentCode(t, setup.Secret, now))
	if err != nil || len(codes) != recoveryCodeCount {
		t.Fatalf("enable: %v %d", err, len(codes))
	}

	// The code used to enable cannot be replayed in the same step.
	if err := svc.Verify(ctx, 7, currentCode(t, setup.Secret, now)); err != ErrInvalidCode {
		t.Fatalf("replayed code should fail, got %v", err)
	}
	later := now.Add(30 * time.Second)
	svc.now = func() time.Time { return later }
	if err := svc.Verify(ctx, 7, currentCode(t, setup.Secret, later)); err != nil {
		t.Fatalf("next step should verify: %v", err)
	}

	if err := svc.Verify(ctx, 7, codes[0]); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	if err := svc.Verify(ctx, 7, codes[0]); err != ErrInvalidCode {
		t.Fatal("recovery code must be single-use")
	}
	if _, err := svc.BeginSetup(ctx, user); err != ErrAlreadyEnabled {
		t.Fatal("cannot restart setup while enabled")
	}
	if err := svc.Disable(ctx, 7, "999999"); err != ErrInvalidCode {
		t.Fatal("disable needs a valid code")
	}
	if err := svc.Disable(ctx, 7, codes[1]); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if on, _ := svc.IsEnabled(ctx, 7); on {
		t.Fatal("2FA should be off")
	}
}

func TestNewServiceRequiresSecret(t *testing.T) {
	if _, err := NewService(nil, nil, " "); err == nil {
		t.Fatal("empty server secret must be rejected")
	}
}
