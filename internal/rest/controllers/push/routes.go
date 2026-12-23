package push

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v4"
	pushsvc "github.com/opsway-io/backend/internal/push"
	"github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/sirupsen/logrus"
)

type Handlers struct {
	PushService pushsvc.Service
}

// Register mounts browser push subscription management. The VAPID public key
// is public; subscribing requires a session.
func Register(root, authRoot *echo.Group, logger *logrus.Entry, pushService pushsvc.Service) {
	h := &Handlers{PushService: pushService}
	AuthHandler := handlers.AuthenticatedHandlerFactory(logger)

	root.GET("/push/public-key", h.GetPublicKey)
	authRoot.POST("/push/subscriptions", AuthHandler(h.PostSubscription))
	authRoot.DELETE("/push/subscriptions", AuthHandler(h.DeleteSubscription))
}

func (h *Handlers) GetPublicKey(c echo.Context) error {
	key := h.PushService.PublicKey()
	if key == "" {
		return echo.NewHTTPError(http.StatusNotFound, "push notifications are not configured")
	}
	return c.JSON(http.StatusOK, map[string]string{"publicKey": key})
}

func (h *Handlers) PostSubscription(c handlers.AuthenticatedContext) error {
	var sub pushsvc.Subscription
	if err := c.Bind(&sub); err != nil {
		return echo.ErrBadRequest
	}
	err := h.PushService.Subscribe(c.Request().Context(), c.UserID, sub, c.Request().UserAgent())
	if errors.Is(err, pushsvc.ErrInvalidSubscription) {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid push subscription")
	}
	if err != nil {
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusCreated)
}

func (h *Handlers) DeleteSubscription(c handlers.AuthenticatedContext) error {
	var body struct {
		Endpoint string `json:"endpoint"`
	}
	if err := c.Bind(&body); err != nil || body.Endpoint == "" {
		return echo.ErrBadRequest
	}
	if err := h.PushService.Unsubscribe(c.Request().Context(), c.UserID, body.Endpoint); err != nil {
		return echo.ErrInternalServerError
	}
	return c.NoContent(http.StatusNoContent)
}
