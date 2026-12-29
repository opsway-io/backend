package billing

import (
	"context"
	"testing"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	_ "github.com/opsway-io/backend/internal/connectors/postgres"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v81"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupBillingTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&entities.Team{},
		&entities.TeamEntitlement{},
		&entities.TeamSubscription{},
		&entities.StripeWebhookEvent{},
	))
	return db
}

func TestNormalizeTierAndCatalog(t *testing.T) {
	assert.Equal(t, entities.EntitlementTierFree, entities.NormalizeTier(""))
	assert.Equal(t, entities.EntitlementTierFree, entities.NormalizeTier("free"))
	assert.Equal(t, entities.EntitlementTierPro, entities.NormalizeTier("team"))
	assert.Equal(t, entities.EntitlementTierPro, entities.NormalizeTier("PRO"))
	assert.Equal(t, entities.EntitlementTierScale, entities.NormalizeTier("scale"))
	assert.Equal(t, entities.EntitlementTierEnterprise, entities.NormalizeTier("enterprise"))
	assert.Equal(t, entities.EntitlementTierScale, entities.NormalizeProductTier("enterprise"))
	assert.Equal(t, entities.EntitlementTierScale, entities.NormalizeProductTier("scale"))
	assert.Equal(t, -1, entities.DefaultTeamMemberLimit(entities.EntitlementTierFree))
	assert.Equal(t, -1, entities.DefaultTeamMemberLimit(entities.EntitlementTierPro))
	assert.Equal(t, -1, entities.DefaultTeamMemberLimit(entities.EntitlementTierScale))

	cat := DefaultBillingCatalog()
	assert.Equal(t, "eur", cat.Currency)
	assert.True(t, cat.UnlimitedSeats)
	assert.Empty(t, cat.Plans)
	require.Len(t, cat.Addons, 6)
	for _, addon := range cat.Addons {
		require.Len(t, addon.Tiers, 3)
		assert.Equal(t, entities.EntitlementTierFree, addon.Tiers[0].Tier)
		assert.Equal(t, entities.EntitlementTierPro, addon.Tiers[1].Tier)
		assert.Equal(t, entities.EntitlementTierScale, addon.Tiers[2].Tier)
	}
	require.NotNil(t, cat.EnterprisePlatform)
	assert.Equal(t, entities.ProductPlatform, cat.EnterprisePlatform.Product)
	assert.Equal(t, entities.EntitlementTierEnterprise, cat.EnterprisePlatform.Tier)
	assert.Equal(t, int64(99), cat.EnterprisePlatform.Price)
}

func TestValidateReturnURL(t *testing.T) {
	assert.Equal(t, "https://my.opsway.eu/settings/billing", ValidateReturnURL("", "https://my.opsway.eu"))
	assert.Equal(t, "https://monitoring.opsway.eu/settings/billing", ValidateReturnURL("https://monitoring.opsway.eu/settings/billing", "https://my.opsway.eu"))
	assert.Equal(t, "https://logs.opsway.eu/billing", ValidateReturnURL("https://logs.opsway.eu/billing", "https://my.opsway.eu"))
	assert.Equal(t, "https://agent-context.opsway.eu/settings/billing", ValidateReturnURL("https://agent-context.opsway.eu/settings/billing", "https://my.opsway.eu"))
	assert.Equal(t, "http://localhost:5173/settings/billing", ValidateReturnURL("http://localhost:5173/settings/billing", "https://my.opsway.eu"))
	// Reject open redirects
	assert.Equal(t, "https://my.opsway.eu/settings/billing", ValidateReturnURL("https://evil.example.com/phish", "https://my.opsway.eu"))
	assert.Equal(t, "https://my.opsway.eu/settings/billing", ValidateReturnURL("javascript:alert(1)", "https://my.opsway.eu"))
}

func TestRecordWebhookEventIdempotency(t *testing.T) {
	db := setupBillingTestDB(t)
	svc := NewService(Config{Domain: "https://my.opsway.eu"}, db)

	dup, err := svc.RecordWebhookEvent(context.Background(), "evt_123", "invoice.paid")
	require.NoError(t, err)
	assert.False(t, dup)

	dup, err = svc.RecordWebhookEvent(context.Background(), "evt_123", "invoice.paid")
	require.NoError(t, err)
	assert.True(t, dup)

	// Deleting a failed event allows Stripe retries to re-process it
	require.NoError(t, svc.DeleteWebhookEvent(context.Background(), "evt_123"))
	dup, err = svc.RecordWebhookEvent(context.Background(), "evt_123", "invoice.paid")
	require.NoError(t, err)
	assert.False(t, dup)
}

func TestSyncSubscriptionPerProductAndEnterprisePlatform(t *testing.T) {
	db := setupBillingTestDB(t)
	team := entities.Team{Name: "acme", PaymentPlan: entities.PaymentPlanFree}
	require.NoError(t, db.Create(&team).Error)

	svc := NewService(Config{
		Domain: "https://my.opsway.eu",
		AddonPriceIDs: map[string]string{
			"monitoring_pro":      "price_addon_mon_pro",
			"log_search_scale":    "price_addon_logs_scale",
			"platform_enterprise": "price_addon_platform_ent",
		},
	}, db)

	periodEnd := time.Now().UTC().Add(30 * 24 * time.Hour).Truncate(time.Second)
	sub := &stripe.Subscription{
		ID:                 "sub_001",
		Status:             stripe.SubscriptionStatusActive,
		Customer:           &stripe.Customer{ID: "cus_001"},
		CurrentPeriodStart: time.Now().UTC().Unix(),
		CurrentPeriodEnd:   periodEnd.Unix(),
		Items: &stripe.SubscriptionItemList{
			Data: []*stripe.SubscriptionItem{
				{ID: "si_mon", Price: &stripe.Price{ID: "price_addon_mon_pro", LookupKey: "addon_monitoring_pro"}},
				{ID: "si_logs", Price: &stripe.Price{ID: "price_addon_logs_scale", LookupKey: "addon_log_search_scale"}},
				{ID: "si_plat", Price: &stripe.Price{ID: "price_addon_platform_ent", LookupKey: "addon_platform_enterprise"}},
			},
		},
	}

	require.NoError(t, svc.SyncSubscriptionFromStripe(context.Background(), team.ID, sub))

	// Summary team plan reflects Enterprise Platform add-on
	var updatedTeam entities.Team
	require.NoError(t, db.First(&updatedTeam, team.ID).Error)
	assert.Equal(t, entities.PaymentPlanEnterprise, updatedTeam.PaymentPlan)
	assert.True(t, svc.HasEnterprisePlatform(context.Background(), team.ID))

	// Subscription record persisted
	subRec, err := svc.GetSubscriptionRecord(context.Background(), team.ID)
	require.NoError(t, err)
	require.NotNil(t, subRec)
	assert.Equal(t, "sub_001", subRec.StripeSubscriptionID)
	assert.Equal(t, entities.EntitlementTierFree, subRec.BaseTier)

	// Monitoring is PRO (isolated), LogSearch is SCALE (isolated), Agents stays FREE
	monEnt, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductMonitoring)
	require.NoError(t, err)
	assert.Equal(t, entities.EntitlementTierPro, monEnt.Tier)
	assert.Equal(t, entities.EntitlementSourceAddon, monEnt.Source)
	assert.Equal(t, 50, monEnt.MonthlyQuota)

	logsEnt, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductLogSearch)
	require.NoError(t, err)
	assert.Equal(t, entities.EntitlementTierScale, logsEnt.Tier)
	assert.Equal(t, entities.EntitlementSourceAddon, logsEnt.Source)
	require.NotNil(t, logsEnt.StripeSubscriptionItemID)
	assert.Equal(t, "si_logs", *logsEnt.StripeSubscriptionItemID)
	assert.Equal(t, 500, logsEnt.MonthlyQuota)

	agentsEnt, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductManagedAgent)
	require.NoError(t, err)
	assert.Equal(t, entities.EntitlementTierFree, agentsEnt.Tier)
	assert.Equal(t, 3, agentsEnt.MonthlyQuota)

	// Downgrade resets all entitlements and Enterprise Platform to FREE
	require.NoError(t, svc.DowngradeTeamToFree(context.Background(), team.ID))
	assert.False(t, svc.HasEnterprisePlatform(context.Background(), team.ID))
	logsAfter, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductLogSearch)
	require.NoError(t, err)
	assert.Equal(t, entities.EntitlementTierFree, logsAfter.Tier)
	assert.Equal(t, entities.EntitlementSourceProduct, logsAfter.Source)
	assert.Nil(t, logsAfter.StripeSubscriptionItemID)
	assert.Equal(t, 1, logsAfter.MonthlyQuota)
}

func TestResetPeriodUsageAndSetProductEnabled(t *testing.T) {
	db := setupBillingTestDB(t)
	team := entities.Team{Name: "beta", PaymentPlan: entities.PaymentPlanFree}
	require.NoError(t, db.Create(&team).Error)

	svc := NewService(Config{}, db)
	ents, err := svc.GetEntitlements(context.Background(), team.ID)
	require.NoError(t, err)
	assert.Len(t, ents, len(entities.AllProducts()))

	// Simulate usage
	require.NoError(t, db.Model(&entities.TeamEntitlement{}).
		Where("team_id = ? AND product = ?", team.ID, entities.ProductManagedAgent).
		Update("current_usage", 3).Error)

	// Reset usage
	nextReset := time.Now().UTC().Add(30 * 24 * time.Hour)
	require.NoError(t, svc.ResetPeriodUsage(context.Background(), team.ID, nextReset))

	agentEnt, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductManagedAgent)
	require.NoError(t, err)
	assert.Equal(t, 0, agentEnt.CurrentUsage)

	// SetProductEnabled toggles enabled without changing tier
	updated, err := svc.SetProductEnabled(context.Background(), team.ID, entities.ProductPantomath, false)
	require.NoError(t, err)
	assert.False(t, updated.Enabled)
	assert.Equal(t, entities.EntitlementTierFree, updated.Tier)
}

func TestResetExpiredUsageAcrossAllTiersAndProducts(t *testing.T) {
	db := setupBillingTestDB(t)
	team := entities.Team{Name: "enterprise-co", PaymentPlan: entities.PaymentPlanEnterprise}
	require.NoError(t, db.Create(&team).Error)

	svc := NewService(Config{}, db)
	_, err := svc.GetEntitlements(context.Background(), team.ID)
	require.NoError(t, err)

	pastReset := time.Now().UTC().Add(-24 * time.Hour)
	futureReset := time.Now().UTC().Add(10 * 24 * time.Hour)
	prevMonth := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month()-1, 15, 0, 0, 0, 0, time.UTC)

	// 1. Expired ENTERPRISE managed_agent row -> must reset to 0 and advance usage_reset_at
	require.NoError(t, db.Model(&entities.TeamEntitlement{}).
		Where("team_id = ? AND product = ?", team.ID, entities.ProductManagedAgent).
		Updates(map[string]any{
			"tier":           entities.EntitlementTierEnterprise,
			"current_usage":  500,
			"usage_reset_at": pastReset,
		}).Error)

	// 2. NULL usage_reset_at row last updated in previous month -> must reset to 0 and backfill usage_reset_at
	require.NoError(t, db.Model(&entities.TeamEntitlement{}).
		Where("team_id = ? AND product = ?", team.ID, entities.ProductMonitoring).
		Updates(map[string]any{
			"tier":           entities.EntitlementTierPro,
			"current_usage":  42,
			"usage_reset_at": nil,
			"updated_at":     prevMonth,
		}).Error)

	// 3. Active (non-expired) row -> must NOT be reset
	require.NoError(t, db.Model(&entities.TeamEntitlement{}).
		Where("team_id = ? AND product = ?", team.ID, entities.ProductLogSearch).
		Updates(map[string]any{
			"tier":           entities.EntitlementTierPro,
			"current_usage":  7,
			"usage_reset_at": futureReset,
		}).Error)

	require.NoError(t, svc.ResetExpiredFreeUsage(context.Background()))

	agentEnt, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductManagedAgent)
	require.NoError(t, err)
	assert.Equal(t, 0, agentEnt.CurrentUsage)
	require.NotNil(t, agentEnt.UsageResetAt)
	assert.True(t, agentEnt.UsageResetAt.After(time.Now().UTC()))

	monEnt, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductMonitoring)
	require.NoError(t, err)
	assert.Equal(t, 0, monEnt.CurrentUsage)
	require.NotNil(t, monEnt.UsageResetAt)
	assert.True(t, monEnt.UsageResetAt.After(time.Now().UTC()))

	logEnt, err := svc.GetEntitlement(context.Background(), team.ID, entities.ProductLogSearch)
	require.NoError(t, err)
	assert.Equal(t, 7, logEnt.CurrentUsage)
}
