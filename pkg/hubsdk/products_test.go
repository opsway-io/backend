package hubsdk

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogIsConsistent(t *testing.T) {
	suites := map[string]bool{}
	for _, s := range Suites {
		suites[s.ID] = true
	}
	seen := map[string]bool{}
	prefixes := map[string]bool{}
	for _, p := range Products {
		assert.False(t, seen[p.Slug], "duplicate slug %s", p.Slug)
		seen[p.Slug] = true
		assert.True(t, suites[p.Suite], "%s has unknown suite %s", p.Slug, p.Suite)
		assert.NotEmpty(t, p.Host, p.Slug)
		assert.False(t, prefixes[p.ToolPrefix], "duplicate tool prefix %s", p.ToolPrefix)
		prefixes[p.ToolPrefix] = true
		for _, a := range p.Aliases {
			assert.False(t, seen[a], "alias %s collides with a slug", a)
		}
	}
}

func TestProductBySlugAcceptsAliases(t *testing.T) {
	for alias, want := range map[string]string{"logs": "log_search", "agents": "managed_agent", "agent-context": "pantomath", "monitoring": "monitoring"} {
		p, ok := ProductBySlug(alias)
		require.True(t, ok, alias)
		assert.Equal(t, want, p.Slug)
	}
	assert.Equal(t, "nope", CanonicalSlug("nope"))
}

func TestToolNameMapping(t *testing.T) {
	p, ok := ProductForTool("logs.search_logs")
	require.True(t, ok)
	assert.Equal(t, "log_search", p.Slug)
	assert.Equal(t, "search_logs", p.UpstreamToolName("logs.search_logs"))
	assert.Equal(t, "get_error_summary", p.UpstreamToolName("logs.get_error_traces"))
	assert.Equal(t, "logs.search_logs", p.FederatedToolName("search_logs"))

	p, _ = ProductForTool("pantomath.ask_codebase")
	assert.Equal(t, "ask_pantomath", p.UpstreamToolName("pantomath.ask_codebase"))

	p, _ = ProductForTool("monitoring.list_monitors")
	assert.Equal(t, "monitoring.list_monitors", p.UpstreamToolName("monitoring.list_monitors"))
	assert.Equal(t, "monitoring.list_monitors", p.FederatedToolName("monitoring.list_monitors"))

	_, ok = ProductForTool("unknown.tool")
	assert.False(t, ok)
	_, ok = ProductForTool("notool")
	assert.False(t, ok)
}
