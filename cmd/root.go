package cmd

import (
	"context"
	"github.com/opsway-io/backend/internal/push"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/mcuadros/go-defaults"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/connectors/clickhouse"
	"github.com/opsway-io/backend/internal/connectors/postgres"
	"github.com/opsway-io/backend/internal/connectors/redis"
	logger_pkg "github.com/opsway-io/backend/internal/logger"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/probes/http"
	"github.com/opsway-io/backend/internal/rest"
	"github.com/opsway-io/backend/internal/rest/controllers/authentication"
	"github.com/opsway-io/backend/internal/storage"
	"github.com/opsway-io/backend/internal/team"
	"github.com/opsway-io/backend/internal/user"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	// Automatically set GOMAXPROCS to match Linux container CPU quota.
	_ "go.uber.org/automaxprocs"
)

var cfgFile string

type ReportConfig struct {
	Concurrency int `mapstructure:"concurrency" default:"5"`
}

type Config struct {
	Log            LogConfig                             `mapstructure:"log"`
	Postgres       postgres.Config                       `mapstructure:"postgres"`
	Clickhouse     clickhouse.Config                     `mapstructure:"clickhouse"`
	Redis          redis.Config                          `mapstructure:"redis"`
	REST           rest.Config                           `mapstructure:"rest"`
	Authentication auth.Config                           `mapstructure:"authentication"`
	OAuth          *authentication.OAuthConfig           `mapstructure:"oauth"`
	ObjectStorage  storage.ObjectStorageRepositoryConfig `mapstructure:"object_storage"`
	Prober         ProberConfig                          `mapstructure:"prober"`
	HTTPProbe      http.Config                           `mapstructure:"http_probe"`
	Email          email.Config                          `mapstructure:"email"`
	Team           team.Config                           `mapstructure:"team"`
	User           user.Config                           `mapstructure:"user"`
	Stripe         billing.Config                        `mapstructure:"stripe"`
	Report         ReportConfig                          `mapstructure:"report"`
	StatusPage     StatusPageConfig                      `mapstructure:"status_page"`
	Forecaster     ForecasterConfig                      `mapstructure:"forecaster"`
	Monitoring     MonitoringConfig                      `mapstructure:"monitoring"`
	LogSearch      LogSearchConfig                       `mapstructure:"log_search"`
	Pantomath      PantomathConfig                       `mapstructure:"pantomath"`
	Agents         AgentsServiceConfig                   `mapstructure:"agents"`
	Traces         TracesServiceConfig                   `mapstructure:"traces"`
	Incidents      IncidentsServiceConfig                `mapstructure:"incidents"`
	Runbooks       RunbooksServiceConfig                 `mapstructure:"runbooks"`
	Changes        ChangesServiceConfig                  `mapstructure:"changes"`
	Clusters       ClustersServiceConfig                 `mapstructure:"clusters"`
	LLM            LLMServiceConfig                      `mapstructure:"llm"`
	FinOps         FinOpsServiceConfig                   `mapstructure:"finops"`
	Security       SecurityServiceConfig                 `mapstructure:"security"`
	Agent          AgentRunnerConfig                     `mapstructure:"agent"`
	Platform       PlatformConfig                        `mapstructure:"platform"`
	Telegram       TelegramConfig                        `mapstructure:"telegram"`
	Push           push.Config                           `mapstructure:"push"`
	Twilio         TwilioConfig                          `mapstructure:"twilio"`
}

type TelegramConfig struct {
	BotToken string `mapstructure:"bot_token" default:""`
}

type TwilioConfig struct {
	AccountSID string `mapstructure:"account_sid" default:""`
	AuthToken  string `mapstructure:"auth_token" default:""`
	FromNumber string `mapstructure:"from_number" default:""`
}

type PlatformConfig struct {
	Owners []string `mapstructure:"owners"`
}

type MonitoringConfig struct {
	URL         string `mapstructure:"url" default:""`
	InternalKey string `mapstructure:"internal_key" default:""`
}

func (c MonitoringConfig) EffectiveInternalKey(fallback string) string {
	if strings.TrimSpace(c.InternalKey) != "" {
		return strings.TrimSpace(c.InternalKey)
	}
	return strings.TrimSpace(fallback)
}

type LogSearchConfig struct {
	URL         string `mapstructure:"url" default:"http://log-search.log-search.svc.cluster.local:8080"`
	PublicURL   string `mapstructure:"public_url" default:"https://logs.opsway.eu"`
	AgentAPIKey string `mapstructure:"agent_api_key" default:""`
	IngestKey   string `mapstructure:"ingest_api_key" default:""`
}

type PantomathConfig struct {
	Enabled bool   `mapstructure:"enabled" default:"true"`
	URL     string `mapstructure:"url" default:"http://pantomath.pantomath.svc.cluster.local:8000"`
}

// AgentsServiceConfig points Hub at the standalone Autonomous Agents product (opsway_agents).
// When URL is set, Hub proxies agent triggers/events, pulls usage, and federates agents.* MCP tools.
type AgentsServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// TracesServiceConfig points Hub at the standalone Distributed Tracing & APM product (opsway_traces).
type TracesServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// IncidentsServiceConfig points Hub at the standalone On-Call & Incident Response product (opsway_incidents).
type IncidentsServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// RunbooksServiceConfig points Hub at the standalone Executable Runbooks product (opsway_runbooks).
type RunbooksServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// ChangesServiceConfig points Hub at the standalone Change Intelligence product (opsway_changes).
type ChangesServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// ClustersServiceConfig points Hub at the standalone Kubernetes & Cluster Insights product (opsway_clusters).
type ClustersServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// LLMServiceConfig points Hub at the standalone AI Gateway & LLM Observability product (opsway_llm).
type LLMServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// FinOpsServiceConfig points Hub at the standalone Cloud & Kubernetes FinOps product (opsway_finops).
type FinOpsServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

// SecurityServiceConfig points Hub at the standalone Runtime-Aware Security & Posture product (opsway_security).
type SecurityServiceConfig struct {
	URL string `mapstructure:"url" default:""`
}

type AgentRunnerConfig struct {
	LLMBaseURL string `mapstructure:"llm_base_url" default:"http://localhost:11434/v1"`
	LLMAPIKey  string `mapstructure:"llm_api_key" default:""`
	LLMModel   string `mapstructure:"llm_model" default:"qwen2.5-3b-instruct"`
}

type ForecasterConfig struct {
	Enabled                 bool   `mapstructure:"enabled" default:"false"`
	URL                     string `mapstructure:"url" default:"http://forecaster-api:8000/predict"`
	AnomalyStreakThreshold  int64  `mapstructure:"anomaly_streak_threshold" default:"5"`
	AnomalyResolveThreshold int64  `mapstructure:"anomaly_resolve_threshold" default:"5"`
	AnomalyCooldownSeconds  int    `mapstructure:"anomaly_cooldown_seconds" default:"900"`
}

func (c ForecasterConfig) streakThreshold() int64 {
	if c.AnomalyStreakThreshold > 0 {
		return c.AnomalyStreakThreshold
	}
	return 5
}

func (c ForecasterConfig) resolveThreshold() int64 {
	if c.AnomalyResolveThreshold > 0 {
		return c.AnomalyResolveThreshold
	}
	return 5
}

func (c ForecasterConfig) cooldownDuration() time.Duration {
	if c.AnomalyCooldownSeconds > 0 {
		return time.Duration(c.AnomalyCooldownSeconds) * time.Second
	}
	return 15 * time.Minute
}

type StatusPageConfig struct {
	BaseURL string `mapstructure:"base_url" default:"https://status.opsway.eu"`
}

var validate = validator.New()

type LogConfig struct {
	Level  string `mapstructure:"level"`
	Format string `mapstructure:"format"`
}

//nolint:gochecknoglobals
var rootCmd = &cobra.Command{}

//nolint:gochecknoinits
func init() {
	cobra.OnInitialize(initConfig)
	rootCmd.PersistentFlags().StringVarP(&cfgFile, "config", "c", "", "config file (default is config.yaml)")
}

func Execute() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := rootCmd.ExecuteContext(ctx); err != nil {
		logrus.WithError(err).Fatal("Failed to execute root command")
	}
}

func initConfig() {
	if cfgFile != "" {
		viper.SetConfigFile(cfgFile)
	} else {
		viper.AddConfigPath(".")
		viper.SetConfigName("config")
	}

	if err := viper.ReadInConfig(); err == nil {
		logrus.Info("Using config file: ", viper.ConfigFileUsed())
	}

	viper.SetConfigName("secrets")
	if err := viper.MergeInConfig(); err == nil {
		logrus.Info("Using secret file: ", viper.ConfigFileUsed())
	}

	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	viper.AutomaticEnv()
}

func loadConfig() (*Config, error) {
	var config Config
	defaults.SetDefaults(&config)

	if err := viper.Unmarshal(&config); err != nil {
		return nil, err
	}

	if err := validate.Struct(config); err != nil {
		return nil, err
	}

	return &config, nil
}

func getLogger(config LogConfig) *logrus.Logger {
	logger := logrus.New()
	lvl, err := logrus.ParseLevel(config.Level)
	if err != nil {
		lvl = logrus.InfoLevel
		logger.WithError(err).Warnf("Failed to parse log level, setting log level to '%s'", lvl)
	}
	logger.SetLevel(lvl)
	switch config.Format {
	case "json":
		logger.SetFormatter(&logrus.JSONFormatter{})
	case "text":
		logger.SetFormatter(&logrus.TextFormatter{})
	default:
		logger.Warn("Unknown log format, setting log format to text")
		logger.SetFormatter(&logrus.TextFormatter{})
	}

	// Hook into log-search only when an ingest key is explicitly configured
	if ingestKey := strings.TrimSpace(os.Getenv("LOG_SEARCH_INGEST_API_KEY")); ingestKey != "" {
		ingestURL := strings.TrimSpace(os.Getenv("LOG_SEARCH_INGEST_URL"))
		if ingestURL == "" {
			ingestURL = "http://log-search.log-search.svc.cluster.local:8080/v1/logs"
		}
		hook := logger_pkg.NewLogSearchHook(ingestURL, ingestKey)
		logger.AddHook(hook)
	}

	return logger
}
