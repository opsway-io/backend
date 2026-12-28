package usage

import (
	"context"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/gorm"
)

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
