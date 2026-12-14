package usage

import (
	"context"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

// StartRetentionReaper periodically prunes expired ClickHouse probe checks and
// completed Autonomous Agent investigations according to each team's effective
// plan-capped retention policy.
func StartRetentionReaper(ctx context.Context, pgDB *gorm.DB, chDB *gorm.DB, logger *logrus.Entry, interval time.Duration) {
	StartRetentionReaperWithLock(ctx, pgDB, chDB, nil, logger, interval)
}

// StartRetentionReaperWithLock coordinates the periodic retention sweep across multiple
// replicas using a Redis SetNX interval lock when rdb is provided.
func StartRetentionReaperWithLock(ctx context.Context, pgDB *gorm.DB, chDB *gorm.DB, rdb *redis.Client, logger *logrus.Entry, interval time.Duration) {
	if pgDB == nil {
		return
	}
	if interval < time.Minute {
		interval = time.Hour
	}
	lockTTL := interval - 30*time.Second
	if lockTTL < 30*time.Second {
		lockTTL = 30 * time.Second
	}

	runOnce := func() {
		if !hubcontrol.TryAcquireIntervalLock(ctx, rdb, "hub:lock:retention_reaper", lockTTL) {
			return
		}
		ReapExpiredDataOnce(ctx, pgDB, chDB, logger)
	}

	go func() {
		// Short initial delay so startup migrations complete cleanly.
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Minute):
		}

		runOnce()

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runOnce()
			}
		}
	}()
}

// ReapExpiredDataOnce executes a single retention sweep across all teams.
func ReapExpiredDataOnce(ctx context.Context, pgDB *gorm.DB, chDB *gorm.DB, logger *logrus.Entry) (prunedInvestigations int64) {
	if pgDB == nil {
		return 0
	}

	var teams []entities.Team
	if err := pgDB.WithContext(ctx).Find(&teams).Error; err != nil {
		if logger != nil {
			logger.WithError(err).Warn("retention reaper: failed to list teams")
		}
		return 0
	}

	now := time.Now().UTC()
	for i := range teams {
		team := &teams[i]
		monTier := resolveTeamProductTier(ctx, pgDB, team, entities.ProductMonitoring)
		agentTier := resolveTeamProductTier(ctx, pgDB, team, entities.ProductManagedAgent)

		// 1. Prune expired Monitoring probe checks in ClickHouse
		if chDB != nil {
			monDays := team.EffectiveMonitoringRetentionDays(monTier)
			cutoff := now.AddDate(0, 0, -monDays)
			if err := chDB.WithContext(ctx).Exec(
				"ALTER TABLE checks DELETE WHERE team_id = ? AND created_at < ?",
				uint64(team.ID), cutoff,
			).Error; err != nil && logger != nil {
				logger.WithError(err).WithField("team_id", team.ID).Debug("retention reaper: ClickHouse check delete skipped")
			}
		}

		// 2. Prune expired completed Autonomous Agent investigations in PostgreSQL
		agentDays := team.EffectiveAgentRetentionDays(agentTier)
		agentCutoff := now.AddDate(0, 0, -agentDays)
		res := pgDB.WithContext(ctx).
			Where("team_id = ? AND created_at < ? AND status NOT IN ?", team.ID, agentCutoff, []string{"PENDING", "RUNNING", "IN_PROGRESS"}).
			Delete(&entities.IncidentInvestigation{})
		if res.Error != nil {
			if logger != nil {
				logger.WithError(res.Error).WithField("team_id", team.ID).Warn("retention reaper: failed to prune expired investigations")
			}
		} else {
			prunedInvestigations += res.RowsAffected
		}
	}
	return prunedInvestigations
}

func resolveTeamProductTier(ctx context.Context, db *gorm.DB, team *entities.Team, product entities.ProductSlug) entities.EntitlementTier {
	if db == nil {
		return team.EffectiveProductTier(product)
	}
	if isPlatformAdminTeam(ctx, db, team.ID) {
		return entities.EntitlementTierScale
	}
	var ent entities.TeamEntitlement
	if err := db.WithContext(ctx).Where("team_id = ? AND product = ?", team.ID, product).First(&ent).Error; err == nil {
		return entities.NormalizeProductTier(string(ent.Tier))
	}
	return team.EffectiveProductTier(product)
}
