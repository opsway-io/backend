package webhooks

import (
	"github.com/labstack/echo/v4"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/investigation"
	"github.com/opsway-io/backend/internal/notification/email"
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
	IncidentService       incident.Service
	InvestigationService  investigation.Service
	EmailSender           email.Sender
	UsageGuard            *usage.Guard
	LifecyclePublisher    hubcontrol.LifecyclePublisher
}

func Register(
	e *echo.Group,
	logger *logrus.Entry,
	billingService billing.Service,
	teamService team.Service,
	incidentService incident.Service,
	emailSender email.Sender,
	usageGuard ...*usage.Guard,
) *Handlers {
	var guard *usage.Guard
	if len(usageGuard) > 0 {
		guard = usageGuard[0]
	}
	h := &Handlers{
		BillingService:  billingService,
		TeamService:     teamService,
		IncidentService: incidentService,
		EmailSender:     emailSender,
		UsageGuard:      guard,
	}

	root := e.Group(
		"/webhooks",
	)

	// Stripe

	StripeGuard := middleware.StripeGuardFactory(logger)
	StripeHandler := handlers.StripeHandlerFactory(logger)

	root.POST("/stripe", StripeHandler(h.handleWebhook), StripeGuard())

	// Slack
	root.POST("/slack/interactive", h.PostSlackInteractive)

	// APM Integrations
	root.POST("/datadog/:teamId", h.PostDatadogWebhook)
	root.POST("/new_relic/:teamId", h.PostNewRelicWebhook)
	root.POST("/prometheus/:teamId", h.PostPrometheusWebhook)
	root.POST("/cloudwatch/:teamId", h.PostCloudWatchWebhook)
	root.POST("/inbound/:teamId", h.PostGenericInboundWebhook)

	// Autonomous Agent & DevOps Webhooks
	root.POST("/github/:teamId", h.PostGitHubWebhook)
	root.POST("/sentry/:teamId", h.PostSentryWebhook)
	root.POST("/gitops/:teamId", h.PostGitOpsWebhook)
	root.POST("/flux/:teamId", h.PostGitOpsWebhook)
	root.POST("/grafana/:teamId", h.PostGitOpsWebhook)

	return h
}
