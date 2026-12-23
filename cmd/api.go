package cmd

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/alerting"
	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/changelog"
	"github.com/opsway-io/backend/internal/check"
	"github.com/opsway-io/backend/internal/connectors/clickhouse"
	"github.com/opsway-io/backend/internal/connectors/postgres"
	"github.com/opsway-io/backend/internal/connectors/redis"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/escalation"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/heartbeats"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/k8s"
	"github.com/opsway-io/backend/internal/llm"
	"github.com/opsway-io/backend/internal/maintenance"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/opsway-io/backend/internal/monitor"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/platform"
	proberPkg "github.com/opsway-io/backend/internal/prober"
	"github.com/opsway-io/backend/internal/report"
	"github.com/opsway-io/backend/internal/rest"
	"github.com/opsway-io/backend/internal/rest/controllers"
	"github.com/opsway-io/backend/internal/statuspage"
	"github.com/opsway-io/backend/internal/storage"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/usage"
	"github.com/opsway-io/backend/internal/user"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

//nolint:gochecknoglobals
var apiCmd = &cobra.Command{
	Use: "api",
	Run: runAPI,
}

//nolint:gochecknoinits
func init() {
	rootCmd.AddCommand(apiCmd)
}

func runAPI(cmd *cobra.Command, args []string) {
	conf, err := loadConfig()
	if err != nil {
		logrus.WithError(err).Fatal("Failed to load config")
	}

	l := getLogger(conf.Log)

	l.WithFields(logrus.Fields{
		"port": conf.REST.Port,
	}).Info("Starting REST server")

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	redisClient, err := redis.NewClient(ctx, conf.Redis)
	if err != nil {
		l.WithError(err).Fatal("Failed to connect to Redis")
	}

	db, err := postgres.NewClient(ctx, conf.Postgres)
	if err != nil {
		l.WithError(err).Fatal("Failed to create Postgres client")
	}

	db.SetupJoinTable(&entities.Team{}, "Users", &entities.TeamUser{})
	db.SetupJoinTable(&entities.ChangelogEntry{}, "Authors", &entities.ChangelogEntryAuthor{})

	db.AutoMigrate(
		entities.User{},
		entities.Team{},
		entities.PushSubscription{},
		entities.Monitor{},
		entities.MonitorSettings{},
		entities.MonitorStep{},
		entities.MonitorAssertion{},
		entities.MonitorVariable{},
		entities.Heartbeat{},
		entities.AlertRule{},
		entities.AlertTrigger{},
		entities.Maintenance{},
		entities.MaintenanceSettings{},
		entities.MaintenanceComment{},
		entities.Incident{},
		entities.IncidentComment{},
		entities.IncidentOccurrence{},
		entities.Changelog{},
		entities.ChangelogEntry{},
		entities.Report{},
		entities.StatusPage{},
		entities.StatusPageGroup{},
		entities.StatusPageSubscriber{},
		entities.APIKey{},
		entities.EscalationPolicy{},
		entities.OnCallRotation{},
		entities.TeamInvitation{},
		entities.UserNotificationRule{},
		entities.EscalationJob{},
		entities.NotificationJob{},
		entities.TeamEntitlement{},
		entities.TeamSubscription{},
		entities.StripeWebhookEvent{},
		entities.ServiceCatalogItem{},
		entities.AgentConfig{},
		entities.AgentTriggerRule{},
		entities.IncidentInvestigation{},
		entities.InvestigationStep{},
		entities.RemediationAction{},
		entities.UsageDailyCounter{},
		entities.QuotaNotificationState{},
		entities.PantomathProductLifecycle{},
		entities.ProductFeatureFlag{},
		entities.TeamDataPlane{},
		entities.WorkspaceAuditLog{},
	)

	platformBootSvc := platform.NewService(db, l.WithField("module", "platform"))
	if err := platformBootSvc.EnsureDefaults(ctx); err != nil {
		l.WithError(err).Warn("Failed to ensure default product feature flags")
	}
	if err := platformBootSvc.BootstrapOwners(ctx, conf.Platform.Owners); err != nil {
		l.WithError(err).Warn("Failed to bootstrap platform owners from config")
	}

	// Allow standalone (non-monitoring) agent investigations (e.g. Log-Search spikes, Pantomath deploys, Webhooks)
	db.Exec(`ALTER TABLE incident_investigations ALTER COLUMN incident_id DROP NOT NULL`)
	db.Exec(`ALTER TABLE remediation_actions ALTER COLUMN incident_id DROP NOT NULL`)

	// --- DATA MIGRATION ---
	// Migrate existing single-step config into monitor_steps
	err = db.Exec(`
		INSERT INTO monitor_steps (monitor_id, order_index, name, method, url, headers, body_type, body_content, updated_at)
		SELECT 
			monitor_id, 0, 'Step 1', method, url, headers, body_type, body_content, updated_at
		FROM monitor_settings
		WHERE method IS NOT NULL AND NOT EXISTS (SELECT 1 FROM monitor_steps WHERE monitor_steps.monitor_id = monitor_settings.monitor_id AND order_index = 0)
	`).Error
	if err != nil && !strings.Contains(err.Error(), "does not exist") {
		l.WithError(err).Fatal("Failed to migrate monitor settings to monitor steps")
	}

	err = db.Exec(`
		INSERT INTO monitor_steps (monitor_id, order_index, name, method, url, headers, body_type, body_content, updated_at)
		SELECT 
			monitor_id, 1, 'Teardown', teardown_method, teardown_url, '[]', teardown_body_type, teardown_body_content, updated_at
		FROM monitor_settings
		WHERE teardown_enabled = true AND NOT EXISTS (SELECT 1 FROM monitor_steps WHERE monitor_steps.monitor_id = monitor_settings.monitor_id AND order_index = 1)
	`).Error
	if err != nil && !strings.Contains(err.Error(), "does not exist") {
		l.WithError(err).Fatal("Failed to migrate teardown settings to monitor steps")
	}

	err = db.Exec(`
		UPDATE monitor_assertions SET monitor_step_id = (
			SELECT id FROM monitor_steps WHERE monitor_steps.monitor_id = monitor_assertions.monitor_id AND order_index = 0 LIMIT 1
		) WHERE (monitor_step_id IS NULL OR monitor_step_id = 0) AND monitor_id IS NOT NULL
	`).Error
	if err != nil {
		l.WithError(err).Fatal("Failed to migrate monitor assertions")
	}

	err = db.Exec(`
		UPDATE monitor_variables SET monitor_step_id = (
			SELECT id FROM monitor_steps WHERE monitor_steps.monitor_id = monitor_variables.monitor_id AND order_index = 0 LIMIT 1
		) WHERE (monitor_step_id IS NULL OR monitor_step_id = 0) AND monitor_id IS NOT NULL
	`).Error
	if err != nil {
		l.WithError(err).Fatal("Failed to migrate monitor variables")
	}

	db.Exec(`ALTER TABLE monitor_assertions ALTER COLUMN monitor_step_id SET NOT NULL`)
	db.Exec(`ALTER TABLE monitor_variables ALTER COLUMN monitor_step_id SET NOT NULL`)

	db.Exec(`
		UPDATE monitor_assertions SET monitor_id = (
			SELECT monitor_id FROM monitor_steps WHERE monitor_steps.id = monitor_assertions.monitor_step_id LIMIT 1
		) WHERE (monitor_id IS NULL OR monitor_id = 0) AND monitor_step_id IS NOT NULL AND monitor_step_id != 0
	`)
	db.Exec(`
		UPDATE monitor_variables SET monitor_id = (
			SELECT monitor_id FROM monitor_steps WHERE monitor_steps.id = monitor_variables.monitor_step_id LIMIT 1
		) WHERE (monitor_id IS NULL OR monitor_id = 0) AND monitor_step_id IS NOT NULL AND monitor_step_id != 0
	`)

	err = db.Exec(`
		UPDATE monitor_settings
		SET frequency = frequency / 1000000000
		WHERE frequency >= 1000000000
	`).Error
	if err != nil && !strings.Contains(err.Error(), "does not exist") {
		l.WithError(err).Warn("Failed to migrate legacy monitor frequencies")
	}
	// ----------------------

	ch_db, err := clickhouse.NewClient(ctx, conf.Clickhouse)
	if err != nil {
		l.WithError(err).Fatal("Failed to create clickhouse")
	}

	ch_db.AutoMigrate(
		check.Check{},
	)

	var emailSender email.Sender
	if conf.Email.Debug {
		l.Info("Using SMTP email sender")

		emailSender = email.NewSMTPSender(conf.Email)
	} else {
		l.Info("Using Sendgrid email sender")

		emailSender = email.NewSendgridSender(conf.Email)
	}

	eventService, err := event.NewService(redisClient, "")
	if err != nil {
		l.WithError(err).Fatal("Failed to create event service")
	}

	storageRepository := storage.NewObjectStorageRepository(ctx, conf.ObjectStorage)
	storageService := storage.NewService(storageRepository)

	authenticationService := authentication.NewService(conf.Authentication, redisClient)

	userRepository := user.NewRepository(db)
	userCache := user.NewCache(redisClient)
	userService := user.NewService(userRepository, userCache, storageService, emailSender, eventService, conf.User)

	teamRepository := team.NewRepository(db)
	teamCache := team.NewCache(redisClient)
	teamService := team.NewService(conf.Team, teamRepository, storageService, emailSender, teamCache)

	monitorService := monitor.NewService(db, redisClient)

	httpResultService := check.NewService(ch_db)

	alertingRepository := alerting.NewRepository(db)
	alertingService := alerting.NewService(alertingRepository)

	heartbeatsRepository := heartbeats.NewRepository(db)
	heartbeatsService := heartbeats.NewService(heartbeatsRepository)

	maintenanceRepository := maintenance.NewRepository(db)
	maintenanceService := maintenance.NewService(maintenanceRepository, eventService)

	k8sService := k8s.NewService(l)

	statuspageRepository := statuspage.NewRepository(db)
	statuspageService := statuspage.NewService(statuspageRepository, k8sService)

	billingService := billing.NewService(conf.Stripe, db)

	// Normalize legacy "TEAM" payment plan rows to canonical "PRO"
	_ = db.Model(&entities.Team{}).Where("payment_plan = ?", entities.PaymentPlanTeam).Update("payment_plan", entities.PaymentPlanPro).Error

	// Periodically reset expired monthly usage counters across all products and tiers (leader-locked across replicas)
	go func() {
		runReset := func() {
			if hubcontrol.TryAcquireIntervalLock(ctx, redisClient, "hub:lock:reset_free_usage", 55*time.Minute) {
				_ = billingService.ResetExpiredFreeUsage(ctx)
			}
		}
		runReset()
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runReset()
			}
		}
	}()

	// Periodically enforce per-team retention policies on ClickHouse checks & Postgres investigations
	usage.StartRetentionReaperWithLock(ctx, db, ch_db, redisClient, l.WithField("component", "retention_reaper"), time.Hour)

	changelogService := changelog.NewService(db)

	incidentRepository := incident.NewRepository(db)
	incidentService := incident.NewService(incidentRepository, eventService)

	reportRepository := report.NewRepository(db)
	reportsService := report.NewService(reportRepository)

	apiKeyRepository := apikey.NewRepository(db)
	apiKeyService := apikey.NewService(apiKeyRepository)

	escalationRepo := escalation.NewRepository(db)
	escalationService := escalation.NewService(escalationRepo)

	fallbackLocations := []proberPkg.LocationInfo{}
	if len(conf.Prober.AvailableLocations) > 0 {
		for _, loc := range conf.Prober.AvailableLocations {
			fallbackLocations = append(fallbackLocations, proberPkg.LocationInfo{
				ID:          loc,
				Name:        loc,
				CountryCode: proberPkg.ExtractCountryCode(loc),
				Status:      "online",
			})
		}
	} else if conf.Prober.Location != "" {
		fallbackLocations = []proberPkg.LocationInfo{
			{
				ID:          conf.Prober.Location,
				Name:        conf.Prober.Name,
				CountryCode: conf.Prober.CountryCode,
				Status:      "online",
			},
		}
	} else {
		fallbackLocations = []proberPkg.LocationInfo{
			{
				ID:          "opsway-dk",
				Name:        "Denmark (opsway-dk)",
				CountryCode: "dk",
				Status:      "online",
			},
		}
	}

	proberService := proberPkg.NewService(redisClient, fallbackLocations)

	agentLLMClient := llm.NewClient(conf.Agent.LLMBaseURL, conf.Agent.LLMAPIKey, conf.Agent.LLMModel)
	mcpGatewayCfg := mcp.GatewayConfig{
		MonitoringURL:      conf.Monitoring.URL,
		MonitoringAPIKey:   conf.Monitoring.EffectiveInternalKey(conf.LogSearch.AgentAPIKey),
		LogSearchURL:       conf.LogSearch.URL,
		LogSearchPublicURL: conf.LogSearch.PublicURL,
		LogSearchAgentKey:  conf.LogSearch.AgentAPIKey,
		PantomathURL:       conf.Pantomath.URL,
		PantomathEnabled:   conf.Pantomath.Enabled,
		AgentsURL:          conf.Agents.URL,
		TracesURL:          conf.Traces.URL,
		IncidentsURL:       conf.Incidents.URL,
		RunbooksURL:        conf.Runbooks.URL,
		ChangesURL:         conf.Changes.URL,
		ClustersURL:        conf.Clusters.URL,
		LLMURL:             conf.LLM.URL,
		FinOpsURL:          conf.FinOps.URL,
		SecurityURL:        conf.Security.URL,
	}

	srv, err := rest.NewServer(
		conf.REST,
		conf.OAuth,
		&conf.Authentication,
		l,
		authenticationService,
		userService,
		teamService,
		alertingService,
		monitorService,
		httpResultService,
		billingService,
		changelogService,
		heartbeatsService,
		incidentService,
		maintenanceService,
		reportsService,
		statuspageService,
		escalationService,
		eventService,
		apiKeyService,
		emailSender,
		proberService,
		db,
		ch_db,
		redisClient,
		conf.StatusPage.BaseURL,
		agentLLMClient,
		mcpGatewayCfg,
		controllers.Options{Push: conf.Push},
	)
	if err != nil {
		l.WithError(err).Fatal("Failed to create REST server")
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Start()
	}()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			l.WithError(err).Fatal("Failed to start REST server")
		}
	case <-ctx.Done():
		l.Info("Received shutdown signal; draining in-flight requests and BYOC tunnels")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			l.WithError(err).Warn("Graceful REST shutdown did not complete cleanly")
		}
	}
}
