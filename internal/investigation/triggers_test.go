package investigation

import (
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateAndEvalCronExpression(t *testing.T) {
	require.NoError(t, ValidateCronExpression("0 8 * * *"))
	require.NoError(t, ValidateCronExpression("*/15 9-17 * * 1-5"))
	require.NoError(t, ValidateCronExpression("@daily"))
	require.NoError(t, ValidateCronExpression("@weekly"))
	require.NoError(t, ValidateCronExpression("@every 30m"))

	assert.Error(t, ValidateCronExpression(""))
	assert.Error(t, ValidateCronExpression("not a cron"))
	assert.Error(t, ValidateCronExpression("99 * * * *"))
	assert.Error(t, ValidateCronExpression("@every 10s"))

	monday8am := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC) // Monday
	assert.True(t, EvalCronMatch("0 8 * * *", monday8am))
	assert.True(t, EvalCronMatch("0 8 * * 1", monday8am))
	assert.False(t, EvalCronMatch("0 9 * * 1", monday8am))
	assert.True(t, EvalCronMatch("*/15 8-17 * * 1-5", monday8am))
	assert.True(t, EvalCronMatch("@hourly", monday8am))
	assert.True(t, EvalCronMatch("@every 30m", monday8am))

	sundayMidnight := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC) // Sunday
	assert.True(t, EvalCronMatch("@weekly", sundayMidnight))
	assert.True(t, EvalCronMatch("0 0 * * 7", sundayMidnight))
}

func TestNormalizeTriggerType(t *testing.T) {
	assert.Equal(t, "logs.error_count_threshold", NormalizeTriggerType(entities.ProductLogSearch, "ERROR_SPIKE"))
	assert.Equal(t, "logs.pattern_match", NormalizeTriggerType(entities.ProductLogSearch, "PATTERN_MATCH"))
	assert.Equal(t, "logs.saved_query_threshold", NormalizeTriggerType(entities.ProductLogSearch, "SAVED_QUERY"))
	assert.Equal(t, "logs.volume_spike", NormalizeTriggerType(entities.ProductLogSearch, "VOLUME_SPIKE"))
	assert.Equal(t, "monitoring.heartbeat_missed", NormalizeTriggerType(entities.ProductMonitoring, "HEARTBEAT_MISSED"))
	assert.Equal(t, "schedule.cron", NormalizeTriggerType(entities.ProductSchedule, ""))
	assert.Equal(t, "pantomath.post_deploy_check", NormalizeTriggerType(entities.ProductPantomath, "pantomath.post_deploy_check"))
}

func TestMatchesServiceFilter(t *testing.T) {
	assert.True(t, MatchesServiceFilter("", "checkout-api"))
	assert.True(t, MatchesServiceFilter("*", "checkout-api"))
	assert.True(t, MatchesServiceFilter("payments-api, checkout-api", "checkout-api"))
	assert.True(t, MatchesServiceFilter("checkout-*", "checkout-worker"))
	assert.False(t, MatchesServiceFilter("payments-api, billing-*", "checkout-api"))
}

func TestTriggerCatalogCoversAllProducts(t *testing.T) {
	catalog := GetTriggerCatalog()
	products := map[entities.ProductSlug]int{}
	for _, item := range catalog {
		products[item.Product]++
	}
	assert.GreaterOrEqual(t, products[entities.ProductMonitoring], 7)
	assert.GreaterOrEqual(t, products[entities.ProductLogSearch], 5)
	assert.GreaterOrEqual(t, products[entities.ProductPantomath], 4)
	assert.GreaterOrEqual(t, products[entities.ProductSchedule], 3)
	assert.GreaterOrEqual(t, products[entities.ProductPlatform], 1)
	assert.GreaterOrEqual(t, products[entities.ProductWebhook], 5)
}

func TestClassifyIncidentTrigger(t *testing.T) {
	hbID := uint(5)
	prod, trig := classifyIncidentTrigger(&entities.Incident{Title: "Heartbeat Down: nightly-backup", HeartbeatID: &hbID}, "AUTOMATIC")
	assert.Equal(t, entities.ProductMonitoring, prod)
	assert.Equal(t, "monitoring.heartbeat_missed", trig)

	prod, trig = classifyIncidentTrigger(&entities.Incident{Title: "SSL/TLS Cert Expiry"}, "AUTOMATIC")
	assert.Equal(t, entities.ProductMonitoring, prod)
	assert.Equal(t, "monitoring.ssl_expiry", trig)

	prod, trig = classifyIncidentTrigger(&entities.Incident{Title: "Target Down"}, "ESCALATION")
	assert.Equal(t, entities.ProductMonitoring, prod)
	assert.Equal(t, "monitoring.incident_escalated", trig)

	prod, trig = classifyIncidentTrigger(&entities.Incident{Title: "Prometheus: HighMemoryUsage"}, "AUTOMATIC")
	assert.Equal(t, entities.ProductWebhook, prod)
	assert.Equal(t, "webhook.alertmanager", trig)
}
