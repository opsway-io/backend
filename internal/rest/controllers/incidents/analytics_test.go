package incidents

import (
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
)

func TestComputeIncidentAnalytics(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	t1Created := now.Add(-2 * time.Hour)
	t1Ack := t1Created.Add(5 * time.Minute)
	t1Res := t1Created.Add(20 * time.Minute)

	t2Created := now.Add(-48 * time.Hour)
	t2Ack := t2Created.Add(15 * time.Minute)
	t2Res := t2Created.Add(40 * time.Minute)

	// Outside 30d window
	oldCreated := now.Add(-40 * 24 * time.Hour)

	list := []entities.Incident{
		{
			CreatedAt:      t1Created,
			Acknowledged:   true,
			AcknowledgedAt: &t1Ack,
			Resolved:       true,
			ResolvedAt:     &t1Res,
		},
		{
			CreatedAt:      t2Created,
			Acknowledged:   true,
			AcknowledgedAt: &t2Ack,
			Resolved:       true,
			ResolvedAt:     &t2Res,
		},
		{
			CreatedAt: oldCreated,
			Resolved:  false,
		},
	}

	got := computeIncidentAnalytics(list, 30, now)
	if got.TotalIncidents != 2 || got.ResolvedIncidents != 2 || got.AcknowledgedIncidents != 2 {
		t.Fatalf("unexpected counts: %+v", got)
	}
	if got.MTTRSeconds != 1800 {
		t.Fatalf("expected MTTR 1800s (30m), got %.0f", got.MTTRSeconds)
	}
	if got.MTTASeconds != 600 {
		t.Fatalf("expected MTTA 600s (10m), got %.0f", got.MTTASeconds)
	}
	if got.DORARating != "ELITE" {
		t.Fatalf("expected ELITE rating for 30m MTTR, got %s", got.DORARating)
	}
}
