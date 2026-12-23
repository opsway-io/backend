package changes

import "testing"

func TestHasIngestScope(t *testing.T) {
	cases := map[string]struct {
		scopes []string
		want   bool
	}{
		"legacy key without scopes": {nil, true},
		"all":                       {[]string{"all"}, true},
		"ingest":                    {[]string{"read", "ingest"}, true},
		"read only":                 {[]string{"read"}, false},
		"mcp only":                  {[]string{"mcp"}, false},
	}
	for name, c := range cases {
		if got := hasIngestScope(c.scopes); got != c.want {
			t.Errorf("%s: hasIngestScope(%v) = %v, want %v", name, c.scopes, got, c.want)
		}
	}
}
