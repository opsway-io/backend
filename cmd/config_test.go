package cmd

import (
	"os"
	"testing"

	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/pkg/hubsdk"
	"github.com/spf13/viper"
)

func TestEveryCatalogProductHasAConfigSection(t *testing.T) {
	endpoints := (&Config{}).productEndpoints()
	for _, p := range hubsdk.Products {
		if _, ok := endpoints[p.Slug]; !ok {
			t.Errorf("product %q is in hubsdk.Products but has no config section in Config.productEndpoints", p.Slug)
		}
	}
	for slug := range endpoints {
		if _, ok := hubsdk.ProductBySlug(slug); !ok {
			t.Errorf("config section %q is not a catalog product", slug)
		}
	}
}

func TestProductKeysFallBackToLegacySharedKey(t *testing.T) {
	cfg := Config{
		Monitoring: ProductServiceConfig{URL: "http://monitoring", InternalKey: "mon-secret"},
		Traces:     ProductServiceConfig{URL: "http://traces"},
		LogSearch:  LogSearchConfig{URL: "http://log-search", AgentAPIKey: "shared"},
	}
	reg := products.NewRegistry(cfg.productEndpoints(), cfg.LogSearch.AgentAPIKey)
	for slug, want := range map[string]string{"monitoring": "mon-secret", "traces": "shared", "log_search": "shared"} {
		ep, ok := reg.Endpoint(slug)
		if !ok || ep.InternalKey != want {
			t.Errorf("%s: got %+v, want key %q", slug, ep, want)
		}
	}
	if _, ok := reg.Endpoint("security"); ok {
		t.Error("products without a URL must not be registered")
	}
}

func TestConfigFilesUnmarshal(t *testing.T) {
	for _, file := range []string{"../config.yaml", "../config.compose.yaml"} {
		if _, err := os.Stat(file); err != nil {
			continue // config.yaml is local-only
		}
		v := viper.New()
		v.SetConfigFile(file)
		if err := v.ReadInConfig(); err != nil {
			t.Fatalf("failed to read %s: %v", file, err)
		}
		var cfg Config
		if err := v.Unmarshal(&cfg); err != nil {
			t.Fatalf("failed to unmarshal %s: %v", file, err)
		}
	}
}
