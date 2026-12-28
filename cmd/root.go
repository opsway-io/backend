package cmd

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/go-playground/validator/v10"
	"github.com/mcuadros/go-defaults"
	auth "github.com/opsway-io/backend/internal/authentication"
	"github.com/opsway-io/backend/internal/billing"
	"github.com/opsway-io/backend/internal/connectors/postgres"
	"github.com/opsway-io/backend/internal/connectors/redis"
	logger_pkg "github.com/opsway-io/backend/internal/logger"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/products"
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

type Config struct {
	Log            LogConfig                             `mapstructure:"log"`
	Postgres       postgres.Config                       `mapstructure:"postgres"`
	Redis          redis.Config                          `mapstructure:"redis"`
	REST           rest.Config                           `mapstructure:"rest"`
	Authentication auth.Config                           `mapstructure:"authentication"`
	OAuth          *authentication.OAuthConfig           `mapstructure:"oauth"`
	ObjectStorage  storage.ObjectStorageRepositoryConfig `mapstructure:"object_storage"`
	Email          email.Config                          `mapstructure:"email"`
	Team           team.Config                           `mapstructure:"team"`
	User           user.Config                           `mapstructure:"user"`
	Stripe         billing.Config                        `mapstructure:"stripe"`
	Platform       PlatformConfig                        `mapstructure:"platform"`
	Telegram       TelegramConfig                        `mapstructure:"telegram"`
	Twilio         TwilioConfig                          `mapstructure:"twilio"`

	// Product services, keyed by the config section names used in
	// config.yaml. Each may set its own internal_key; products without one
	// fall back to log_search.agent_api_key, the legacy shared key.
	Monitoring ProductServiceConfig `mapstructure:"monitoring"`
	LogSearch  LogSearchConfig      `mapstructure:"log_search"`
	Pantomath  PantomathConfig      `mapstructure:"pantomath"`
	Agents     ProductServiceConfig `mapstructure:"agents"`
	Traces     ProductServiceConfig `mapstructure:"traces"`
	Incidents  ProductServiceConfig `mapstructure:"incidents"`
	Runbooks   ProductServiceConfig `mapstructure:"runbooks"`
	Changes    ProductServiceConfig `mapstructure:"changes"`
	Clusters   ProductServiceConfig `mapstructure:"clusters"`
	LLM        ProductServiceConfig `mapstructure:"llm"`
	FinOps     ProductServiceConfig `mapstructure:"finops"`
	Security   ProductServiceConfig `mapstructure:"security"`
	BaaS       ProductServiceConfig `mapstructure:"baas"`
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

// ProductServiceConfig points Hub at a product API inside the cluster.
type ProductServiceConfig struct {
	URL string `mapstructure:"url" default:""`
	// InternalKey is the product's OPSWAY_HUB_INTERNAL_KEY.
	InternalKey string `mapstructure:"internal_key" default:""`
}

type LogSearchConfig struct {
	URL         string `mapstructure:"url" default:"http://log-search.log-search.svc.cluster.local:8080"`
	PublicURL   string `mapstructure:"public_url" default:"https://logs.opsway.eu"`
	InternalKey string `mapstructure:"internal_key" default:""`
	// AgentAPIKey is the legacy key shared by every product.
	AgentAPIKey string `mapstructure:"agent_api_key" default:""`
	IngestKey   string `mapstructure:"ingest_api_key" default:""`
}

type PantomathConfig struct {
	Enabled     bool   `mapstructure:"enabled" default:"true"`
	URL         string `mapstructure:"url" default:"http://pantomath.pantomath.svc.cluster.local:8000"`
	InternalKey string `mapstructure:"internal_key" default:""`
}

// productEndpoints maps catalog slugs to their configured endpoints.
func (c *Config) productEndpoints() map[string]products.Endpoint {
	ep := func(url, key string) products.Endpoint { return products.Endpoint{URL: url, InternalKey: key} }
	return map[string]products.Endpoint{
		"monitoring":    ep(c.Monitoring.URL, c.Monitoring.InternalKey),
		"log_search":    ep(c.LogSearch.URL, c.LogSearch.InternalKey),
		"pantomath":     ep(c.Pantomath.URL, c.Pantomath.InternalKey),
		"managed_agent": ep(c.Agents.URL, c.Agents.InternalKey),
		"traces":        ep(c.Traces.URL, c.Traces.InternalKey),
		"incidents":     ep(c.Incidents.URL, c.Incidents.InternalKey),
		"runbooks":      ep(c.Runbooks.URL, c.Runbooks.InternalKey),
		"changes":       ep(c.Changes.URL, c.Changes.InternalKey),
		"clusters":      ep(c.Clusters.URL, c.Clusters.InternalKey),
		"llm":           ep(c.LLM.URL, c.LLM.InternalKey),
		"finops":        ep(c.FinOps.URL, c.FinOps.InternalKey),
		"security":      ep(c.Security.URL, c.Security.InternalKey),
		"baas":          ep(c.BaaS.URL, c.BaaS.InternalKey),
	}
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
