package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/products"
	"gorm.io/gorm"
)

type DiscoveredResource struct {
	ID      uint                   `json:"id"`
	Name    string                 `json:"name"`
	Product string                 `json:"product,omitempty"`
	Type    string                 `json:"type,omitempty"`
	Meta    map[string]interface{} `json:"meta,omitempty"`
}

type Service interface {
	ListServiceCatalog(ctx context.Context, teamID uint) ([]entities.ServiceCatalogItem, error)
	UpsertServiceCatalogItem(ctx context.Context, item *entities.ServiceCatalogItem) (*entities.ServiceCatalogItem, error)
	DeleteServiceCatalogItem(ctx context.Context, teamID uint, itemID uint) error
	DiscoverMonitoringResources(ctx context.Context, teamID uint) ([]DiscoveredResource, error)
	DiscoverAllProductResources(ctx context.Context, teamID uint) []DiscoveredResource
}

type serviceImpl struct {
	db         *gorm.DB
	products   *products.Registry
	httpClient *http.Client
}

func NewService(db *gorm.DB, productRegistry *products.Registry) Service {
	return &serviceImpl{
		db:         db,
		products:   productRegistry,
		httpClient: &http.Client{Timeout: 3 * time.Second},
	}
}

// DiscoverAllProductResources asks every deployed product for the resources
// it can contribute to the service catalog. Unreachable products are skipped.
func (s *serviceImpl) DiscoverAllProductResources(ctx context.Context, teamID uint) []DiscoveredResource {
	var all []DiscoveredResource
	for _, p := range s.products.Deployed() {
		if res, err := s.fetchProductResources(ctx, teamID, entities.ProductSlug(p.Slug)); err == nil {
			all = append(all, res...)
		}
	}
	return all
}

func (s *serviceImpl) DiscoverMonitoringResources(ctx context.Context, teamID uint) ([]DiscoveredResource, error) {
	return s.fetchProductResources(ctx, teamID, entities.ProductMonitoring)
}

// catalogResource accepts both resource shapes products return
// ({id,name,type} and {resourceId,resourceType,name,url}).
type catalogResource struct {
	ID           interface{}            `json:"id"`
	ResourceID   interface{}            `json:"resourceId"`
	Name         string                 `json:"name"`
	Product      string                 `json:"product"`
	Type         string                 `json:"type"`
	ResourceType string                 `json:"resourceType"`
	URL          string                 `json:"url"`
	Meta         map[string]interface{} `json:"meta,omitempty"`
}

func numericID(v interface{}) uint {
	switch id := v.(type) {
	case float64:
		if id > 0 {
			return uint(id)
		}
	case string:
		if n, err := strconv.ParseUint(id, 10, 64); err == nil {
			return uint(n)
		}
	}
	return 0
}

func (s *serviceImpl) fetchProductResources(ctx context.Context, teamID uint, product entities.ProductSlug) ([]DiscoveredResource, error) {
	ep, ok := s.products.Endpoint(string(product))
	if !ok {
		return []DiscoveredResource{}, nil
	}
	tenant := fmt.Sprintf("team_%d", teamID)
	endpoint := fmt.Sprintf("%s/v1/internal/catalog-resources?tenant=%s", ep.URL, url.QueryEscape(tenant))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Opsway-Tenant-ID", tenant)
	if ep.InternalKey != "" {
		req.Header.Set("Authorization", "Bearer "+ep.InternalKey)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s catalog-resources returned status %d", product, resp.StatusCode)
	}
	var parsed struct {
		Resources []catalogResource `json:"resources"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]DiscoveredResource, 0, len(parsed.Resources))
	for _, r := range parsed.Resources {
		id := numericID(r.ID)
		if id == 0 {
			id = numericID(r.ResourceID)
		}
		typ := r.Type
		if typ == "" {
			typ = r.ResourceType
		}
		meta := r.Meta
		if r.URL != "" {
			if meta == nil {
				meta = map[string]interface{}{}
			}
			meta["url"] = r.URL
		}
		out = append(out, DiscoveredResource{
			ID:      id,
			Name:    r.Name,
			Product: string(product),
			Type:    typ,
			Meta:    meta,
		})
	}
	return out, nil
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
