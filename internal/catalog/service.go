package catalog

import (
	"context"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/gorm"
)

type Service interface {
	ListServiceCatalog(ctx context.Context, teamID uint) ([]entities.ServiceCatalogItem, error)
	UpsertServiceCatalogItem(ctx context.Context, item *entities.ServiceCatalogItem) (*entities.ServiceCatalogItem, error)
	DeleteServiceCatalogItem(ctx context.Context, teamID uint, itemID uint) error
}

type serviceImpl struct {
	db *gorm.DB
}

func NewService(db *gorm.DB) Service {
	return &serviceImpl{db: db}
}

func (s *serviceImpl) ListServiceCatalog(ctx context.Context, teamID uint) ([]entities.ServiceCatalogItem, error) {
	var items []entities.ServiceCatalogItem
	if err := s.db.WithContext(ctx).Where("team_id = ?", teamID).Order("name asc").Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}

func (s *serviceImpl) UpsertServiceCatalogItem(ctx context.Context, item *entities.ServiceCatalogItem) (*entities.ServiceCatalogItem, error) {
	if item.ID != 0 {
		var existing entities.ServiceCatalogItem
		if err := s.db.WithContext(ctx).Where("id = ? AND team_id = ?", item.ID, item.TeamID).First(&existing).Error; err != nil {
			return nil, err
		}
		existing.Slug = item.Slug
		existing.Name = item.Name
		existing.Description = item.Description
		existing.LogSearchServices = item.LogSearchServices
		existing.MonitorIDs = item.MonitorIDs
		existing.RepositoryURL = item.RepositoryURL
		existing.PantomathProduct = item.PantomathProduct
		existing.EnvironmentLabels = item.EnvironmentLabels
		if err := s.db.WithContext(ctx).Save(&existing).Error; err != nil {
			return nil, err
		}
		return &existing, nil
	}

	if err := s.db.WithContext(ctx).Create(item).Error; err != nil {
		return nil, err
	}
	return item, nil
}

func (s *serviceImpl) DeleteServiceCatalogItem(ctx context.Context, teamID uint, itemID uint) error {
	return s.db.WithContext(ctx).Where("id = ? AND team_id = ?", itemID, teamID).Delete(&entities.ServiceCatalogItem{}).Error
}
