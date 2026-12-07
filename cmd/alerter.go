package cmd

import (
	"context"

	"github.com/opsway-io/backend/internal/alerting"
	"github.com/opsway-io/backend/internal/check"
	"github.com/opsway-io/backend/internal/connectors/clickhouse"
	"github.com/opsway-io/backend/internal/connectors/postgres"
	connectorRedis "github.com/opsway-io/backend/internal/connectors/redis"
	"github.com/opsway-io/backend/internal/escalation"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/heartbeats"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/investigation"
	"github.com/opsway-io/backend/internal/llm"
	"github.com/opsway-io/backend/internal/mcp"
	"github.com/opsway-io/backend/internal/monitor"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/statuspage"
	"github.com/opsway-io/backend/internal/storage"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

//nolint:gochecknoglobals
var alerterCmd = &cobra.Command{
	Use: "alerter",
	Run: runAlerter,
}

//nolint:gochecknoinits
func init() {
	rootCmd.AddCommand(alerterCmd)
}

func runAlerter(cmd *cobra.Command, args []string) {
	ctx := cmd.Context()

	conf, err := loadConfig()
	if err != nil {
		logrus.WithError(err).Fatal("Failed to load config")
	}

	l := getLogger(conf.Log)

	l.WithFields(logrus.Fields{
		"host": conf.Redis.Host,
		"port": conf.Redis.Port,
		"db":   conf.Redis.DB,
	}).Info("Connecting to redis")

	redisClient, err := connectorRedis.NewClient(ctx, conf.Redis)
	if err != nil {
		l.WithError(err).Fatal("failed to connect to redis")
	}

	healthSrv := startWorkerHealthServer(ctx, l, func(checkCtx context.Context) error {
		return redisClient.Ping(checkCtx).Err()
	})

	db, err := postgres.NewClient(ctx, conf.Postgres)
	if err != nil {
		l.WithError(err).Fatal("Failed to create Postgres client")
	}

	ch_db, err := clickhouse.NewClient(ctx, conf.Clickhouse)
	if err != nil {
		l.WithError(err).Fatal("Failed to create clickhouse")
	}

	checkService := check.NewService(ch_db)

	heartbeatsRepo := heartbeats.NewRepository(db)
	heartbeatsService := heartbeats.NewService(heartbeatsRepo)

	eventService, err := event.NewService(redisClient, "alerter")
	if err != nil {
		l.WithError(err).Fatal("Failed to create event service")
	}

	eventServiceRCA, err := event.NewService(redisClient, "alerter_rca")
	if err != nil {
		l.WithError(err).Fatal("Failed to create event service for rca")
	}

	var emailSender email.Sender
	if conf.Email.Debug {
		l.Info("Using SMTP email sender")
		emailSender = email.NewSMTPSender(conf.Email)
	} else {
		l.Info("Using Sendgrid email sender")
		emailSender = email.NewSendgridSender(conf.Email)
	}

	alertingRepository := alerting.NewRepository(db)
	alertingService := alerting.NewService(alertingRepository)

	storageRepository := storage.NewObjectStorageRepository(ctx, conf.ObjectStorage)
	storageService := storage.NewService(storageRepository)

	teamRepository := team.NewRepository(db)
	teamCache := team.NewCache(redisClient)
	teamService := team.NewService(conf.Team, teamRepository, storageService, emailSender, teamCache)

	userRepository := user.NewRepository(db)
	userCache := user.NewCache(redisClient)
	userService := user.NewService(userRepository, userCache, storageService, emailSender, eventService, conf.User)

	monitorService := monitor.NewService(db, redisClient)

	statuspageRepo := statuspage.NewRepository(db)
	statuspageService := statuspage.NewService(statuspageRepo, nil) // nil k8sService is fine since alerting worker doesn't modify ingresses

	workerConfig := alerting.WorkerConfig{
		ApplicationURL:    conf.Team.ApplicationURL,
		StatusPageBaseURL: conf.StatusPage.BaseURL,
	}

	escalationRepo := escalation.NewRepository(db)
	escalationSvc := escalation.NewService(escalationRepo)

	incidentRepo := incident.NewRepository(db)
	incidentSvc := incident.NewService(incidentRepo, eventService)

	worker := alerting.NewWorker(
		workerConfig,
		eventService,
		alertingService,
		teamService,
		userService,
		monitorService,
		statuspageService,
		emailSender,
		escalationSvc,
		incidentSvc,
		l.WithField("module", "alerter"),
	)

	llmClient := llm.NewClient(conf.Agent.LLMBaseURL, conf.Agent.LLMAPIKey, conf.Agent.LLMModel)
	mcpGateway := mcp.NewGateway(
		mcp.GatewayConfig{
			LogSearchURL:       conf.LogSearch.URL,
			LogSearchPublicURL: conf.LogSearch.PublicURL,
			LogSearchAgentKey:  conf.LogSearch.AgentAPIKey,
			PantomathURL:       conf.Pantomath.URL,
			PantomathEnabled:   conf.Pantomath.Enabled,
		},
		db,
		monitorService,
		checkService,
		incidentSvc,
		l.WithField("module", "mcp_gateway"),
	)
	investigationSvc := investigation.NewService(
		db,
		mcpGateway,
		incidentSvc,
		monitorService,
		llmClient,
		conf.LogSearch.PublicURL,
		l.WithField("module", "investigation"),
	)
	investigationSvc.SetEventService(eventService)
	worker.SetInvestigationService(investigationSvc)
	worker.SetRedisClient(redisClient)

	rcaWorker := incident.NewRCAWorker(
		eventServiceRCA,
		incidentSvc,
		monitorService,
		checkService,
		heartbeatsService.GetByIDAndTeamID,
		llmClient,
		l.WithField("module", "rca_worker"),
		func(ctx context.Context, teamID uint, incidentID uint) error {
			_, err := investigationSvc.TriggerInvestigation(ctx, investigation.TriggerRequest{
				TeamID:        teamID,
				IncidentID:    incidentID,
				TriggerSource: "AUTOMATIC",
			})
			return err
		},
	)

	go func() {
		if err := rcaWorker.Start(ctx); err != nil {
			l.WithError(err).Error("failed to start rca worker")
		}
	}()

	healthSrv.SetReady(true)
	l.Info("Alerter daemon is listening for incidents...")
	if err := worker.Start(ctx); err != nil {
		healthSrv.SetReady(false)
		l.WithError(err).Fatal("Alerter worker exited with error")
	}
	healthSrv.SetReady(false)
}
