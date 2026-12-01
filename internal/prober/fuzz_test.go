package prober

import "testing"

func FuzzExtractCountryCode(f *testing.F) {
	for _, seed := range []string{"opsway-dk", "cluster-de", "dk-cph", "global", "", "-", "--", "a", "us-east-1", "🔥-dk"} {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, locationID string) {
		code := ExtractCountryCode(locationID)
		if code == "" {
			t.Fatalf("ExtractCountryCode(%q) returned empty string", locationID)
		}
	})
}
