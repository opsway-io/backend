package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/entities"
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
	SetMonitoringConfig(monitoringURL, internalKey string)
	SetProductConfig(product entities.ProductSlug, baseURL, internalKey string)
	ListServiceCatalog(ctx context.Context, teamID uint) ([]entities.ServiceCatalogItem, error)
	UpsertServiceCatalogItem(ctx context.Context, item *entities.ServiceCatalogItem) (*entities.ServiceCatalogItem, error)
	DeleteServiceCatalogItem(ctx context.Context, teamID uint, itemID uint) error
	DiscoverMonitoringResources(ctx context.Context, teamID uint) ([]DiscoveredResource, error)
	DiscoverAllProductResources(ctx context.Context, teamID uint) []DiscoveredResource
}

type productEndpoint struct {
	baseURL     string
	internalKey string
}

type serviceImpl struct {
	db                    *gorm.DB
	monitoringURL         string
	monitoringInternalKey string
	productEndpoints      map[entities.ProductSlug]productEndpoint
	httpClient            *http.Client
}

func NewService(db *gorm.DB) Service {
	return &serviceImpl{
		db:               db,
		productEndpoints: make(map[entities.ProductSlug]productEndpoint),
		httpClient:       &http.Client{Timeout: 3 * time.Second},
	}
}

func (s *serviceImpl) SetMonitoringConfig(monitoringURL, internalKey string) {
	s.monitoringURL = strings.TrimRight(strings.TrimSpace(monitoringURL), "/")
	s.monitoringInternalKey = strings.TrimSpace(internalKey)
	s.SetProductConfig(entities.ProductMonitoring, monitoringURL, internalKey)
	if s.httpClient == nil {
		s.httpClient = &http.Client{Timeout: 3 * time.Second}
	}
}

func (s *serviceImpl) SetProductConfig(product entities.ProductSlug, baseURL, internalKey string) {
	cleanURL := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if cleanURL == "" {
		return
	}
	if s.productEndpoints == nil {
		s.productEndpoints = make(map[entities.ProductSlug]productEndpoint)
	}
	s.productEndpoints[product] = productEndpoint{
		baseURL:     cleanURL,
		internalKey: strings.TrimSpace(internalKey),
	}
}

func (s *serviceImpl) DiscoverAllProductResources(ctx context.Context, teamID uint) []DiscoveredResource {
	var all []DiscoveredResource
	if mon, err := s.DiscoverMonitoringResources(ctx, teamID); err == nil {
		all = append(all, mon...)
	}
	for _, prod := range []entities.ProductSlug{
		entities.ProductLogSearch,
		entities.ProductPantomath,
		entities.ProductManagedAgent,
	} {
		ep, ok := s.productEndpoints[prod]
		if !ok || ep.baseURL == "" {
			continue
		}
		if res, err := s.fetchRemoteProductResources(ctx, teamID, prod, ep.baseURL, ep.internalKey); err == nil {
			all = append(all, res...)
		}
	}
	return all
}

func (s *serviceImpl) fetchRemoteProductResources(ctx context.Context, teamID uint, product entities.ProductSlug, baseURL, internalKey string) ([]DiscoveredResource, error) {
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	tenant := fmt.Sprintf("team_%d", teamID)
	endpoint := fmt.Sprintf("%s/v1/internal/catalog-resources?tenant=%s", baseURL, url.QueryEscape(tenant))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Opsway-Tenant-ID", tenant)
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s catalog-resources returned status %d", product, resp.StatusCode)
	}
	var parsed struct {
		Resources []struct {
			ID   interface{}            `json:"id"`
			Name string                 `json:"name"`
			Type string                 `json:"type"`
			Meta map[string]interface{} `json:"meta,omitempty"`
		} `json:"resources"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]DiscoveredResource, 0, len(parsed.Resources))
	for _, r := range parsed.Resources {
		var numericID uint
		if f, ok := r.ID.(float64); ok && f > 0 {
			numericID = uint(f)
		}
		out = append(out, DiscoveredResource{
			ID:      numericID,
			Name:    r.Name,
			Product: string(product),
			Type:    r.Type,
			Meta:    r.Meta,
		})
	}
	return out, nil
}

func (s *serviceImpl) DiscoverMonitoringResources(ctx context.Context, teamID uint) ([]DiscoveredResource, error) {
	if s.monitoringURL != "" {
		if resources, err := s.fetchRemoteMonitoringResources(ctx, teamID); err == nil {
			return resources, nil
		}
	}

	if s.db == nil {
		return []DiscoveredResource{}, nil
	}
	var rows []struct {
		ID   uint   `gorm:"column:id"`
		Name string `gorm:"column:name"`
	}
	if err := s.db.WithContext(ctx).
		Table("monitors").
		Select("id, name").
		Where("team_id = ?", teamID).
		Order("name asc").
		Find(&rows).Error; err != nil {
		return []DiscoveredResource{}, err
	}
	out := make([]DiscoveredResource, 0, len(rows))
	for _, r := range rows {
		out = append(out, DiscoveredResource{
			ID:      r.ID,
			Name:    r.Name,
			Product: string(entities.ProductMonitoring),
			Type:    "monitor",
		})
	}
	return out, nil
}

func (s *serviceImpl) fetchRemoteMonitoringResources(ctx context.Context, teamID uint) ([]DiscoveredResource, error) {
	client := s.httpClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	endpoint := fmt.Sprintf("%s/v1/internal/catalog-resources?tenant=%s",
		s.monitoringURL, url.QueryEscape(fmt.Sprintf("team_%d", teamID)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if s.monitoringInternalKey != "" {
		req.Header.Set("Authorization", "Bearer "+s.monitoringInternalKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("monitoring catalog-resources returned status %d", resp.StatusCode)
	}
	var parsed struct {
		Product   string               `json:"product"`
		TeamID    uint                 `json:"teamId"`
		Resources []DiscoveredResource `json:"resources"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]DiscoveredResource, 0, len(parsed.Resources))
	for _, r := range parsed.Resources {
		if r.Product == "" {
			r.Product = string(entities.ProductMonitoring)
		}
		if r.Type == "" {
			r.Type = "monitor"
		}
		out = append(out, r)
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
