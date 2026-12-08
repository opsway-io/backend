package expiry

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/check"
	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/monitor"
	"github.com/opsway-io/backend/internal/notification/email"
	"github.com/opsway-io/backend/internal/notification/email/templates"
	"github.com/opsway-io/backend/internal/team"
	"github.com/sirupsen/logrus"
)

type Worker interface {
	Start(ctx context.Context) error
}

type worker struct {
	logger         *logrus.Entry
	monitorService monitor.Service
	checkService   check.Service
	teamService    team.Service
	emailSender    email.Sender
	interval       time.Duration
	applicationURL string
}

func NewWorker(
	logger *logrus.Entry,
	monitorService monitor.Service,
	checkService check.Service,
	teamService team.Service,
	emailSender email.Sender,
	interval time.Duration,
	applicationURL string,
) Worker {
	return &worker{
		logger:         logger.WithField("component", "expiry_worker"),
		monitorService: monitorService,
		checkService:   checkService,
		teamService:    teamService,
		emailSender:    emailSender,
		interval:       interval,
		applicationURL: applicationURL,
	}
}

func (w *worker) Start(ctx context.Context) error {
	w.logger.Info("starting expiry worker")

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			w.logger.Info("stopping expiry worker")
			return nil
		case <-ticker.C:
			w.processExpiries(ctx)
		}
	}
}

func (w *worker) processExpiries(ctx context.Context) {
	w.logger.Info("checking for SSL and Domain expiries")

	monitorsList, err := w.monitorService.GetMonitorsByStates(ctx, []entities.MonitorState{entities.MonitorStateActive, entities.MonitorStateInactive, entities.MonitorStateMaintenance})
	if err != nil {
		w.logger.WithError(err).Error("failed to fetch monitors")
		return
	}

	for _, m := range *monitorsList {
		if m.Settings.TLS.CheckExpiration != nil && *m.Settings.TLS.CheckExpiration {
			w.checkSSLExpiry(ctx, &m)
			w.checkDomainExpiry(ctx, &m)
		}
	}
}

func extractRootDomain(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || net.ParseIP(host) != nil {
		return ""
	}
	parts := strings.Split(host, ".")
	if len(parts) < 2 {
		return ""
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

func lookupRDAPExpiry(ctx context.Context, domain string) (time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://rdap.org/domain/"+url.PathEscape(domain), nil)
	if err != nil {
		return time.Time{}, err
	}
	req.Header.Set("Accept", "application/rdap+json, application/json")
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return time.Time{}, fmt.Errorf("rdap status %d", resp.StatusCode)
	}
	var body struct {
		Events []struct {
			EventAction string `json:"eventAction"`
			EventDate   string `json:"eventDate"`
		} `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return time.Time{}, err
	}
	for _, ev := range body.Events {
		if strings.EqualFold(ev.EventAction, "expiration") && ev.EventDate != "" {
			if t, err := time.Parse(time.RFC3339, ev.EventDate); err == nil {
				return t, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("no expiration event in RDAP response")
}

func (w *worker) checkDomainExpiry(ctx context.Context, m *entities.Monitor) {
	if len(m.Steps) == 0 {
		return
	}
	rawURL := strings.TrimSpace(m.Steps[0].URL)
	rootDomain := extractRootDomain(rawURL)
	if rootDomain == "" {
		return
	}
	thresholdDays := uint(30)
	if m.Settings.TLS.ExpirationThresholdDays != nil && *m.Settings.TLS.ExpirationThresholdDays > 0 {
		thresholdDays = *m.Settings.TLS.ExpirationThresholdDays
	}
	expDate, err := lookupRDAPExpiry(ctx, rootDomain)
	if err != nil {
		w.logger.WithError(err).WithField("domain", rootDomain).Debug("rdap domain expiry lookup skipped")
		return
	}
	daysRemaining := int(time.Until(expDate).Hours() / 24)
	if daysRemaining <= int(thresholdDays) && daysRemaining >= 0 {
		if m.Settings.DomainExpiryNotifiedAt == nil || time.Since(*m.Settings.DomainExpiryNotifiedAt) > 24*time.Hour {
			w.notifyDomainExpiry(ctx, m, rootDomain, daysRemaining, expDate)
			now := time.Now()
			m.Settings.DomainExpiryNotifiedAt = &now
			if err := w.monitorService.Update(ctx, m.TeamID, m.ID, m); err != nil {
				w.logger.WithError(err).Error("failed to update domain expiry notified at")
			}
		}
	}
}

func (w *worker) notifyDomainExpiry(ctx context.Context, m *entities.Monitor, domain string, daysRemaining int, expirationDate time.Time) {
	offset := 0
	limit := 100
	query := ""
	users, err := w.teamService.GetUsersByID(ctx, m.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users for domain expiry")
		return
	}
	dashboardURL := fmt.Sprintf("%s/monitors/%d", strings.TrimRight(w.applicationURL, "/"), m.ID)
	for _, u := range *users {
		tpl := &templates.DomainExpiryTemplate{
			MonitorName:    m.Name,
			MonitorURL:     domain,
			DashboardURL:   dashboardURL,
			DaysRemaining:  daysRemaining,
			ExpirationDate: expirationDate.Format(time.RFC1123),
		}
		if err := w.emailSender.Send(ctx, "", u.Email, tpl); err != nil {
			w.logger.WithError(err).Error("failed to send domain expiry alert email")
		}
	}
}

func (w *worker) checkSSLExpiry(ctx context.Context, m *entities.Monitor) {
	thresholdDays := uint(7)
	if m.Settings.TLS.ExpirationThresholdDays != nil {
		thresholdDays = *m.Settings.TLS.ExpirationThresholdDays
	}

	latestCheck, err := w.checkService.GetLatestByMonitorID(ctx, m.TeamID, m.ID)
	if err != nil || latestCheck == nil || latestCheck.TLS == nil {
		return
	}

	daysRemaining := int(latestCheck.TLS.NotAfter.Sub(time.Now()).Hours() / 24)

	if daysRemaining <= int(thresholdDays) && daysRemaining >= 0 {
		// Needs notification
		if m.Settings.SslExpiryNotifiedAt == nil || time.Since(*m.Settings.SslExpiryNotifiedAt) > 24*time.Hour {
			w.notifySSLExpiry(ctx, m, daysRemaining, latestCheck.TLS.NotAfter)

			now := time.Now()
			m.Settings.SslExpiryNotifiedAt = &now

			// Update the monitor settings using monitorService
			err := w.monitorService.Update(ctx, m.TeamID, m.ID, m)
			if err != nil {
				w.logger.WithError(err).Error("failed to update ssl expiry notified at")
			}
		}
	}
}

func (w *worker) notifySSLExpiry(ctx context.Context, m *entities.Monitor, daysRemaining int, expirationDate time.Time) {
	offset := 0
	limit := 100
	query := ""
	users, err := w.teamService.GetUsersByID(ctx, m.TeamID, &offset, &limit, &query, nil)
	if err != nil {
		w.logger.WithError(err).Error("failed to get team users")
		return
	}

	dashboardURL := fmt.Sprintf("%s/monitors/%d", strings.TrimRight(w.applicationURL, "/"), m.ID)
	monitorURL := ""
	if len(m.Steps) > 0 {
		monitorURL = m.Steps[0].URL
	}

	for _, u := range *users {
		tpl := &templates.SSLExpiryTemplate{
			MonitorName:    m.Name,
			MonitorURL:     monitorURL,
			DashboardURL:   dashboardURL,
			DaysRemaining:  daysRemaining,
			ExpirationDate: expirationDate.Format(time.RFC1123),
		}

		err = w.emailSender.Send(ctx, "", u.Email, tpl)
		if err != nil {
			w.logger.WithError(err).Error("failed to send ssl expiry alert email")
		}
	}
}
