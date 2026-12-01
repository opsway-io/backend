package cmd

import "testing"

func TestResolveReportSections(t *testing.T) {
	tests := []struct {
		name     string
		repType  string
		sections []string
		wantU    bool
		wantP    bool
		wantI    bool
	}{
		{"uptime", "UPTIME", nil, true, false, false},
		{"performance", "PERFORMANCE", nil, false, true, false},
		{"incident", "INCIDENT", nil, false, false, true},
		{"all", "ALL", nil, true, true, true},
		{"custom default all", "CUSTOM", nil, true, true, true},
		{"custom subset", "CUSTOM", []string{"UPTIME", "INCIDENT"}, true, false, true},
		{"custom case insensitive", "CUSTOM", []string{"performance"}, false, true, false},
		{"custom invalid fallback", "CUSTOM", []string{"UNKNOWN"}, true, true, true},
		{"unknown type", "INVALID", nil, false, false, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u, p, i := resolveReportSections(tc.repType, tc.sections)
			if u != tc.wantU || p != tc.wantP || i != tc.wantI {
				t.Fatalf("resolveReportSections(%q, %v) = (%v, %v, %v), want (%v, %v, %v)",
					tc.repType, tc.sections, u, p, i, tc.wantU, tc.wantP, tc.wantI)
			}
		})
	}
}
