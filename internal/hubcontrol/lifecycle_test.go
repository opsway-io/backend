package hubcontrol

import (
	"context"
	"testing"
)

func TestLifecyclePublisher_NilRedisIsNoop(t *testing.T) {
	pub := NewLifecyclePublisher(nil, nil)
	ctx := context.Background()

	if err := pub.PublishTeamDeleted(ctx, 42); err != nil {
		t.Fatalf("PublishTeamDeleted failed: %v", err)
	}
	if err := pub.PublishUserDeleted(ctx, 99); err != nil {
		t.Fatalf("PublishUserDeleted failed: %v", err)
	}
	if err := pub.PublishEntitlementChanged(ctx, 42, "monitoring", "PRO", true); err != nil {
		t.Fatalf("PublishEntitlementChanged failed: %v", err)
	}
	if err := pub.PublishAPIKeyRevoked(ctx, 42, "opsway_123456"); err != nil {
		t.Fatalf("PublishAPIKeyRevoked failed: %v", err)
	}
}
