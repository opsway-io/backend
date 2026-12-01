package cmd

import (
	"strings"
	"testing"
)

func FuzzResolveReportSections(f *testing.F) {
	f.Add("UPTIME", "")
	f.Add("PERFORMANCE", "")
	f.Add("INCIDENT", "")
	f.Add("ALL", "")
	f.Add("CUSTOM", "UPTIME,INCIDENT")
	f.Add("CUSTOM", "")
	f.Add("UNKNOWN", "UPTIME")

	f.Fuzz(func(t *testing.T, reportType string, sectionsCSV string) {
		var sections []string
		if sectionsCSV != "" {
			sections = strings.Split(sectionsCSV, ",")
		}
		u, p, i := resolveReportSections(reportType, sections)
		if strings.EqualFold(strings.TrimSpace(reportType), "ALL") && (!u || !p || !i) {
			t.Fatalf("ALL report must include all sections, got (%v, %v, %v)", u, p, i)
		}
		if strings.EqualFold(strings.TrimSpace(reportType), "CUSTOM") && !u && !p && !i {
			t.Fatalf("CUSTOM report must include at least one section, got all false")
		}
	})
}
