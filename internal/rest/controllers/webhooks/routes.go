package webhooks

import (
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest/handlers"
	"github.com/opsway-io/backend/internal/rest/middleware"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/usage"
	"github.com/sirupsen/logrus"
)

type Handlers struct {
	AuthenticationService authentication.Service
	BillingService        billing.Service
	TeamService           team.Service
	ApiKeyService         apikey.Service
	Products              *products.Registry
	HTTPClient            *http.Client
	EmailSender           email.Sender
	UsageGuard            *usage.Guard
	LifecyclePublisher    hubcontrol.LifecyclePublisher
}

func Register(
	e *echo.Group,
	logger *logrus.Entry,
	billingService billing.Service,
	teamService team.Service,
	apiKeyService apikey.Service,
	productRegistry *products.Registry,
	emailSender email.Sender,
	usageGuard ...*usage.Guard,
) *Handlers {
	var guard *usage.Guard
	if len(usageGuard) > 0 {
		guard = usageGuard[0]
	}
	h := &Handlers{
		BillingService: billingService,
		TeamService:    teamService,
		ApiKeyService:  apiKeyService,
		Products:       productRegistry,
		EmailSender:    emailSender,
		UsageGuard:     guard,
	}

	root := e.Group(
		"/webhooks",
	)

	// Stripe

	StripeGuard := middleware.StripeGuardFactory(logger)
	StripeHandler := handlers.StripeHandlerFactory(logger)

	root.POST("/stripe", StripeHandler(h.handleWebhook), StripeGuard())

	// APM Integrations
	root.POST("/datadog/:teamId", h.PostDatadogWebhook)
	root.POST("/new_relic/:teamId", h.PostNewRelicWebhook)
	root.POST("/prometheus/:teamId", h.PostPrometheusWebhook)
	root.POST("/cloudwatch/:teamId", h.PostCloudWatchWebhook)
	root.POST("/inbound/:teamId", h.PostGenericInboundWebhook)

	// Autonomous Agent & DevOps Webhooks
	root.POST("/github/:teamId", h.PostAgentWebhook("github"))
	root.POST("/sentry/:teamId", h.PostAgentWebhook("sentry"))
	root.POST("/gitops/:teamId", h.PostAgentWebhook("gitops"))
	root.POST("/flux/:teamId", h.PostAgentWebhook("flux"))
	root.POST("/grafana/:teamId", h.PostAgentWebhook("grafana"))

	return h
}
