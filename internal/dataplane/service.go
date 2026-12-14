package dataplane

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
)

const RelayTokenPrefix = "opsway_dp_"

type DataPlaneView struct {
	TeamID          uint                   `json:"teamId"`
	Product         entities.ProductSlug   `json:"product"`
	Mode            entities.DataPlaneMode `json:"mode"`
	DisplayName     string                 `json:"displayName"`
	Region          string                 `json:"region"`
	TokenPrefix     string                 `json:"tokenPrefix,omitempty"`
	Connected       bool                   `json:"connected"`
	Status          string                 `json:"status"`
	AgentVersion    string                 `json:"agentVersion,omitempty"`
	LastConnectedAt *time.Time             `json:"lastConnectedAt,omitempty"`
	LastHeartbeatAt *time.Time             `json:"lastHeartbeatAt,omitempty"`
}

type ConfigureInput struct {
	Mode        entities.DataPlaneMode
	DisplayName string
	Region      string
}

type ConfigureResult struct {
	DataPlane  DataPlaneView `json:"dataPlane"`
	RelayToken string        `json:"relayToken,omitempty"`
}

type ProxiedResponse struct {
	Status  int
	Headers http.Header
	Body    []byte
}

type Service interface {
	ListForTeam(ctx context.Context, teamID uint) ([]DataPlaneView, error)
	GetForTeamProduct(ctx context.Context, teamID uint, product entities.ProductSlug) (*DataPlaneView, error)
	Configure(ctx context.Context, teamID uint, product entities.ProductSlug, input ConfigureInput) (*ConfigureResult, error)
	RotateToken(ctx context.Context, teamID uint, product entities.ProductSlug) (*ConfigureResult, error)
	Delete(ctx context.Context, teamID uint, product entities.ProductSlug) error
	DeleteAllForTeam(ctx context.Context, teamID uint) error
	AuthenticateRelayToken(ctx context.Context, rawToken string) (*entities.TeamDataPlane, error)
	ServeTunnel(teamID uint, product entities.ProductSlug, conn *websocket.Conn, initialMeta HelloFrame)
	IsBYOCEnabled(ctx context.Context, teamID uint, product entities.ProductSlug) (bool, error)
	ProxyHTTP(ctx context.Context, teamID uint, product entities.ProductSlug, method, path, rawQuery string, headers http.Header, body []byte) (*ProxiedResponse, error)
	Broker() *Broker
}

type serviceImpl struct {
	db     *gorm.DB
	broker *Broker
	logger *logrus.Entry
}

func NewService(db *gorm.DB, logger *logrus.Entry) Service {
	if logger == nil {
		logger = logrus.NewEntry(logrus.New())
	}
	broker := NewBroker(logger)
	svc := &serviceImpl{
		db:     db,
		broker: broker,
		logger: logger.WithField("module", "dataplane"),
	}
	broker.SetStateHook(svc.persistSessionState)
	return svc
}

func (s *serviceImpl) Broker() *Broker {
	return s.broker
}

func (s *serviceImpl) persistSessionState(key SessionKey, info SessionInfo, connected bool) {
	if s.db == nil {
		return
	}
	updates := map[string]interface{}{
		"status": "disconnected",
	}
	if connected {
		now := time.Now().UTC()
		updates["status"] = "connected"
		updates["last_connected_at"] = &now
		updates["last_heartbeat_at"] = &now
		if info.AgentVersion != "" {
			updates["agent_version"] = info.AgentVersion
		}
		if info.Region != "" {
			updates["region"] = info.Region
		}
	}
	_ = s.db.Model(&entities.TeamDataPlane{}).
		Where("team_id = ? AND product = ?", key.TeamID, key.Product).
		Updates(updates).Error
}

func generateRelayToken() (plaintext, prefix, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", err
	}
	plaintext = RelayTokenPrefix + hex.EncodeToString(buf)
	prefix = plaintext[:18]
	sum := sha256.Sum256([]byte(plaintext))
	hash = hex.EncodeToString(sum[:])
	return plaintext, prefix, hash, nil
}

func hashRelayToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func (s *serviceImpl) toView(teamID uint, product entities.ProductSlug, rec *entities.TeamDataPlane) DataPlaneView {
	view := DataPlaneView{
		TeamID:  teamID,
		Product: product,
		Mode:    entities.DataPlaneModeManagedSaaS,
		Status:  "managed",
	}
	if rec != nil {
		view.Mode = entities.NormalizeDataPlaneMode(string(rec.Mode))
		view.DisplayName = rec.DisplayName
		view.Region = rec.Region
		view.TokenPrefix = rec.TokenPrefix
		view.AgentVersion = rec.AgentVersion
		view.LastConnectedAt = rec.LastConnectedAt
		view.LastHeartbeatAt = rec.LastHeartbeatAt
	}
	if view.Mode == entities.DataPlaneModeBYOCTunnel {
		live := s.broker.GetSessionInfo(teamID, product)
		view.Connected = live.Connected
		if live.Connected {
			view.Status = "connected"
			if live.AgentVersion != "" {
				view.AgentVersion = live.AgentVersion
			}
			if live.Region != "" && view.Region == "" {
				view.Region = live.Region
			}
			connAt := live.ConnectedAt
			hbAt := live.LastHeartbeatAt
			view.LastConnectedAt = &connAt
			view.LastHeartbeatAt = &hbAt
		} else {
			view.Status = "disconnected"
		}
	}
	return view
}

func (s *serviceImpl) ListForTeam(ctx context.Context, teamID uint) ([]DataPlaneView, error) {
	byProduct := make(map[entities.ProductSlug]*entities.TeamDataPlane)
	if s.db != nil {
		var rows []entities.TeamDataPlane
		if err := s.db.WithContext(ctx).Where("team_id = ?", teamID).Find(&rows).Error; err != nil {
			return nil, err
		}
		for i := range rows {
			r := rows[i]
			byProduct[r.Product] = &r
		}
	}

	products := entities.SupportedDataPlaneProducts()
	out := make([]DataPlaneView, 0, len(products))
	for _, p := range products {
		out = append(out, s.toView(teamID, p, byProduct[p]))
	}
	return out, nil
}

func (s *serviceImpl) GetForTeamProduct(ctx context.Context, teamID uint, product entities.ProductSlug) (*DataPlaneView, error) {
	if !entities.IsSupportedDataPlaneProduct(product) {
		return nil, fmt.Errorf("unsupported product: %s", product)
	}
	var rec entities.TeamDataPlane
	var recPtr *entities.TeamDataPlane
	if s.db != nil {
		err := s.db.WithContext(ctx).
			Where("team_id = ? AND product = ?", teamID, product).
			First(&rec).Error
		if err == nil {
			recPtr = &rec
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	view := s.toView(teamID, product, recPtr)
	return &view, nil
}

func (s *serviceImpl) Configure(ctx context.Context, teamID uint, product entities.ProductSlug, input ConfigureInput) (*ConfigureResult, error) {
	if !entities.IsSupportedDataPlaneProduct(product) {
		return nil, fmt.Errorf("unsupported product: %s", product)
	}
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}

	mode := entities.NormalizeDataPlaneMode(string(input.Mode))
	var rec entities.TeamDataPlane
	err := s.db.WithContext(ctx).
		Where("team_id = ? AND product = ?", teamID, product).
		First(&rec).Error
	exists := err == nil
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	var plainToken string
	managedPlaceholderHash := fmt.Sprintf("managed:%d:%s", teamID, product)
	if !exists {
		rec = entities.TeamDataPlane{
			TeamID:      teamID,
			Product:     product,
			Mode:        mode,
			DisplayName: strings.TrimSpace(input.DisplayName),
			Region:      strings.TrimSpace(input.Region),
			Status:      "disconnected",
		}
		if mode == entities.DataPlaneModeBYOCTunnel {
			tok, prefix, hash, genErr := generateRelayToken()
			if genErr != nil {
				return nil, genErr
			}
			plainToken = tok
			rec.TokenPrefix = prefix
			rec.TokenHash = hash
		} else {
			// Use a deterministic non-token placeholder to satisfy the unique index without
			// blocking token generation when the team later switches to byoc_tunnel.
			rec.TokenPrefix = ""
			rec.TokenHash = managedPlaceholderHash
			rec.Status = "managed"
		}
		if err := s.db.WithContext(ctx).Create(&rec).Error; err != nil {
			return nil, err
		}
	} else {
		prevMode := entities.NormalizeDataPlaneMode(string(rec.Mode))
		rec.Mode = mode
		if strings.TrimSpace(input.DisplayName) != "" || mode == entities.DataPlaneModeBYOCTunnel {
			rec.DisplayName = strings.TrimSpace(input.DisplayName)
		}
		if strings.TrimSpace(input.Region) != "" || mode == entities.DataPlaneModeBYOCTunnel {
			rec.Region = strings.TrimSpace(input.Region)
		}
		if mode == entities.DataPlaneModeBYOCTunnel &&
			(prevMode != entities.DataPlaneModeBYOCTunnel || rec.TokenHash == "" || strings.HasPrefix(rec.TokenHash, "managed:")) {
			tok, prefix, hash, genErr := generateRelayToken()
			if genErr != nil {
				return nil, genErr
			}
			plainToken = tok
			rec.TokenPrefix = prefix
			rec.TokenHash = hash
			rec.Status = "disconnected"
		}
		if mode == entities.DataPlaneModeManagedSaaS {
			s.broker.Disconnect(teamID, product)
			rec.TokenPrefix = ""
			rec.TokenHash = managedPlaceholderHash
			rec.Status = "managed"
		}
		if err := s.db.WithContext(ctx).Save(&rec).Error; err != nil {
			return nil, err
		}
	}

	return &ConfigureResult{
		DataPlane:  s.toView(teamID, product, &rec),
		RelayToken: plainToken,
	}, nil
}

func (s *serviceImpl) RotateToken(ctx context.Context, teamID uint, product entities.ProductSlug) (*ConfigureResult, error) {
	if !entities.IsSupportedDataPlaneProduct(product) {
		return nil, fmt.Errorf("unsupported product: %s", product)
	}
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}

	tok, prefix, hash, err := generateRelayToken()
	if err != nil {
		return nil, err
	}

	var rec entities.TeamDataPlane
	err = s.db.WithContext(ctx).
		Where("team_id = ? AND product = ?", teamID, product).
		First(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		rec = entities.TeamDataPlane{
			TeamID:      teamID,
			Product:     product,
			Mode:        entities.DataPlaneModeBYOCTunnel,
			TokenPrefix: prefix,
			TokenHash:   hash,
			Status:      "disconnected",
		}
		if err := s.db.WithContext(ctx).Create(&rec).Error; err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else {
		rec.Mode = entities.DataPlaneModeBYOCTunnel
		rec.TokenPrefix = prefix
		rec.TokenHash = hash
		rec.Status = "disconnected"
		if err := s.db.WithContext(ctx).Save(&rec).Error; err != nil {
			return nil, err
		}
	}

	s.broker.Disconnect(teamID, product)

	return &ConfigureResult{
		DataPlane:  s.toView(teamID, product, &rec),
		RelayToken: tok,
	}, nil
}

func (s *serviceImpl) Delete(ctx context.Context, teamID uint, product entities.ProductSlug) error {
	if !entities.IsSupportedDataPlaneProduct(product) {
		return fmt.Errorf("unsupported product: %s", product)
	}
	s.broker.Disconnect(teamID, product)
	if s.db == nil {
		return nil
	}
	return s.db.WithContext(ctx).
		Where("team_id = ? AND product = ?", teamID, product).
		Delete(&entities.TeamDataPlane{}).Error
}

func (s *serviceImpl) DeleteAllForTeam(ctx context.Context, teamID uint) error {
	for _, p := range []entities.ProductSlug{
		entities.ProductMonitoring,
		entities.ProductLogSearch,
		entities.ProductPantomath,
		entities.ProductManagedAgent,
	} {
		s.broker.Disconnect(teamID, p)
	}
	if s.db == nil {
		return nil
	}
	return s.db.WithContext(ctx).
		Where("team_id = ?", teamID).
		Delete(&entities.TeamDataPlane{}).Error
}

func (s *serviceImpl) AuthenticateRelayToken(ctx context.Context, rawToken string) (*entities.TeamDataPlane, error) {
	trimmed := strings.TrimSpace(rawToken)
	if !strings.HasPrefix(trimmed, RelayTokenPrefix) {
		return nil, errors.New("invalid relay token format")
	}
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	hash := hashRelayToken(trimmed)
	var rec entities.TeamDataPlane
	if err := s.db.WithContext(ctx).Where("token_hash = ?", hash).First(&rec).Error; err != nil {
		return nil, err
	}
	if rec.Mode != entities.DataPlaneModeBYOCTunnel {
		return nil, errors.New("BYOC tunnel mode is disabled for this product")
	}
	return &rec, nil
}

func (s *serviceImpl) ServeTunnel(teamID uint, product entities.ProductSlug, conn *websocket.Conn, initialMeta HelloFrame) {
	s.broker.ServeSession(teamID, product, conn, initialMeta)
}

func (s *serviceImpl) IsBYOCEnabled(ctx context.Context, teamID uint, product entities.ProductSlug) (bool, error) {
	if s.db == nil {
		return false, nil
	}
	var rec entities.TeamDataPlane
	err := s.db.WithContext(ctx).
		Select("mode").
		Where("team_id = ? AND product = ?", teamID, product).
		First(&rec).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return rec.Mode == entities.DataPlaneModeBYOCTunnel, nil
}

func (s *serviceImpl) ProxyHTTP(
	ctx context.Context,
	teamID uint,
	product entities.ProductSlug,
	method, path, rawQuery string,
	headers http.Header,
	body []byte,
) (*ProxiedResponse, error) {
	enabled, err := s.IsBYOCEnabled(ctx, teamID, product)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, fmt.Errorf("BYOC tunnel mode is not enabled for %s", product)
	}

	hdrMap := make(map[string][]string, len(headers)+1)
	for k, vals := range headers {
		if isHopByHopHeader(k) {
			continue
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		hdrMap[k] = cp
	}
	// Always stamp canonical tenant header from authenticated Hub team context.
	hdrMap["X-Opsway-Tenant-ID"] = []string{fmt.Sprintf("team_%d", teamID)}

	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	reqFrame := &HTTPRequestFrame{
		Method:     method,
		Path:       path,
		Query:      rawQuery,
		Headers:    hdrMap,
		BodyBase64: base64.StdEncoding.EncodeToString(body),
	}

	respFrame, err := s.broker.RoundTrip(ctx, teamID, product, reqFrame)
	if err != nil {
		return nil, err
	}
	if respFrame.Error != "" && respFrame.Status == 0 {
		return nil, fmt.Errorf("BYOC upstream error: %s", respFrame.Error)
	}

	var respBody []byte
	if respFrame.BodyBase64 != "" {
		decoded, decErr := base64.StdEncoding.DecodeString(respFrame.BodyBase64)
		if decErr != nil {
			return nil, fmt.Errorf("failed to decode BYOC response body: %w", decErr)
		}
		respBody = decoded
	}

	outHeaders := make(http.Header, len(respFrame.Headers))
	for k, vals := range respFrame.Headers {
		if isHopByHopHeader(k) {
			continue
		}
		for _, v := range vals {
			outHeaders.Add(k, v)
		}
	}

	status := respFrame.Status
	if status == 0 {
		status = http.StatusBadGateway
	}
	return &ProxiedResponse{
		Status:  status,
		Headers: outHeaders,
		Body:    respBody,
	}, nil
}

func isHopByHopHeader(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade", "host", "content-length",
		"cookie", "set-cookie":
		return true
	default:
		return false
	}
}
