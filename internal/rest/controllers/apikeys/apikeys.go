package apikeys

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/entities"
	hs "github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/helpers"
)

type GetApiKeysRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=0"`
}

type GetApiKeysResponse struct {
	ApiKeys []GetApiKeysResponseApiKey `json:"apiKeys"`
}

type GetApiKeysResponseApiKey struct {
	ID             uint     `json:"id"`
	Name           string   `json:"name"`
	Prefix         string   `json:"prefix"`
	Scopes         []string `json:"scopes"`
	AppID          string   `json:"appId,omitempty"`
	AllowedOrigins []string `json:"allowedOrigins,omitempty"`
	ExpiresAt      *string  `json:"expiresAt,omitempty"`
	LastUsedAt     *string  `json:"lastUsedAt,omitempty"`
	CreatedAt      string   `json:"createdAt"`
}

func (h *Handlers) GetApiKeys(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[GetApiKeysRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind GetApiKeysRequest")
		return echo.ErrBadRequest
	}

	keys, err := h.ApiKeyService.GetByTeamID(c.Request().Context(), req.TeamID)
	if err != nil {
		c.Log.WithError(err).Error("failed to get api keys")
		return echo.ErrInternalServerError
	}

	resp := h.newGetApiKeysResponse(keys)

	return c.JSON(http.StatusOK, resp)
}

func (h *Handlers) newGetApiKeysResponse(keys *[]entities.APIKey) *GetApiKeysResponse {
	resp := &GetApiKeysResponse{
		ApiKeys: make([]GetApiKeysResponseApiKey, len(*keys)),
	}

	for i, k := range *keys {
		prefix := k.Prefix
		if prefix == "" {
			prefix = "opsway_…"
		}
		scopes := k.Scopes
		if len(scopes) == 0 {
			scopes = []string{"all"}
		}
		var expiresAt *string
		if k.ExpiresAt != nil {
			formatted := k.ExpiresAt.UTC().Format(time.RFC3339)
			expiresAt = &formatted
		}
		var lastUsedAt *string
		if k.LastUsedAt != nil {
			formatted := k.LastUsedAt.UTC().Format(time.RFC3339)
			lastUsedAt = &formatted
		}
		resp.ApiKeys[i] = GetApiKeysResponseApiKey{
			ID:             k.ID,
			Name:           k.Name,
			Prefix:         prefix,
			Scopes:         scopes,
			AppID:          k.AppID,
			AllowedOrigins: k.AllowedOrigins,
			ExpiresAt:      expiresAt,
			LastUsedAt:     lastUsedAt,
			CreatedAt:      k.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		}
	}

	return resp
}

type PostApiKeyRequest struct {
	TeamID         uint     `param:"teamId" validate:"required,numeric,gte=0"`
	Name           string   `json:"name" validate:"required,max=255"`
	Scopes         []string `json:"scopes"`
	AppID          string   `json:"appId" validate:"max=128"`
	AllowedOrigins []string `json:"allowedOrigins"`
	ExpiresInDays  *int     `json:"expiresInDays"`
}

type PostApiKeyResponse struct {
	PlaintextKey string `json:"plaintextKey"`
	Key          string `json:"key"`
}

func (h *Handlers) PostApiKey(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[PostApiKeyRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind PostApiKeyRequest")
		return echo.ErrBadRequest
	}

	var expiresAt *time.Time
	if req.ExpiresInDays != nil && *req.ExpiresInDays > 0 {
		days := *req.ExpiresInDays
		if days > 3650 {
			days = 3650
		}
		exp := time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)
		expiresAt = &exp
	}

	plaintextKey, err := h.ApiKeyService.CreateWithMetadata(c.Request().Context(), req.TeamID, req.Name, req.Scopes, expiresAt, req.AppID, req.AllowedOrigins)
	if err != nil {
		if errors.Is(err, apikey.ErrInvalidScope) || errors.Is(err, apikey.ErrInvalidOrigin) {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		c.Log.WithError(err).Error("failed to create api key")
		return echo.ErrInternalServerError
	}

	return c.JSON(http.StatusCreated, PostApiKeyResponse{
		PlaintextKey: plaintextKey,
		Key:          plaintextKey,
	})
}

type DeleteApiKeyRequest struct {
	TeamID uint `param:"teamId" validate:"required,numeric,gte=0"`
	KeyID  uint `param:"keyId" validate:"required,numeric,gte=0"`
}

func (h *Handlers) DeleteApiKey(c hs.AuthenticatedContext) error {
	req, err := helpers.Bind[DeleteApiKeyRequest](c)
	if err != nil {
		c.Log.WithError(err).Debug("failed to bind DeleteApiKeyRequest")
		return echo.ErrBadRequest
	}

	var keyPrefix string
	if h.LifecyclePublisher != nil {
		if keys, lookupErr := h.ApiKeyService.GetByTeamID(c.Request().Context(), req.TeamID); lookupErr == nil && keys != nil {
			for _, k := range *keys {
				if k.ID == req.KeyID {
					keyPrefix = strings.TrimSuffix(strings.TrimSpace(k.Prefix), "…")
					break
				}
			}
		}
	}

	err = h.ApiKeyService.Delete(c.Request().Context(), req.TeamID, req.KeyID)
	if err != nil {
		c.Log.WithError(err).Error("failed to delete api key")
		return echo.ErrInternalServerError
	}

	if h.LifecyclePublisher != nil {
		if pubErr := h.LifecyclePublisher.PublishAPIKeyRevoked(c.Request().Context(), req.TeamID, keyPrefix); pubErr != nil {
			c.Log.WithError(pubErr).Warn("failed to publish hub.apikey.revoked lifecycle event")
		}
	}

	return c.NoContent(http.StatusOK)
}
