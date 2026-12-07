package cmd

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	connectorPostgres "github.com/opsway-io/backend/internal/connectors/postgres"
	connectorRedis "github.com/opsway-io/backend/internal/connectors/redis"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/event/events"
	"github.com/opsway-io/backend/internal/monitor"
	proberPkg "github.com/opsway-io/backend/internal/prober"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

type SchedulerConfig struct {
	AvailableLocations []string `mapstructure:"available_locations"`
}

//nolint:gochecknoglobals
var schedulerCmd = &cobra.Command{
	Use: "scheduler",
	Run: runScheduler,
}

//nolint:gochecknoinits
func init() {
	rootCmd.AddCommand(schedulerCmd)
}

func runScheduler(cmd *cobra.Command, args []string) {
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

	schedule := monitor.NewSchedule(redisClient)

	eventService, err := event.NewService(redisClient, "")
	if err != nil {
		l.WithError(err).Fatal("Failed to create event service")
	}

	// Connect to postgres to sync active monitors on startup
	db, err := connectorPostgres.NewClient(ctx, conf.Postgres)
	if err != nil {
		l.WithError(err).Fatal("failed to connect to postgres")
	}

	hostname, _ := os.Hostname()
	instanceID := fmt.Sprintf("%s-%d", hostname, time.Now().UnixNano())

	syncActiveMonitors := func() {
		// Acquire a short distributed lock so multiple scheduler replicas never race
		// monitor syncs against Redis/Boomerang.
		acquired, err := redisClient.SetNX(ctx, "scheduler:sync:lock", instanceID, 60*time.Second).Result()
		if err != nil {
			l.WithError(err).Warn("failed to acquire scheduler sync lock")
			return
		}
		if !acquired {
			l.Debug("another scheduler replica is syncing active monitors; skipping")
			return
		}
		defer func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if val, err := redisClient.Get(unlockCtx, "scheduler:sync:lock").Result(); err == nil && val == instanceID {
				_ = redisClient.Del(unlockCtx, "scheduler:sync:lock").Err()
			}
		}()

		var monitors []entities.Monitor
		if err := db.WithContext(ctx).
			Preload("Settings").
			Preload("Steps").
			Preload("Steps.Assertions").
			Preload("Steps.Variables").
			Where("state = ?", entities.MonitorStateActive).
			Find(&monitors).Error; err != nil {
			l.WithError(err).Error("failed to query active monitors for schedule")
			return
		}

		l.Infof("Syncing %d active monitors to schedule", len(monitors))
		for _, m := range monitors {
			if len(m.Steps) == 0 {
				continue
			}
			mCopy := m
			if len(mCopy.Settings.Locations) == 0 {
				mCopy.Settings.Locations = []string{monitor.DefaultLocation}
				if mCopy.Settings.ID != 0 {
					_ = db.WithContext(ctx).Model(&mCopy.Settings).Update("locations", mCopy.Settings.Locations).Error
				}
			}
			// Upsert directly without calling Remove first so a mid-sync crash never
			// leaves a monitor unscheduled.
			if err := schedule.Add(ctx, &mCopy); err != nil {
				l.WithError(err).Errorf("failed to add monitor %d to schedule", m.ID)
			}
		}
	}

	// Initial startup sync
	syncActiveMonitors()

	// Periodic sync every 5 minutes in background to recover if Redis restarts
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				syncActiveMonitors()
			}
		}
	}()

	proberService := proberPkg.NewService(redisClient, nil)

	runningLocations := make(map[string]bool)
	var mu sync.Mutex

	startLocationWorker := func(loc string) {
		mu.Lock()
		if runningLocations[loc] {
			mu.Unlock()
			return
		}
		runningLocations[loc] = true
		mu.Unlock()

		l.Infof("Starting scheduler worker for location: %s", loc)
		go func(loc string) {
			for {
				if err := ctx.Err(); err != nil {
					return
				}

				if err := schedule.On(ctx, loc, func(ctx context.Context, m *entities.Monitor) {
					targetLoc := resolveTargetLocation(ctx, proberService, loc, conf.Prober.Location)

					l.WithFields(logrus.Fields{
						"monitor_id": m.ID,
						"location":   targetLoc,
					}).Debug("Scheduling probe")

					var pubErr error
					backoffs := []time.Duration{150 * time.Millisecond, 400 * time.Millisecond}
					for attempt := 0; attempt <= len(backoffs); attempt++ {
						if pubErr = eventService.Publish(events.ProberTask{
							Monitor:  m,
							Location: targetLoc,
						}); pubErr == nil {
							break
						}
						if attempt < len(backoffs) {
							time.Sleep(backoffs[attempt])
						}
					}
					if pubErr != nil {
						l.WithError(pubErr).WithFields(logrus.Fields{
							"monitor_id": m.ID,
							"location":   targetLoc,
						}).Error("failed to publish prober task after retries")
					}
				}); err != nil {
					l.WithError(err).Errorf("schedule for location %s exited with error, retrying in 2 seconds...", loc)
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
					}
				}
			}
		}(loc)
	}

	// Initial locations from config or fallbacks
	initialLocations := []string{monitor.DefaultLocation, monitor.LegacyLocation}
	if conf.Prober.Location != "" {
		initialLocations = append(initialLocations, conf.Prober.Location)
	}
	initialLocations = append(initialLocations, conf.Prober.AvailableLocations...)

	for _, loc := range initialLocations {
		startLocationWorker(loc)
	}

	// Periodically discover active probers and start workers dynamically
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				activeLocs, err := proberService.GetActiveLocations(ctx)
				if err != nil {
					continue
				}
				for _, loc := range activeLocs {
					startLocationWorker(loc.ID)
				}
			}
		}
	}()

	healthSrv.SetReady(true)
	l.Info("Scheduler running. Waiting for tasks...")
	<-ctx.Done()
	healthSrv.SetReady(false)
	l.Info("Shutting down scheduler...")
}

func resolveTargetLocation(ctx context.Context, proberService proberPkg.Service, loc string, configuredLoc string) string {
	if proberService != nil {
		if activeLocs, err := proberService.GetActiveLocations(ctx); err == nil && len(activeLocs) > 0 {
			for _, active := range activeLocs {
				if active.ID == loc {
					return loc
				}
			}
			if loc == monitor.LegacyLocation || loc == monitor.DefaultLocation {
				return activeLocs[0].ID
			}
		}
	}

	if loc == monitor.LegacyLocation {
		if configuredLoc != "" && configuredLoc != monitor.LegacyLocation {
			return configuredLoc
		}
		return monitor.DefaultLocation
	}

	return loc
}

