package entitlement

import (
	"context"
	"errors"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/gorm"
)

type Service interface {
	GetEntitlements(ctx context.Context, teamID uint) ([]entities.TeamEntitlement, error)
	UpdateEntitlement(ctx context.Context, teamID uint, product entities.ProductSlug, tier entities.EntitlementTier, enabled bool) (*entities.TeamEntitlement, error)
}

type serviceImpl struct {
	db *gorm.DB
}

func NewService(db *gorm.DB) Service {
	return &serviceImpl{db: db}
}

func (s *serviceImpl) GetEntitlements(ctx context.Context, teamID uint) ([]entities.TeamEntitlement, error) {
	var entitlements []entities.TeamEntitlement
	if err := s.db.WithContext(ctx).Where("team_id = ?", teamID).Order("id asc").Find(&entitlements).Error; err != nil {
		return nil, err
	}

	if len(entitlements) == 0 {
		defaults := []entities.ProductSlug{
			entities.ProductMonitoring,
			entities.ProductLogSearch,
			entities.ProductPantomath,
			entities.ProductManagedAgent,
			entities.ProductTraces,
			entities.ProductIncidents,
			entities.ProductRunbooks,
			entities.ProductChanges,
			entities.ProductClusters,
			entities.ProductLLM,
			entities.ProductFinOps,
			entities.ProductSecurity,
			entities.ProductBaaS,
		}
		for _, prod := range defaults {
			ent := entities.TeamEntitlement{
				TeamID:       teamID,
				Product:      prod,
				Tier:         entities.EntitlementTierFree,
				Enabled:      true,
				MonthlyQuota: entities.DefaultMonthlyQuota(prod, entities.EntitlementTierFree),
				CurrentUsage: 0,
			}
			_ = s.db.WithContext(ctx).Create(&ent).Error
			entitlements = append(entitlements, ent)
		}
	}

	return entitlements, nil
}

func (s *serviceImpl) UpdateEntitlement(ctx context.Context, teamID uint, product entities.ProductSlug, tier entities.EntitlementTier, enabled bool) (*entities.TeamEntitlement, error) {
	var ent entities.TeamEntitlement
	err := s.db.WithContext(ctx).Where("team_id = ? AND product = ?", teamID, product).First(&ent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		ent = entities.TeamEntitlement{
			TeamID:       teamID,
			Product:      product,
			Tier:         tier,
			Enabled:      enabled,
			MonthlyQuota: entities.DefaultMonthlyQuota(product, tier),
		}
		if err := s.db.WithContext(ctx).Create(&ent).Error; err != nil {
			return nil, err
		}
		return &ent, nil
	} else if err != nil {
		return nil, err
	}

	ent.Tier = tier
	ent.Enabled = enabled
	ent.MonthlyQuota = entities.DefaultMonthlyQuota(product, tier)
	if err := s.db.WithContext(ctx).Save(&ent).Error; err != nil {
		return nil, err
	}
	return &ent, nil
}
