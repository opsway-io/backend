package entities

import "testing"

func FuzzReportFrom(f *testing.F) {
	for _, seed := range []string{"UPTIME", "PERFORMANCE", "INCIDENT", "ALL", "CUSTOM", "", "uptime", "INVALID"} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		rt, err := ReportFrom(input)
		if err == nil && rt == "" {
			t.Fatalf("ReportFrom(%q) returned empty ReportType with nil error", input)
		}
	})
}

func FuzzReportStatusFrom(f *testing.F) {
	for _, seed := range []string{"PENDING", "COMPLETED", "FAILED", "", "pending", "INVALID"} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		st, err := ReportStatusFrom(input)
		if err == nil && st == "" {
			t.Fatalf("ReportStatusFrom(%q) returned empty ReportStatus with nil error", input)
		}
	})
}

func FuzzGetMonitorStateEnumFromString(f *testing.F) {
	for _, seed := range []string{"INACTIVE", "ACTIVE", "MAINTENANCE", "", "UNKNOWN"} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		state := GetMonitorStateEnumFromString(input)
		m := &Monitor{State: state}
		if m.GetStateString() == "" {
			t.Fatalf("GetStateString returned empty for state %d", state)
		}
	})
}
