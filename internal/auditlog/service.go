package auditlog

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/gorm"
)

type Service struct {
	db *gorm.DB
}

func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

func (s *Service) Record(ctx context.Context, entry entities.WorkspaceAuditLog) error {
	if s == nil || s.db == nil || entry.TeamID == 0 || entry.Action == "" {
		return nil
	}
	return s.db.WithContext(ctx).Create(&entry).Error
}

func (s *Service) ListByTeam(ctx context.Context, teamID uint, offset, limit int) ([]entities.WorkspaceAuditLog, int64, error) {
	if s == nil || s.db == nil {
		return []entities.WorkspaceAuditLog{}, 0, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	if err := s.db.WithContext(ctx).Model(&entities.WorkspaceAuditLog{}).Where("team_id = ?", teamID).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var logs []entities.WorkspaceAuditLog
	if err := s.db.WithContext(ctx).
		Where("team_id = ?", teamID).
		Order("created_at DESC").
		Offset(offset).
		Limit(limit).
		Find(&logs).Error; err != nil {
		return nil, 0, err
	}
	return logs, total, nil
}

// Middleware automatically records successful mutating team API requests into workspace_audit_logs.
func (s *Service) Middleware() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			err := next(c)
			method := c.Request().Method
			if err != nil || method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
				return err
			}
			if c.Response().Status >= 400 {
				return err
			}
			teamIDStr := strings.TrimSpace(c.Param("teamId"))
			parsedTeamID, parseErr := strconv.ParseUint(teamIDStr, 10, 64)
			if parseErr != nil || parsedTeamID == 0 {
				return err
			}

			var userID *uint
			if claims, ok := c.Get("jwt_claims").(*authentication.AccessClaims); ok && claims != nil {
				if parsedUID, uidErr := strconv.ParseUint(strings.TrimSpace(claims.Subject), 10, 64); uidErr == nil && parsedUID > 0 {
					u := uint(parsedUID)
					userID = &u
				}
			}
			if userID == nil {
				if rawUID := c.Get("userId"); rawUID != nil {
					switch v := rawUID.(type) {
					case uint:
						if v > 0 {
							u := v
							userID = &u
						}
					case int:
						if v > 0 {
							u := uint(v)
							userID = &u
						}
					}
				}
			}

			routePath := c.Path()
			if routePath == "" {
				routePath = c.Request().URL.Path
			}
			resource := deriveResource(routePath)
			entry := entities.WorkspaceAuditLog{
				TeamID:     uint(parsedTeamID),
				UserID:     userID,
				Action:     fmt.Sprintf("%s %s", method, routePath),
				Resource:   resource,
				ResourceID: firstNonEmpty(c.Param("keyId"), c.Param("userId"), c.Param("serviceId"), c.Param("ruleId"), c.Param("product"), teamIDStr),
				Details:    fmt.Sprintf("HTTP %d %s", c.Response().Status, c.Request().URL.Path),
				IPAddress:  c.RealIP(),
			}
			_ = s.Record(c.Request().Context(), entry)
			return err
		}
	}
}

func deriveResource(path string) string {
	switch {
	case strings.Contains(path, "api-keys") || strings.Contains(path, "apikeys"):
		return "api_key"
	case strings.Contains(path, "billing") || strings.Contains(path, "checkout") || strings.Contains(path, "overage"):
		return "billing"
	case strings.Contains(path, "data-planes"):
		return "data_plane"
	case strings.Contains(path, "entitlements"):
		return "entitlement"
	case strings.Contains(path, "users") || strings.Contains(path, "invites"):
		return "team_member"
	case strings.Contains(path, "integrations"):
		return "integration"
	case strings.Contains(path, "service-catalog"):
		return "service_catalog"
	case strings.Contains(path, "agent"):
		return "autonomous_agent"
	default:
		return "workspace"
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
