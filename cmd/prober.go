package cmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	xhttp "net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yalp/jsonpath"

	"github.com/opsway-io/backend/internal/check"
	"github.com/opsway-io/backend/internal/connectors/clickhouse"
	"github.com/opsway-io/backend/internal/connectors/postgres"
	connectorRedis "github.com/opsway-io/backend/internal/connectors/redis"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/event"
	"github.com/opsway-io/backend/internal/event/events"
	"github.com/opsway-io/backend/internal/incident"
	"github.com/opsway-io/backend/internal/probes/browser"
	"github.com/opsway-io/backend/internal/probes/dns"
	"github.com/opsway-io/backend/internal/probes/http"
	"github.com/opsway-io/backend/internal/probes/http/asserter"
	"github.com/opsway-io/backend/internal/probes/icmp"
	probeMysql "github.com/opsway-io/backend/internal/probes/mysql"
	probePostgres "github.com/opsway-io/backend/internal/probes/postgres"
	probeRedis "github.com/opsway-io/backend/internal/probes/redis"
	"github.com/opsway-io/backend/internal/probes/tcp"
	proberPkg "github.com/opsway-io/backend/internal/prober"
	"github.com/opsway-io/backend/internal/probes/udp"
	"github.com/opsway-io/backend/internal/probes/websocket"
	"github.com/redis/go-redis/v9"
	"github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/spf13/cobra"
)

type ProberConfig struct {
	Concurrency        int      `mapstructure:"concurrency" default:"25"`
	Location           string   `mapstructure:"location" default:"opsway-dk"`
	Name               string   `mapstructure:"name" default:"Denmark (opsway-dk)"`
	CountryCode        string   `mapstructure:"country_code" default:"dk"`
	AvailableLocations []string `mapstructure:"available_locations"`
}

//nolint:gochecknoglobals
var proberCmd = &cobra.Command{
	Use: "prober",
	Run: runProber,
}

var asserterInst = asserter.New()

//nolint:gochecknoinits
func init() {
	rootCmd.AddCommand(proberCmd)
}

func runProber(cmd *cobra.Command, args []string) {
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

	ch, err := clickhouse.NewClient(ctx, conf.Clickhouse)
	if err != nil {
		l.WithError(err).Fatal("Failed to create clickhouse")
	}

	httpResultService := check.NewService(ch)

	db, err := postgres.NewClient(ctx, conf.Postgres)
	if err != nil {
		l.WithError(err).Fatal("Failed to create Postgres client")
	}

	eventService, err := event.NewService(redisClient, "prober")
	if err != nil {
		l.WithError(err).Fatal("Failed to create event service")
	}

	incidentRepository := incident.NewRepository(db)
	incidentService := incident.NewService(incidentRepository, eventService)

	httpProber := http.NewService(conf.HTTPProbe)
	tcpProber := tcp.NewService()
	icmpProber := icmp.NewService()
	dnsProber := dns.NewService()
	postgresProber := probePostgres.NewService()
	mysqlProber := probeMysql.NewService()
	redisProber := probeRedis.NewService()
	browserProber := browser.NewService()
	websocketProber := websocket.NewService()
	udpProber := udp.NewService()

	proberService := proberPkg.NewService(redisClient, nil)
	locInfo := proberPkg.LocationInfo{
		ID:          conf.Prober.Location,
		Name:        conf.Prober.Name,
		CountryCode: conf.Prober.CountryCode,
		Status:      "online",
	}
	if locInfo.Name == "" {
		locInfo.Name = locInfo.ID
	}
	if locInfo.CountryCode == "" {
		locInfo.CountryCode = proberPkg.ExtractCountryCode(locInfo.ID)
	}

	if err := proberService.RegisterHeartbeat(ctx, locInfo); err != nil {
		l.WithError(err).Warn("Failed to register initial prober heartbeat")
	} else {
		l.WithFields(logrus.Fields{
			"location": locInfo.ID,
			"name":     locInfo.Name,
		}).Info("Registered prober location heartbeat")
	}

	// Keep the regional heartbeat alive while this prober is running.
	// Do NOT unregister on pod shutdown: when multiple prober replicas serve the
	// same location, unregistering on one pod's rolling restart would falsely mark
	// the entire region offline. TTL expiration handles true all-pod loss.
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := proberService.RegisterHeartbeat(ctx, locInfo); err != nil {
					l.WithError(err).Warn("Failed to send prober heartbeat")
				}
			}
		}
	}()

	workerCount := conf.Prober.Concurrency
	if workerCount < 1 {
		workerCount = 1
	}
	if workerCount > 25 {
		workerCount = 25
	}

	topic := fmt.Sprintf("prober.tasks.%s", conf.Prober.Location)
	l.WithFields(logrus.Fields{
		"topic":       topic,
		"concurrency": workerCount,
	}).Info("Starting concurrent at-least-once prober consumers...")

	var wg sync.WaitGroup
	for w := 0; w < workerCount; w++ {
		workerEventSvc, err := event.NewService(redisClient, "prober")
		if err != nil {
			l.WithError(err).Fatalf("Failed to create event service for prober worker %d", w)
		}

		wg.Add(1)
		go func(workerID int, svc event.Service) {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}

				subscriber, err := svc.Subscribe(ctx, topic)
				if err != nil {
					l.WithError(err).WithField("worker", workerID).Error("failed to subscribe to prober tasks, retrying in 2 seconds...")
					select {
					case <-ctx.Done():
						return
					case <-time.After(2 * time.Second):
						continue
					}
				}

				channelClosed := false
				for !channelClosed {
					select {
					case <-ctx.Done():
						return
					case msg, ok := <-subscriber:
						if !ok {
							l.WithField("worker", workerID).Warn("prober subscriber channel closed, re-subscribing in 2 seconds...")
							channelClosed = true
							select {
							case <-ctx.Done():
								return
							case <-time.After(2 * time.Second):
							}
							break
						}
						if msg == nil {
							continue
						}

						var task events.ProberTask
						if err := json.Unmarshal(msg.Payload, &task); err != nil {
							l.WithError(err).Error("failed to unmarshal prober task; acknowledging poison message")
							msg.Ack()
							continue
						}

						// Use a drain-safe context so SIGTERM stops accepting new messages
						// while allowing in-flight probes and ClickHouse writes to finish cleanly.
						taskCtx, taskCancel := context.WithTimeout(context.Background(), 45*time.Second)
						taskErr := handleTask(taskCtx, l, httpProber, tcpProber, icmpProber, dnsProber, postgresProber, mysqlProber, redisProber, browserProber, websocketProber, udpProber, task.Monitor, httpResultService, incidentService, conf.Prober.Location, conf.Prober.AvailableLocations, redisClient, conf.Forecaster)
						taskCancel()

						if taskErr != nil {
							l.WithError(taskErr).WithField("monitor_id", task.Monitor.ID).Warn("prober task failed to persist; nacking for redelivery")
							msg.Nack()
						} else {
							msg.Ack()
						}
					}
				}
			}
		}(w, workerEventSvc)
	}

	healthSrv.SetReady(true)
	<-ctx.Done()
	healthSrv.SetReady(false)
	l.Info("Shutting down prober, draining in-flight probes...")
	wg.Wait()
	l.Info("Goodbye!")
}

func handleTask(ctx context.Context, logger *logrus.Logger, httpProber http.Service, tcpProber tcp.Service, icmpProber icmp.Service, dnsProber dns.Service, postgresProber probePostgres.Service, mysqlProber probeMysql.Service, redisProber probeRedis.Service, browserProber browser.Service, websocketProber websocket.Service, udpProber udp.Service, m *entities.Monitor, c check.Service, i incident.Service, location string, availableLocations []string, rc *redis.Client, forecasterConfig ForecasterConfig) error {
	l := logger.WithFields(logrus.Fields{
		"monitor_id": m.ID,
		"location":   location,
	})

	if len(m.Steps) == 0 {
		l.Error("monitor has no steps")
		return nil
	}

	timeout := time.Duration(m.Settings.GetTimeoutSeconds()) * time.Second
	extractedVariables := make(map[string]string)

	var overallRes *http.Result
	var err error
	var lastProbeErr error
	var lastAuthErr error
	var authFailed bool = false
	var targetDown bool = false
	var anyAssertionsFailed bool = false
	var allFailedAssertions []entities.MonitorAssertion

	// Create a combined timing accumulator
	totalDNSLookup := time.Duration(0)
	totalTCPConnection := time.Duration(0)
	totalTLSHandshake := time.Duration(0)
	totalServerProcessing := time.Duration(0)
	totalContentTransfer := time.Duration(0)
	totalTime := time.Duration(0)

	for stepIdx, step := range m.Steps {
		var res *http.Result

		maxRetries := int(m.Settings.GetRetryCount()) + 1
		for attempt := 0; attempt < maxRetries; attempt++ {
			err = nil
			authFailed = false
			lastAuthErr = nil

			stepURL := step.URL
			var stepBodyStr string
			if step.Body.Content != nil {
				stepBodyStr = string(*step.Body.Content)
			}

			for k, v := range extractedVariables {
				placeholder := fmt.Sprintf("{{%s}}", k)
				stepURL = strings.ReplaceAll(stepURL, placeholder, v)
				stepBodyStr = strings.ReplaceAll(stepBodyStr, placeholder, v)
			}

			var bodyReader io.Reader
			if stepBodyStr != "" {
				bodyReader = strings.NewReader(stepBodyStr)
			}

			switch step.Method {
			case "TCP":
				res, err = tcpProber.Probe(ctx, stepURL, timeout)
			case "WEBSOCKET":
				res, err = websocketProber.Probe(ctx, stepURL, timeout)
			case "UDP":
				res, err = udpProber.Probe(ctx, stepURL, timeout)
			case "ICMP":
				res, err = icmpProber.Probe(ctx, stepURL, timeout)
			case "DNS":
				res, err = dnsProber.Probe(ctx, stepURL, timeout)
			case "POSTGRES":
				res, err = postgresProber.Probe(ctx, stepURL, timeout)
			case "MYSQL":
				res, err = mysqlProber.Probe(ctx, stepURL, timeout)
			case "REDIS":
				res, err = redisProber.Probe(ctx, stepURL, timeout)
			case "BROWSER":
				browserTimeout := 15 * time.Second
				if timeout > browserTimeout {
					browserTimeout = timeout
				}
				res, err = browserProber.Probe(ctx, stepURL, stepBodyStr, browserTimeout)
			default:
				headers := make(map[string]string)
				for _, h := range step.Headers {
					hVal := h.Value
					for k, v := range extractedVariables {
						placeholder := fmt.Sprintf("{{%s}}", k)
						hVal = strings.ReplaceAll(hVal, placeholder, v)
					}
					headers[h.Key] = hVal
				}

				if m.Settings.Auth.Method == "BASIC" {
					auth := m.Settings.Auth.Username + ":" + m.Settings.Auth.Password
					headers["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(auth))
				} else if m.Settings.Auth.Method == "OAUTH2_CLIENT_CREDENTIALS" {
					token, authErr := fetchOAuth2Token(ctx, m.Settings.Auth.TokenURL, m.Settings.Auth.ClientID, m.Settings.Auth.ClientSecret)
					if authErr != nil {
						err = fmt.Errorf("failed to fetch oauth2 token: %w", authErr)
						authFailed = true
						lastAuthErr = authErr
					} else {
						headers["Authorization"] = "Bearer " + token
					}
				}

				if err == nil {
					res, err = httpProber.Probe(
						ctx,
						step.Method,
						stepURL,
						headers,
						bodyReader,
						timeout,
					)
				}
			}

			if err == nil {
				break
			}

			if attempt < maxRetries-1 {
				time.Sleep(1 * time.Second)
			}
		}

		if err != nil && res == nil {
			l.WithError(err).Error("failed to probe step")
			if !authFailed {
				targetDown = true
				lastProbeErr = err
			}

			res = &http.Result{
				Response: http.Response{
					StatusCode: 0,
					Header:     make(xhttp.Header),
					Body:       []byte{},
				},
				Timing: http.Timing{
					Phases: http.TimingPhases{
						Total:            timeout,
						ServerProcessing: timeout,
					},
				},
			}
		}

		overallRes = res

		// Accumulate timings
		totalDNSLookup += res.Timing.Phases.DNSLookup
		totalTCPConnection += res.Timing.Phases.TCPConnection
		totalTLSHandshake += res.Timing.Phases.TLSHandshake
		totalServerProcessing += res.Timing.Phases.ServerProcessing
		totalContentTransfer += res.Timing.Phases.ContentTransfer
		totalTime += res.Timing.Phases.Total

		if !targetDown && len(step.Variables) > 0 {
			var unmarshalData interface{}
			_ = json.Unmarshal(res.Response.Body, &unmarshalData)

			for _, v := range step.Variables {
				if v.Source == "JSON_BODY" && unmarshalData != nil {
					val, err := jsonpath.Read(unmarshalData, asserter.NormalizeJSONPath(v.Property))
					if err == nil {
						extractedVariables[v.Name] = fmt.Sprintf("%v", val)
					}
				} else if v.Source == "HEADER" {
					val := res.Response.Header.Get(v.Property)
					if val != "" {
						extractedVariables[v.Name] = val
					}
				} else if v.Source == "REGEX" {
					if re, err := regexp.Compile(v.Property); err == nil {
						matches := re.FindStringSubmatch(string(res.Response.Body))
						if len(matches) > 1 {
							extractedVariables[v.Name] = matches[1]
						} else if len(matches) == 1 {
							extractedVariables[v.Name] = matches[0]
						}
					}
				} else if v.Source == "STATUS_CODE" {
					extractedVariables[v.Name] = strconv.Itoa(res.Response.StatusCode)
				}
			}
		}

		var failed []entities.MonitorAssertion
		if !authFailed {
			failed, _, err = assertResult(res, step.Assertions)
			if err != nil {
				l.WithError(err).Error("failed to assert result")
			} else if len(failed) > 0 {
				anyAssertionsFailed = true
				allFailedAssertions = append(allFailedAssertions, failed...)
			}
		}

		// Abort subsequent steps if this step failed in any way
		if targetDown || authFailed || anyAssertionsFailed {
			l.WithField("failed_step_index", stepIdx).Info("Step failed, aborting sequence")
			break
		}
	}

	// Update overallRes timings to the sum
	if overallRes != nil {
		overallRes.Timing.Phases.DNSLookup = totalDNSLookup
		overallRes.Timing.Phases.TCPConnection = totalTCPConnection
		overallRes.Timing.Phases.TLSHandshake = totalTLSHandshake
		overallRes.Timing.Phases.ServerProcessing = totalServerProcessing
		overallRes.Timing.Phases.ContentTransfer = totalContentTransfer
		overallRes.Timing.Phases.Total = totalTime
	} else {
		// Should never happen if steps > 0
		return nil
	}

	res := overallRes

	l = l.WithFields(logrus.Fields{
		"status":     res.Response.StatusCode,
		"total_time": fmt.Sprintf("%v", res.Timing.Phases.Total),
	})

	failedCount := len(allFailedAssertions)

	var persistErr error
	if !authFailed {
		newCheck := mapResultToCheck(m, res, location)
		if failedCount > 0 {
			newCheck.StatusCode = 0
		}

		// Retry transient ClickHouse write errors with exponential backoff so
		// brief DB hiccups/restarts never silently drop ping results.
		backoffs := []time.Duration{200 * time.Millisecond, 500 * time.Millisecond, 1 * time.Second}
		for attempt := 0; attempt <= len(backoffs); attempt++ {
			if err = c.Create(ctx, newCheck); err == nil {
				persistErr = nil
				break
			}
			persistErr = err
			if attempt < len(backoffs) {
				l.WithError(err).WithField("attempt", attempt+1).Warn("failed to write check to clickhouse, retrying")
				select {
				case <-ctx.Done():
					break
				case <-time.After(backoffs[attempt]):
				}
			}
		}
		if persistErr != nil {
			l.WithError(persistErr).Error("failed add result to clickhouse after retries; continuing to incident evaluation")
		}
	}

	failKey := fmt.Sprintf("monitor:%d:failures", m.ID)
	consensusKey := fmt.Sprintf("monitor:%d:failing_locations", m.ID)
	var failCount int64 = 0
	var numFailingLocations int64 = 1

	if failedCount > 0 || targetDown || authFailed {
		l.Info("monitor failed, incrementing failure counter")
		val, err := rc.Incr(ctx, failKey).Result()
		if err != nil {
			l.WithError(err).Error("failed to increment failure counter")
		}
		failCount = val

		rc.Expire(ctx, failKey, 15*time.Minute)

		rc.SAdd(ctx, consensusKey, location)
		rc.Expire(ctx, consensusKey, 3*time.Minute)
		if n, err := rc.SCard(ctx, consensusKey).Result(); err == nil && n > 0 {
			numFailingLocations = n
		}
	} else {
		rc.SRem(ctx, consensusKey, location)
		rc.Del(ctx, failKey)
	}

	failureThreshold := int64(m.Settings.GetFailureThreshold())
	recoveryThreshold := int64(m.Settings.GetRecoveryThreshold())

	hasConsensus := true
	if len(availableLocations) > 1 {
		requiredConsensus := int64(m.Settings.GetConsensusLocations())
		if int64(len(availableLocations)) < requiredConsensus {
			requiredConsensus = int64(len(availableLocations))
		}
		if numFailingLocations < requiredConsensus {
			hasConsensus = false
			l.WithFields(logrus.Fields{
				"failing_locations":  numFailingLocations,
				"required_consensus": requiredConsensus,
			}).Info("Failure observed, waiting for multi-location consensus before alerting")
		}
	}

	if failedCount > 0 {
		if failCount == failureThreshold && hasConsensus {
			l.Info("failure threshold reached with multi-location consensus, triggering incident")
			if err = triggerIncident(ctx, m, res, &allFailedAssertions, i); err != nil {
				l.WithError(err).Error("failed to trigger incident")
			}
		} else if failCount > failureThreshold && hasConsensus {
			openIncidents, err := i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)
			if err == nil && openIncidents != nil {
				var unhandledFailures []entities.MonitorAssertion
				openAssertionIDs := make(map[uint]bool)
				for _, inc := range *openIncidents {
					if inc.MonitorAssertionID != nil {
						openAssertionIDs[*inc.MonitorAssertionID] = true
					}
				}
				for _, f := range allFailedAssertions {
					if !openAssertionIDs[f.ID] {
						unhandledFailures = append(unhandledFailures, f)
					}
				}
				if len(unhandledFailures) > 0 {
					l.Info("some assertions are failing but have no open incidents (likely resolved manually), re-triggering")
					if err = triggerIncident(ctx, m, res, &unhandledFailures, i); err != nil {
						l.WithError(err).Error("failed to trigger incident")
					}
				}
			}
			openIncidents, err = i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)
			if err == nil && openIncidents != nil {
				for _, inc := range *openIncidents {
					if !inc.Incident.Resolved && inc.Incident.Title != "Anomaly Detected" && inc.Incident.Title != "SSL/TLS Cert Expiry" && inc.Incident.Title != "Target Down" && inc.Incident.Title != "Authentication Failed" {
						for _, assertion := range allFailedAssertions {
							if inc.Incident.MonitorAssertionID != nil && *inc.Incident.MonitorAssertionID == assertion.ID {
								inc.Incident.UpdatedAt = time.Now()
								inc.Incident.Occurrences++
								if err := i.Update(ctx, &inc.Incident); err != nil {
									l.WithError(err).Error("failed to update incident occurrence time")
								}
								_ = i.CreateOccurrence(ctx, &entities.IncidentOccurrence{IncidentID: inc.Incident.ID, CreatedAt: time.Now()})
							}
						}
					}
				}
			}
		}
	} else {
		l.Info("all assertions passed")
		if !authFailed && !targetDown {
			rc.Del(ctx, failKey)
		}
	}

	assertionOkKey := fmt.Sprintf("monitor:%d:assertion_ok_count", m.ID)
	if len(allFailedAssertions) > 0 {
		rc.Del(ctx, assertionOkKey)
	} else {
		assertionOkCount, _ := rc.Incr(ctx, assertionOkKey).Result()
		rc.Expire(ctx, assertionOkKey, 30*time.Minute)
		if assertionOkCount >= recoveryThreshold {
			openIncidents, err := i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)
			if err == nil && openIncidents != nil {
				for _, inc := range *openIncidents {
					if !inc.Incident.Resolved && inc.Incident.Title != "Anomaly Detected" && inc.Incident.Title != "SSL/TLS Cert Expiry" && inc.Incident.Title != "Target Down" && inc.Incident.Title != "Authentication Failed" {
						l.WithField("incident_id", inc.Incident.ID).Info("auto-resolving assertion incident after consecutive healthy checks")
						inc.Incident.Resolved = true
						now := time.Now()
						inc.Incident.ResolvedAt = &now
						if err := i.Update(ctx, &inc.Incident); err != nil {
							l.WithError(err).Error("failed to resolve incident")
						}
					}
				}
			}
		}
	}

	downOkKey := fmt.Sprintf("monitor:%d:down_ok_count", m.ID)
	anomalyFailKey := fmt.Sprintf("monitor:%d:anomaly_fail_count", m.ID)
	anomalyOkKey := fmt.Sprintf("monitor:%d:anomaly_ok_count", m.ID)
	anomalyCooldownKey := fmt.Sprintf("monitor:%d:anomaly_cooldown", m.ID)
	anomalyLockKey := fmt.Sprintf("monitor:%d:anomaly_incident_lock", m.ID)

	if targetDown {
		rc.Del(ctx, downOkKey)
		hasOpenDownIncident := false
		openIncidents, err := i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)
		if err == nil && openIncidents != nil {
			for _, inc := range *openIncidents {
				if inc.Title == "Target Down" {
					hasOpenDownIncident = true
					inc.Incident.UpdatedAt = time.Now()
					inc.Incident.Occurrences++
					if err := i.Update(ctx, &inc.Incident); err != nil {
						l.WithError(err).Error("failed to update target down incident occurrence")
					}
					_ = i.CreateOccurrence(ctx, &entities.IncidentOccurrence{IncidentID: inc.Incident.ID, CreatedAt: time.Now()})
					break
				}
			}
		}

		if !hasOpenDownIncident && failCount >= failureThreshold && hasConsensus {
			l.Info("target is down and failure threshold reached with consensus, triggering incident")
			desc := formatTargetDownDescription(m, failCount, res, lastProbeErr)
			downIncidents := []entities.Incident{{
				MonitorID:   &m.ID,
				TeamID:      m.TeamID,
				Title:       "Target Down",
				Description: &desc,
				Occurrences: 1,
			}}
			if err := i.Create(ctx, &downIncidents); err != nil {
				l.WithError(err).Error("failed to trigger target down incident")
			} else if len(downIncidents) > 0 && downIncidents[0].ID != 0 {
				_ = i.CreateOccurrence(ctx, &entities.IncidentOccurrence{IncidentID: downIncidents[0].ID, CreatedAt: time.Now()})
			}
		}
	} else {
		downOkCount, _ := rc.Incr(ctx, downOkKey).Result()
		rc.Expire(ctx, downOkKey, 30*time.Minute)
		openIncidents, err := i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)
		if err == nil && openIncidents != nil && downOkCount >= recoveryThreshold {
			for _, inc := range *openIncidents {
				if inc.Title == "Target Down" && !inc.Resolved {
					l.Info("target responded for consecutive healthy checks, resolving open Target Down incident")
					inc.Incident.Resolved = true
					now := time.Now()
					inc.Incident.ResolvedAt = &now
					if err := i.Update(ctx, &inc.Incident); err != nil {
						l.WithError(err).Error("failed to resolve target down incident")
					}
				}
			}
		}

		anomalyStreakRequired := forecasterConfig.streakThreshold()
		switch m.Settings.GetAnomalySensitivity() {
		case "HIGH":
			anomalyStreakRequired = 3
		case "LOW":
			anomalyStreakRequired = 8
		}

		var anomalyResp *ForecasterPredictResponse
		if m.Settings.IsAnomalyDetectionEnabled() {
			anomalyResp, err = checkAnomaly(ctx, forecasterConfig, m.TeamID, m.ID, res)
		}
		if err != nil {
			l.WithError(err).Error("failed to check for anomaly")
		} else if anomalyResp != nil && len(anomalyResp.Anomalies) > 0 && anomalyResp.Anomalies[0] {
			rc.Del(ctx, anomalyOkKey)
			anomalyFailCount, _ := rc.Incr(ctx, anomalyFailKey).Result()
			rc.Expire(ctx, anomalyFailKey, 30*time.Minute)

			hasOpenAnomalyIncident := false
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if inc.Title == "Anomaly Detected" && !inc.Resolved {
						hasOpenAnomalyIncident = true
						break
					}
				}
			}

			if !hasOpenAnomalyIncident && anomalyFailCount >= anomalyStreakRequired {
				inCooldown, _ := rc.Exists(ctx, anomalyCooldownKey).Result()
				if inCooldown > 0 {
					l.WithField("consecutive_anomalies", anomalyFailCount).Info("anomaly streak detected during post-resolution cooldown, suppressing new incident")
				} else if locked, _ := rc.SetNX(ctx, anomalyLockKey, "1", 30*time.Second).Result(); !locked {
					l.Debug("anomaly incident creation already in progress on another worker, skipping duplicate")
				} else {
					l.WithField("consecutive_anomalies", anomalyFailCount).Info("confirmed anomaly streak, triggering incident")
					desc := formatAnomalyDescription(m, res, anomalyResp)
					anomalyIncidents := []entities.Incident{{
						MonitorID:   &m.ID,
						TeamID:      m.TeamID,
						Title:       "Anomaly Detected",
						Description: &desc,
						Occurrences: 1,
					}}
					if err := i.Create(ctx, &anomalyIncidents); err != nil {
						l.WithError(err).Error("failed to trigger anomaly incident")
					} else if len(anomalyIncidents) > 0 && anomalyIncidents[0].ID != 0 {
						_ = i.CreateOccurrence(ctx, &entities.IncidentOccurrence{IncidentID: anomalyIncidents[0].ID, CreatedAt: time.Now()})
					}
				}
			} else if hasOpenAnomalyIncident {
				for _, inc := range *openIncidents {
					if inc.Title == "Anomaly Detected" && !inc.Resolved {
						inc.Incident.UpdatedAt = time.Now()
						inc.Incident.Occurrences++
						if err := i.Update(ctx, &inc.Incident); err != nil {
							l.WithError(err).Error("failed to update anomaly incident occurrence")
						}
						_ = i.CreateOccurrence(ctx, &entities.IncidentOccurrence{IncidentID: inc.Incident.ID, CreatedAt: time.Now()})
						break
					}
				}
			}
		} else if anomalyResp != nil && len(anomalyResp.Anomalies) > 0 && !anomalyResp.Anomalies[0] {
			rc.Del(ctx, anomalyFailKey)
			anomalyOkCount, _ := rc.Incr(ctx, anomalyOkKey).Result()
			rc.Expire(ctx, anomalyOkKey, 30*time.Minute)
			if openIncidents != nil && anomalyOkCount >= forecasterConfig.resolveThreshold() {
				resolvedAny := false
				for _, inc := range *openIncidents {
					if inc.Title == "Anomaly Detected" && !inc.Resolved {
						l.WithField("consecutive_normal", anomalyOkCount).Info("response time stayed within normal baseline, resolving open Anomaly Detected incident")
						inc.Incident.Resolved = true
						now := time.Now()
						inc.Incident.ResolvedAt = &now
						if err := i.Update(ctx, &inc.Incident); err != nil {
							l.WithError(err).Error("failed to resolve anomaly incident")
						} else {
							resolvedAny = true
						}
					}
				}
				if resolvedAny {
					rc.Set(ctx, anomalyCooldownKey, "1", forecasterConfig.cooldownDuration())
				}
			}
		}
	}

	if authFailed {
		hasOpenAuthIncident := false
		openIncidents, err := i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)
		if err == nil && openIncidents != nil {
			for _, inc := range *openIncidents {
				if inc.Title == "Authentication Failed" && !inc.Resolved {
					hasOpenAuthIncident = true
					inc.Incident.UpdatedAt = time.Now()
					inc.Incident.Occurrences++
					if err := i.Update(ctx, &inc.Incident); err != nil {
						l.WithError(err).Error("failed to update auth failed incident occurrence")
					}
					_ = i.CreateOccurrence(ctx, &entities.IncidentOccurrence{IncidentID: inc.Incident.ID, CreatedAt: time.Now()})
					break
				}
			}
		}

		if !hasOpenAuthIncident && failCount >= failureThreshold && hasConsensus {
			l.Info("authentication failed and threshold reached with consensus, triggering incident")
			descStr := formatAuthFailedDescription(m, res, lastAuthErr)
			authIncident := entities.Incident{
				MonitorID:   &m.ID,
				TeamID:      m.TeamID,
				Title:       "Authentication Failed",
				Description: &descStr,
			}
			if err := i.Create(ctx, &[]entities.Incident{authIncident}); err != nil {
				l.WithError(err).Error("failed to trigger auth failed incident")
			}
		}
	} else {
		openIncidents, err := i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)
		if err == nil && openIncidents != nil {
			for _, inc := range *openIncidents {
				if inc.Title == "Authentication Failed" && !inc.Resolved {
					l.Info("authentication is now succeeding, resolving open Authentication Failed incident")
					inc.Incident.Resolved = true
					now := time.Now()
					inc.Incident.ResolvedAt = &now
					if err := i.Update(ctx, &inc.Incident); err != nil {
						l.WithError(err).Error("failed to resolve auth failed incident")
					}
				}
			}
		}
	}

	if res.TLS != nil {
		openIncidents, _ := i.GetByMonitorIDWithAssertionPaginated(ctx, m.ID, nil, nil)

		// 1. Deprecated / Insecure TLS versions (TLS 1.0, TLS 1.1)
		if res.TLS.Version == "TLS 1.0" || res.TLS.Version == "TLS 1.1" {
			hasOpenTLSIncident := false
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if inc.Title == "Deprecated TLS Version" && !inc.Resolved {
						hasOpenTLSIncident = true
						break
					}
				}
			}
			if !hasOpenTLSIncident {
				l.Warn("target server negotiated deprecated TLS version, triggering incident")
				desc := formatDeprecatedTLSDescription(res)
				tlsInc := entities.Incident{
					MonitorID:   &m.ID,
					TeamID:      m.TeamID,
					Title:       "Deprecated TLS Version",
					Description: &desc,
				}
				_ = i.Create(ctx, &[]entities.Incident{tlsInc})
			}
		} else {
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if inc.Title == "Deprecated TLS Version" && !inc.Resolved {
						inc.Incident.Resolved = true
						now := time.Now()
						inc.Incident.ResolvedAt = &now
						_ = i.Update(ctx, &inc.Incident)
					}
				}
			}
		}

		// 2. Untrusted Certificate Authority or Hostname Mismatch
		verifyHostname := true
		if m.Settings.TLS.VerifyHostname != nil {
			verifyHostname = *m.Settings.TLS.VerifyHostname
		}

		isMismatch := verifyHostname && !res.TLS.Certificate.HostValid
		isUntrustedCA := !res.TLS.Certificate.TrustedCA

		if isMismatch || isUntrustedCA {
			title := "SSL/TLS Certificate Chain Invalid"
			if isMismatch {
				title = "SSL/TLS Hostname Mismatch"
			}
			targetURL := ""
			if len(m.Steps) > 0 {
				targetURL = m.Steps[0].URL
			}
			desc := formatCertChainInvalidDescription(res, isMismatch, targetURL)
			hasOpenChainIncident := false
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if (inc.Title == "SSL/TLS Certificate Chain Invalid" || inc.Title == "SSL/TLS Hostname Mismatch") && !inc.Resolved {
						hasOpenChainIncident = true
						break
					}
				}
			}
			if !hasOpenChainIncident {
				l.Warn("SSL/TLS trust or hostname mismatch, triggering incident")
				chainInc := entities.Incident{
					MonitorID:   &m.ID,
					TeamID:      m.TeamID,
					Title:       title,
					Description: &desc,
				}
				_ = i.Create(ctx, &[]entities.Incident{chainInc})
			}
		} else {
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if (inc.Title == "SSL/TLS Certificate Chain Invalid" || inc.Title == "SSL/TLS Hostname Mismatch") && !inc.Resolved {
						l.Info("SSL/TLS certificate chain and hostname are now valid, resolving open incident")
						inc.Incident.Resolved = true
						now := time.Now()
						inc.Incident.ResolvedAt = &now
						if err := i.Update(ctx, &inc.Incident); err != nil {
							l.WithError(err).Error("failed to resolve SSL/TLS incident")
						}
					}
				}
			}
		}

		// 3. Expiry and Near-Expiry
		checkExpiration := true
		if m.Settings.TLS.CheckExpiration != nil {
			checkExpiration = *m.Settings.TLS.CheckExpiration
		}
		thresholdDays := 30
		if m.Settings.TLS.ExpirationThresholdDays != nil && *m.Settings.TLS.ExpirationThresholdDays > 0 {
			thresholdDays = int(*m.Settings.TLS.ExpirationThresholdDays)
		}
		thresholdDuration := time.Duration(thresholdDays) * 24 * time.Hour

		expiry := res.TLS.Certificate.NotAfter
		timeRemaining := time.Until(expiry)
		if checkExpiration && timeRemaining <= 0 {
			hasOpenExpiredIncident := false
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if inc.Title == "SSL/TLS Certificate Expired" && !inc.Resolved {
						hasOpenExpiredIncident = true
						break
					}
				}
			}
			if !hasOpenExpiredIncident {
				l.Warn("SSL/TLS certificate has expired, triggering incident")
				desc := formatCertExpiryDescription(res, true, 0)
				expInc := entities.Incident{
					MonitorID:   &m.ID,
					TeamID:      m.TeamID,
					Title:       "SSL/TLS Certificate Expired",
					Description: &desc,
				}
				_ = i.Create(ctx, &[]entities.Incident{expInc})
			}
		} else if checkExpiration && timeRemaining < thresholdDuration {
			hasOpenSSLIncident := false
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if inc.Title == "SSL/TLS Cert Expiry" && !inc.Resolved {
						hasOpenSSLIncident = true
						break
					}
				}
			}

			if !hasOpenSSLIncident {
				l.Warn("SSL/TLS certificate is expiring soon, triggering incident")
				daysRemaining := int(timeRemaining.Hours() / 24)
				desc := formatCertExpiryDescription(res, false, daysRemaining)
				sslIncident := entities.Incident{
					MonitorID:   &m.ID,
					TeamID:      m.TeamID,
					Title:       "SSL/TLS Cert Expiry",
					Description: &desc,
				}
				if err := i.Create(ctx, &[]entities.Incident{sslIncident}); err != nil {
					l.WithError(err).Error("failed to trigger SSL/TLS cert expiry incident")
				}
			} else {
				for _, inc := range *openIncidents {
					if inc.Title == "SSL/TLS Cert Expiry" && !inc.Resolved {
						inc.Incident.UpdatedAt = time.Now()
						if err := i.Update(ctx, &inc.Incident); err != nil {
							l.WithError(err).Error("failed to update ssl incident occurrence")
						}
						break
					}
				}
			}
		} else {
			if openIncidents != nil {
				for _, inc := range *openIncidents {
					if (inc.Title == "SSL/TLS Cert Expiry" || inc.Title == "SSL/TLS Certificate Expired") && !inc.Resolved {
						l.Info("SSL/TLS certificate is now valid, resolving open incident")
						inc.Incident.Resolved = true
						now := time.Now()
						inc.Incident.ResolvedAt = &now
						if err := i.Update(ctx, &inc.Incident); err != nil {
							l.WithError(err).Error("failed to resolve SSL/TLS incident")
						}
					}
				}
			}
		}
	}

	return persistErr
}

type ForecasterPredictResponse struct {
	Anomalies   []bool    `json:"anomalies"`
	Predictions []float64 `json:"predictions"`
	UpperBounds []float64 `json:"upper_bounds"`
	LowerBounds []float64 `json:"lower_bounds"`
}

func checkAnomaly(ctx context.Context, cfg ForecasterConfig, teamID uint, monitorID uint, res *http.Result) (*ForecasterPredictResponse, error) {
	if !cfg.Enabled || cfg.URL == "" {
		return nil, nil
	}

	reqBody := fmt.Sprintf(`{"team_id": %d, "monitor_id": %d, "timings": [{"response_time": %f, "dns_lookup": %f, "tcp_connection": %f, "tls_handshake": %f, "server_processing": %f, "content_transfer": %f, "created_at": "%s"}]}`,
		teamID,
		monitorID,
		float64(res.Timing.Phases.Total.Milliseconds()),
		float64(res.Timing.Phases.DNSLookup.Milliseconds()),
		float64(res.Timing.Phases.TCPConnection.Milliseconds()),
		float64(res.Timing.Phases.TLSHandshake.Milliseconds()),
		float64(res.Timing.Phases.ServerProcessing.Milliseconds()),
		float64(res.Timing.Phases.ContentTransfer.Milliseconds()),
		time.Now().UTC().Format(time.RFC3339),
	)

	req, err := xhttp.NewRequestWithContext(ctx, xhttp.MethodPost, cfg.URL, strings.NewReader(reqBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	client := &xhttp.Client{
		Timeout: 1 * time.Second,
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != xhttp.StatusOK {
		return nil, fmt.Errorf("forecaster API returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var parsed ForecasterPredictResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}

	return &parsed, nil
}

func fetchOAuth2Token(ctx context.Context, tokenURL, clientID, clientSecret string) (string, error) {
	if !strings.HasPrefix(tokenURL, "http://") && !strings.HasPrefix(tokenURL, "https://") {
		tokenURL = "https://" + tokenURL
	}

	conf := &clientcredentials.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		TokenURL:     tokenURL,
	}

	client := &xhttp.Client{Timeout: 5 * time.Second}
	ctxWithClient := context.WithValue(ctx, oauth2.HTTPClient, client)

	token, err := conf.Token(ctxWithClient)
	if err != nil {
		return "", err
	}

	return token.AccessToken, nil
}

func assertResult(httpResult *http.Result, assertions []entities.MonitorAssertion) ([]entities.MonitorAssertion, []entities.MonitorAssertion, error) {
	if len(assertions) == 0 {
		return nil, nil, nil
	}

	rules := mapMonitorAssertionsToAssertionRules(assertions)

	assertResult, err := asserterInst.Assert(httpResult, rules)
	if err != nil {
		return nil, nil, err
	}

	failed := []entities.MonitorAssertion{}
	passed := []entities.MonitorAssertion{}

	for i, ok := range assertResult {
		if ok {
			passed = append(passed, assertions[i])
		} else {
			failed = append(failed, assertions[i])
		}
	}

	return failed, passed, nil
}

func mapMonitorAssertionsToAssertionRules(ma []entities.MonitorAssertion) []asserter.Rule {
	rules := make([]asserter.Rule, len(ma))

	for i, assertion := range ma {
		rules[i] = asserter.Rule{
			Source:   assertion.Source,
			Operator: assertion.Operator,
			Property: assertion.Property,
			Target:   assertion.Target,
		}
	}

	return rules
}

func mapResultToCheck(m *entities.Monitor, res *http.Result, location string) *check.Check {
	c := &check.Check{
		MonitorID:  uint64(m.ID),
		TeamID:     uint64(m.TeamID),
		StatusCode: uint64(res.Response.StatusCode),
		Method:     m.Steps[0].Method,
		URL:        m.Steps[0].URL,
		Location:   location,
		Timing: check.Timing{
			DNSLookup:        res.Timing.Phases.DNSLookup,
			TCPConnection:    res.Timing.Phases.TCPConnection,
			TLSHandshake:     res.Timing.Phases.TLSHandshake,
			ServerProcessing: res.Timing.Phases.ServerProcessing,
			ContentTransfer:  res.Timing.Phases.ContentTransfer,
			Total:            res.Timing.Phases.Total,
		},
	}

	if res.TLS != nil {
		c.TLS = &check.TLS{
			Version:   res.TLS.Version,
			Cipher:    res.TLS.Cipher,
			Issuer:    res.TLS.Certificate.Issuer.Organization,
			Subject:   res.TLS.Certificate.Subject.CommonName,
			NotBefore: res.TLS.Certificate.NotBefore,
			NotAfter:  res.TLS.Certificate.NotAfter,
		}
	}

	return c
}

func BuildDiagnosticSnapshot(hr *http.Result) string {
	if hr == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("=== Diagnostic Failure Snapshot ===\n")
	sb.WriteString(fmt.Sprintf("HTTP Status: %d\n", hr.Response.StatusCode))
	sb.WriteString(fmt.Sprintf("Timing Breakdown:\n  Total: %v\n  DNS Lookup: %v\n  TCP Connect: %v\n  TLS Handshake: %v\n  Server Processing: %v\n  Content Transfer: %v\n",
		hr.Timing.Phases.Total,
		hr.Timing.Phases.DNSLookup,
		hr.Timing.Phases.TCPConnection,
		hr.Timing.Phases.TLSHandshake,
		hr.Timing.Phases.ServerProcessing,
		hr.Timing.Phases.ContentTransfer,
	))

	if len(hr.Response.Header) > 0 {
		sb.WriteString("Response Headers:\n")
		for k, v := range hr.Response.Header {
			sb.WriteString(fmt.Sprintf("  %s: %s\n", k, strings.Join(v, ", ")))
		}
	}

	if len(hr.Response.Body) > 0 {
		bodyStr := string(hr.Response.Body)
		if len(bodyStr) > 4096 {
			bodyStr = bodyStr[:4096] + "\n... [truncated 4KB preview]"
		}
		sb.WriteString("Response Body Preview:\n")
		sb.WriteString(bodyStr)
		sb.WriteString("\n")
	}

	return strings.TrimSpace(sb.String())
}

func triggerIncident(ctx context.Context, m *entities.Monitor, hr *http.Result, failed *[]entities.MonitorAssertion, i incident.Service) error {
	incidents := make([]entities.Incident, len(*failed))

	for j := range *failed {
		assertion := (*failed)[j]
		desc := formatAssertionFailureDescription(assertion, hr)
		monitorID := m.ID
		if assertion.MonitorID != 0 {
			monitorID = assertion.MonitorID
		}

		incidents[j] = entities.Incident{
			MonitorID:          &monitorID,
			TeamID:             m.TeamID,
			Title:              assertion.Source,
			Description:        &desc,
			MonitorAssertionID: &assertion.ID,
			Occurrences:        1,
		}
	}

	err := i.Upsert(ctx, &incidents)
	if err == nil {
		for _, inc := range incidents {
			_ = i.CreateOccurrence(ctx, &entities.IncidentOccurrence{IncidentID: inc.ID, CreatedAt: time.Now()})
		}
	}
	return err
}
