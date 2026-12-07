package cmd

import (
	"testing"

	"github.com/spf13/viper"
)

func TestMonitoringConfigEffectiveInternalKey(t *testing.T) {
	cfg := MonitoringConfig{
		URL:         "http://monitoring.opsway-monitoring.svc.cluster.local:8080",
		InternalKey: "mon-secret",
	}
	if got := cfg.EffectiveInternalKey("fallback-key"); got != "mon-secret" {
		t.Fatalf("expected explicit internal key, got %q", got)
	}

	emptyKeyCfg := MonitoringConfig{
		URL: "http://monitoring.opsway-monitoring.svc.cluster.local:8080",
	}
	if got := emptyKeyCfg.EffectiveInternalKey("fallback-key"); got != "fallback-key" {
		t.Fatalf("expected fallback key, got %q", got)
	}
}

func TestConfigFilesContainMonitoringSection(t *testing.T) {
	for _, file := range []string{"../config.yaml", "../config.compose.yaml"} {
		v := viper.New()
		v.SetConfigFile(file)
		if err := v.ReadInConfig(); err != nil {
			t.Fatalf("failed to read %s: %v", file, err)
		}
		if !v.IsSet("monitoring") {
			t.Fatalf("expected monitoring section in %s", file)
		}
		var cfg Config
		if err := v.Unmarshal(&cfg); err != nil {
			t.Fatalf("failed to unmarshal %s: %v", file, err)
		}
		if cfg.Monitoring.EffectiveInternalKey(cfg.LogSearch.AgentAPIKey) != "valid_agent_key" {
			t.Fatalf("expected effective monitoring key fallback to valid_agent_key in %s, got %q", file, cfg.Monitoring.EffectiveInternalKey(cfg.LogSearch.AgentAPIKey))
		}
	}
}
