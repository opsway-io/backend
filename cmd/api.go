package cmd

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/opsway-io/backend/internal/apikey"
	"github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/connectors/postgres"
	"github.com/opsway-io/backend/internal/connectors/redis"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/hubcontrol"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/notification/pager"
	"github.com/opsway-io/backend/internal/platform"
	"github.com/opsway-io/backend/internal/products"
	"github.com/opsway-io/backend/internal/rest"
	"github.com/opsway-io/backend/internal/rest/controllers"
	"github.com/opsway-io/backend/internal/storage"
	"github.com/opsway-io/backend/internal/team"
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

	// Hub-owned tables only. Product tables live in each product's database;
	// legacy copies in this database are left in place, not dropped.
	db.AutoMigrate(
		entities.User{},
		entities.Team{},
		entities.APIKey{},
		entities.TeamInvitation{},
		entities.UserNotificationRule{},
		entities.TeamEntitlement{},
		entities.TeamSubscription{},
		entities.StripeWebhookEvent{},
		entities.ServiceCatalogItem{},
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

	var emailSender email.Sender
	if conf.Email.Debug {
		l.Info("Using SMTP email sender")

		emailSender = email.NewSMTPSender(conf.Email)
	} else {
		l.Info("Using Sendgrid email sender")

		emailSender = email.NewSendgridSender(conf.Email)
	}

	storageRepository := storage.NewObjectStorageRepository(ctx, conf.ObjectStorage)
	storageService := storage.NewService(storageRepository)

	authenticationService := authentication.NewService(conf.Authentication, redisClient)

	userRepository := user.NewRepository(db)
	userCache := user.NewCache(redisClient)
	userService := user.NewService(userRepository, userCache, storageService, emailSender, conf.User)

	teamRepository := team.NewRepository(db)
	teamCache := team.NewCache(redisClient)
	teamService := team.NewService(conf.Team, teamRepository, storageService, emailSender, teamCache)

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

	apiKeyRepository := apikey.NewRepository(db)
	apiKeyService := apikey.NewService(apiKeyRepository)

	productRegistry := products.NewRegistry(conf.productEndpoints(), conf.LogSearch.AgentAPIKey)

	srv, err := rest.NewServer(
		conf.REST,
		conf.OAuth,
		&conf.Authentication,
		l,
		authenticationService,
		userService,
		teamService,
		billingService,
		apiKeyService,
		emailSender,
		db,
		redisClient,
		productRegistry,
		conf.Pantomath.Enabled,
		conf.LogSearch.AgentAPIKey,
		controllers.Delivery{
			TelegramBotToken: conf.Telegram.BotToken,
			Pager:            pager.NewTwilio(conf.Twilio.AccountSID, conf.Twilio.AuthToken, conf.Twilio.FromNumber),
		},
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
