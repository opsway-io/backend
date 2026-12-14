package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/opsway-io/backend/internal/investigation"
	"github.com/opsway-io/backend/pkg/hubsdk"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type BillingCycleInfo struct {
	Start         time.Time `json:"start"`
	End           time.Time `json:"end"`
	DaysElapsed   int       `json:"daysElapsed"`
	DaysTotal     int       `json:"daysTotal"`
	DaysRemaining int       `json:"daysRemaining"`
}

type QuotaItem struct {
	Key        string   `json:"key"`
	Label      string   `json:"label"`
	Used       float64  `json:"used"`
	Limit      float64  `json:"limit"` // -1 means unlimited
	Unit       string   `json:"unit"`
	Percent    float64  `json:"percent"` // 0..100+, 0 when unlimited
	Projected  *float64 `json:"projected,omitempty"`
	Status     string   `json:"status"` // "ok", "warning", "critical", "unlimited"
}

type MonitoringUsage struct {
	Tier                  entities.EntitlementTier `json:"tier"`
	Enabled               bool                     `json:"enabled"`
	RetentionDays         int                      `json:"retentionDays"`
	MaxRetentionDays      int                      `json:"maxRetentionDays"`
	Quotas                []QuotaItem              `json:"quotas"`
	ProbeExecutions       int64                    `json:"probeExecutions"`
	ActiveHeartbeats      int64                    `json:"activeHeartbeats"`
	NotificationsSent     int64                    `json:"notificationsSent"`
	IncidentsOpened       int64                    `json:"incidentsOpened"`
	StatusPageSubscribers int64                    `json:"statusPageSubscribers"`
}

type LogSearchUsage struct {
	Tier                       entities.EntitlementTier `json:"tier"`
	Enabled                    bool                     `json:"enabled"`
	RetentionDays              int                      `json:"retentionDays"`
	MaxRetentionDays           int                      `json:"maxRetentionDays"`
	Quotas                     []QuotaItem              `json:"quotas"`
	EventsIngested             int64                    `json:"eventsIngested"`
	BytesIngested              int64                    `json:"bytesIngested"`
	ActiveServices             int64                    `json:"activeServices"`
	TriggerRules               int64                    `json:"triggerRules"`
	LogTriggeredInvestigations int64                    `json:"logTriggeredInvestigations"`
}

type ManagedAgentUsage struct {
	Tier                  entities.EntitlementTier `json:"tier"`
	Enabled               bool                     `json:"enabled"`
	RetentionDays         int                      `json:"retentionDays"`
	MaxRetentionDays      int                      `json:"maxRetentionDays"`
	Quotas                []QuotaItem              `json:"quotas"`
	ManagedRuns           int64                    `json:"managedRuns"`
	ByoaRuns              int64                    `json:"byoaRuns"`
	TokensUsed            int64                    `json:"tokensUsed"`
	AvgDurationMs         int64                    `json:"avgDurationMs"`
	MCPCalls              int64                    `json:"mcpCalls"`
	RemediationsSuggested int64                    `json:"remediationsSuggested"`
	RemediationsExecuted  int64                    `json:"remediationsExecuted"`
	ActiveTriggerRules    int64                    `json:"activeTriggerRules"`
}

type PantomathUsage struct {
	Tier                             entities.EntitlementTier `json:"tier"`
	Enabled                          bool                     `json:"enabled"`
	Quotas                           []QuotaItem              `json:"quotas"`
	LinkedRepositories               int64                    `json:"linkedRepositories"`
	VectorChunks                     int64                    `json:"vectorChunks"`
	GraphEdges                       int64                    `json:"graphEdges"`
	QueriesExecuted                  int64                    `json:"queriesExecuted"`
	PantomathTriggeredInvestigations int64                    `json:"pantomathTriggeredInvestigations"`
	MCPCalls                         int64                    `json:"mcpCalls"`
}

type TracesUsage struct {
	Tier           entities.EntitlementTier `json:"tier"`
	Enabled        bool                     `json:"enabled"`
	Quotas         []QuotaItem              `json:"quotas"`
	SpansIngested  int64                    `json:"spansIngested"`
	TracesIngested int64                    `json:"tracesIngested"`
	ErrorSpans     int64                    `json:"errorSpans"`
	ActiveServices int64                    `json:"activeServices"`
}

type IncidentsUsage struct {
	Tier               entities.EntitlementTier `json:"tier"`
	Enabled            bool                     `json:"enabled"`
	Quotas             []QuotaItem              `json:"quotas"`
	IncidentsTotal     int64                    `json:"incidentsTotal"`
	OpenIncidents      int64                    `json:"openIncidents"`
	Schedules          int64                    `json:"schedules"`
	EscalationPolicies int64                    `json:"escalationPolicies"`
	Postmortems        int64                    `json:"postmortems"`
}

type RunbooksUsage struct {
	Tier                entities.EntitlementTier `json:"tier"`
	Enabled             bool                     `json:"enabled"`
	Quotas              []QuotaItem              `json:"quotas"`
	RunbooksTotal       int64                    `json:"runbooksTotal"`
	ExecutionsTotal     int64                    `json:"executionsTotal"`
	PendingApprovals    int64                    `json:"pendingApprovals"`
	SucceededExecutions int64                    `json:"succeededExecutions"`
}

type ChangesUsage struct {
	Tier              entities.EntitlementTier `json:"tier"`
	Enabled           bool                     `json:"enabled"`
	Quotas            []QuotaItem              `json:"quotas"`
	ChangesTotal      int64                    `json:"changesTotal"`
	ProductionDeploys int64                    `json:"productionDeploys"`
	HighRiskChanges   int64                    `json:"highRiskChanges"`
	Rollbacks         int64                    `json:"rollbacks"`
}

type ClustersUsage struct {
	Tier       entities.EntitlementTier `json:"tier"`
	Enabled    bool                     `json:"enabled"`
	Quotas     []QuotaItem              `json:"quotas"`
	Clusters   int64                    `json:"clusters"`
	Nodes      int64                    `json:"nodes"`
	Pods       int64                    `json:"pods"`
	OpenIssues int64                    `json:"openIssues"`
}

type LLMUsage struct {
	Tier     entities.EntitlementTier `json:"tier"`
	Enabled  bool                     `json:"enabled"`
	Quotas   []QuotaItem              `json:"quotas"`
	Requests int64                    `json:"requests"`
	Tokens   int64                    `json:"tokens"`
	Policies int64                    `json:"policies"`
}

type FinOpsUsage struct {
	Tier            entities.EntitlementTier `json:"tier"`
	Enabled         bool                     `json:"enabled"`
	Quotas          []QuotaItem              `json:"quotas"`
	TrackedServices int64                    `json:"trackedServices"`
	OpenAnomalies   int64                    `json:"openAnomalies"`
}

type SecurityUsage struct {
	Tier              entities.EntitlementTier `json:"tier"`
	Enabled           bool                     `json:"enabled"`
	Quotas            []QuotaItem              `json:"quotas"`
	Findings          int64                    `json:"findings"`
	OpenFindings      int64                    `json:"openFindings"`
	CriticalReachable int64                    `json:"criticalReachable"`
}

type ProductsUsage struct {
	Monitoring   MonitoringUsage   `json:"monitoring"`
	LogSearch    LogSearchUsage    `json:"logSearch"`
	ManagedAgent ManagedAgentUsage `json:"managedAgent"`
	Pantomath    PantomathUsage    `json:"pantomath"`
	Traces       TracesUsage       `json:"traces"`
	Incidents    IncidentsUsage    `json:"incidents"`
	Runbooks     RunbooksUsage     `json:"runbooks"`
	Changes      ChangesUsage      `json:"changes"`
	Clusters     ClustersUsage     `json:"clusters"`
	LLM          LLMUsage          `json:"llm"`
	FinOps       FinOpsUsage       `json:"finops"`
	Security     SecurityUsage     `json:"security"`
}

type PlatformUsage struct {
	TeamSeats           QuotaItem `json:"teamSeats"`
	ActiveMembers       int64     `json:"activeMembers"`
	PendingInvitations  int64     `json:"pendingInvitations"`
	ServiceCatalogCount int64     `json:"serviceCatalogCount"`
	ActiveAPIKeys       int64     `json:"activeApiKeys"`
	ReportsGenerated    int64     `json:"reportsGenerated"`
}

type DailyUsagePoint struct {
	Date          string `json:"date"` // YYYY-MM-DD
	Probes        int64  `json:"probes"`
	LogBytes      int64  `json:"logBytes"`
	LogEvents     int64  `json:"logEvents"`
	AgentRuns     int64  `json:"agentRuns"`
	AgentTokens   int64  `json:"agentTokens"`
	MCPCalls      int64  `json:"mcpCalls"`
	Notifications int64  `json:"notifications"`
	Incidents     int64  `json:"incidents"`
}

type TopLogServiceConsumer struct {
	ServiceName string  `json:"serviceName"`
	Events      int64   `json:"events"`
	Bytes       int64   `json:"bytes"`
	SharePct    float64 `json:"sharePct"`
}

type TopMonitorConsumer struct {
	MonitorID uint64  `json:"monitorId"`
	Name      string  `json:"name"`
	Probes    int64   `json:"probes"`
	SharePct  float64 `json:"sharePct"`
}

type TopTriggerConsumer struct {
	TriggerSource string `json:"triggerSource"`
	Runs          int64  `json:"runs"`
	TokensUsed    int64  `json:"tokensUsed"`
	AvgDurationMs int64  `json:"avgDurationMs"`
}

type TopServiceConsumer struct {
	ServiceName string `json:"serviceName"`
	Runs        int64  `json:"runs"`
	TokensUsed  int64  `json:"tokensUsed"`
}

type TopPantomathProductConsumer struct {
	Product      string     `json:"product"`
	RepoCount    int64      `json:"repoCount"`
	VectorChunks int64      `json:"vectorChunks"`
	Source       string     `json:"source"`
	Indexing     bool       `json:"indexing,omitempty"`
	Status       string     `json:"status"` // "active" | "scheduled_delete" | "deleted"
	DeleteAt     *time.Time `json:"deleteAt,omitempty"`
}

type TopConsumers struct {
	Monitors          []TopMonitorConsumer          `json:"monitors"`
	LogServices       []TopLogServiceConsumer       `json:"logServices"`
	PantomathProducts []TopPantomathProductConsumer `json:"pantomathProducts"`
	AgentTriggers     []TopTriggerConsumer          `json:"agentTriggers"`
	Services          []TopServiceConsumer          `json:"services"`
}

type TeamUsageResponse struct {
	TeamID       uint                        `json:"teamId"`
	Plan         string                      `json:"plan"`
	RangeStart   time.Time                   `json:"rangeStart"`
	RangeEnd     time.Time                   `json:"rangeEnd"`
	BillingCycle BillingCycleInfo            `json:"billingCycle"`
	Overage      OverageSettings             `json:"overage"`
	Enforcement    []ProductEnforcementSummary    `json:"enforcement"`
	Products       ProductsUsage                  `json:"products"`
	Platform       PlatformUsage                  `json:"platform"`
	Timeseries     []DailyUsagePoint              `json:"timeseries"`
	TopConsumers   TopConsumers                   `json:"topConsumers"`
	UpstreamErrors map[entities.ProductSlug]bool  `json:"upstreamErrors,omitempty"`
}

type LogSettings struct {
	RetentionDays               int                      `json:"retentionDays"`
	DefaultRetentionDays        int                      `json:"defaultRetentionDays"`
	MaxRetentionDays            int                      `json:"maxRetentionDays"`
	ColdRetentionDays           int                      `json:"coldRetentionDays"`
	MaxColdSpilloverBytesPerDay int64                    `json:"maxColdSpilloverBytesPerDay"`
	Tier                        entities.EntitlementTier `json:"tier"`
	CanCustomizeRetention       bool                     `json:"canCustomizeRetention"`
	RedactPII                   bool                     `json:"redactPii"`
	RedactCustomPatterns        []string                 `json:"redactCustomPatterns"`
	DropDebug                   bool                     `json:"dropDebug"`
	DropHealthchecks            bool                     `json:"dropHealthchecks"`
}

type UpdateLogSettingsInput struct {
	RetentionDays        *int
	ColdRetentionDays    *int
	RedactPII            *bool
	RedactCustomPatterns *[]string
	DropDebug            *bool
	DropHealthchecks     *bool
}

type ProductRetentionPolicy struct {
	RetentionDays        int                      `json:"retentionDays"`
	DefaultRetentionDays int                      `json:"defaultRetentionDays"`
	MaxRetentionDays     int                      `json:"maxRetentionDays"`
	ColdRetentionDays    *int                     `json:"coldRetentionDays,omitempty"`
	MaxColdRetentionDays *int                     `json:"maxColdRetentionDays,omitempty"`
	Tier                 entities.EntitlementTier `json:"tier"`
}

type TeamRetentionSettings struct {
	Monitoring   ProductRetentionPolicy `json:"monitoring"`
	LogSearch    ProductRetentionPolicy `json:"logSearch"`
	ManagedAgent ProductRetentionPolicy `json:"managedAgent"`
}

type UpdateRetentionSettingsInput struct {
	MonitoringRetentionDays *int
	LogRetentionDays        *int
	LogColdRetentionDays    *int
	AgentRetentionDays      *int
}

type Service interface {
	SetMonitoringConfig(monitoringURL, internalKey string)
	SetAgentsConfig(agentsURL, internalKey string)
	SetTracesConfig(tracesURL, internalKey string)
	SetIncidentsConfig(incidentsURL, internalKey string)
	SetRunbooksConfig(runbooksURL, internalKey string)
	SetChangesConfig(changesURL, internalKey string)
	SetClustersConfig(clustersURL, internalKey string)
	SetLLMConfig(llmURL, internalKey string)
	SetFinOpsConfig(finopsURL, internalKey string)
	SetSecurityConfig(securityURL, internalKey string)
	GetTeamUsage(ctx context.Context, teamID uint, from, to time.Time) (*TeamUsageResponse, error)
	IncrementCounter(ctx context.Context, teamID uint, product entities.ProductSlug, metricKey string, delta int64) error
	UpdateOverageSettings(ctx context.Context, teamID uint, allowOverage bool, spendCapCents *int) (*OverageSettings, error)
	GetLogSettings(ctx context.Context, teamID uint) (*LogSettings, error)
	UpdateLogSettings(ctx context.Context, teamID uint, input UpdateLogSettingsInput) (*LogSettings, error)
	GetRetentionSettings(ctx context.Context, teamID uint) (*TeamRetentionSettings, error)
	UpdateRetentionSettings(ctx context.Context, teamID uint, input UpdateRetentionSettingsInput) (*TeamRetentionSettings, error)
}

type serviceImpl struct {
	db                    *gorm.DB
	ch                    *gorm.DB
	investigationService  investigation.Service
	monitoringURL         string
	monitoringInternalKey string
	monitoringHTTPClient  *http.Client
	agentsURL             string
	agentsInternalKey     string
	tracesURL             string
	tracesInternalKey     string
	incidentsURL          string
	incidentsInternalKey  string
	runbooksURL           string
	runbooksInternalKey   string
	changesURL            string
	changesInternalKey    string
	clustersURL           string
	clustersInternalKey   string
	llmURL                string
	llmInternalKey        string
	finopsURL             string
	finopsInternalKey     string
	securityURL           string
	securityInternalKey   string
	logSearchURL          string
	logSearchAgentKey     string
	pantomathURL          string
	httpClient            *http.Client
	logger                *logrus.Entry
}

func NewService(
	db *gorm.DB,
	ch *gorm.DB,
	investigationService investigation.Service,
	logSearchURL string,
	logSearchAgentKey string,
	pantomathURL string,
	logger *logrus.Entry,
) Service {
	return &serviceImpl{
		db:                   db,
		ch:                   ch,
		investigationService: investigationService,
		monitoringHTTPClient: &http.Client{Timeout: 3 * time.Second},
		logSearchURL:         strings.TrimRight(logSearchURL, "/"),
		logSearchAgentKey:    logSearchAgentKey,
		pantomathURL:         strings.TrimRight(pantomathURL, "/"),
		httpClient:           &http.Client{Timeout: 5 * time.Second},
		logger:               logger,
	}
}

func (s *serviceImpl) SetMonitoringConfig(monitoringURL, internalKey string) {
	s.monitoringURL = strings.TrimRight(strings.TrimSpace(monitoringURL), "/")
	s.monitoringInternalKey = strings.TrimSpace(internalKey)
	if s.monitoringHTTPClient == nil {
		s.monitoringHTTPClient = &http.Client{Timeout: 3 * time.Second}
	}
}

func (s *serviceImpl) SetAgentsConfig(agentsURL, internalKey string) {
	s.agentsURL = strings.TrimRight(strings.TrimSpace(agentsURL), "/")
	s.agentsInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetTracesConfig(tracesURL, internalKey string) {
	s.tracesURL = strings.TrimRight(strings.TrimSpace(tracesURL), "/")
	s.tracesInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetIncidentsConfig(incidentsURL, internalKey string) {
	s.incidentsURL = strings.TrimRight(strings.TrimSpace(incidentsURL), "/")
	s.incidentsInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetRunbooksConfig(runbooksURL, internalKey string) {
	s.runbooksURL = strings.TrimRight(strings.TrimSpace(runbooksURL), "/")
	s.runbooksInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetChangesConfig(changesURL, internalKey string) {
	s.changesURL = strings.TrimRight(strings.TrimSpace(changesURL), "/")
	s.changesInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetClustersConfig(clustersURL, internalKey string) {
	s.clustersURL = strings.TrimRight(strings.TrimSpace(clustersURL), "/")
	s.clustersInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetLLMConfig(llmURL, internalKey string) {
	s.llmURL = strings.TrimRight(strings.TrimSpace(llmURL), "/")
	s.llmInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetFinOpsConfig(finopsURL, internalKey string) {
	s.finopsURL = strings.TrimRight(strings.TrimSpace(finopsURL), "/")
	s.finopsInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) SetSecurityConfig(securityURL, internalKey string) {
	s.securityURL = strings.TrimRight(strings.TrimSpace(securityURL), "/")
	s.securityInternalKey = strings.TrimSpace(internalKey)
}

func (s *serviceImpl) fetchProductUsage(ctx context.Context, productName, baseURL, productKey string, teamID uint, from, to time.Time) (*hubsdk.ProductUsageSnapshot, error) {
	if baseURL == "" {
		return nil, nil
	}
	client := s.monitoringHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	q := url.Values{}
	q.Set("tenant", fmt.Sprintf("team_%d", teamID))
	q.Set("from", from.UTC().Format(time.RFC3339))
	q.Set("to", to.UTC().Format(time.RFC3339))
	endpoint := fmt.Sprintf("%s/v1/internal/usage?%s", baseURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	internalKey := productKey
	if internalKey == "" {
		internalKey = s.monitoringInternalKey
	}
	if internalKey == "" {
		internalKey = s.logSearchAgentKey
	}
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s usage endpoint returned status %d", productName, resp.StatusCode)
	}
	var snap hubsdk.ProductUsageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *serviceImpl) fetchChangesUsage(ctx context.Context, teamID uint, from, to time.Time) (*hubsdk.ProductUsageSnapshot, error) {
	if s.changesURL == "" {
		return nil, nil
	}
	client := s.monitoringHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	q := url.Values{}
	q.Set("tenant", fmt.Sprintf("team_%d", teamID))
	q.Set("from", from.UTC().Format(time.RFC3339))
	q.Set("to", to.UTC().Format(time.RFC3339))
	endpoint := fmt.Sprintf("%s/v1/internal/usage?%s", s.changesURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	internalKey := s.changesInternalKey
	if internalKey == "" {
		internalKey = s.monitoringInternalKey
	}
	if internalKey == "" {
		internalKey = s.logSearchAgentKey
	}
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("changes usage endpoint returned status %d", resp.StatusCode)
	}
	var snap hubsdk.ProductUsageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *serviceImpl) fetchRunbooksUsage(ctx context.Context, teamID uint, from, to time.Time) (*hubsdk.ProductUsageSnapshot, error) {
	if s.runbooksURL == "" {
		return nil, nil
	}
	client := s.monitoringHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	q := url.Values{}
	q.Set("tenant", fmt.Sprintf("team_%d", teamID))
	q.Set("from", from.UTC().Format(time.RFC3339))
	q.Set("to", to.UTC().Format(time.RFC3339))
	endpoint := fmt.Sprintf("%s/v1/internal/usage?%s", s.runbooksURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	internalKey := s.runbooksInternalKey
	if internalKey == "" {
		internalKey = s.monitoringInternalKey
	}
	if internalKey == "" {
		internalKey = s.logSearchAgentKey
	}
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("runbooks usage endpoint returned status %d", resp.StatusCode)
	}
	var snap hubsdk.ProductUsageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *serviceImpl) fetchIncidentsUsage(ctx context.Context, teamID uint, from, to time.Time) (*hubsdk.ProductUsageSnapshot, error) {
	if s.incidentsURL == "" {
		return nil, nil
	}
	client := s.monitoringHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	q := url.Values{}
	q.Set("tenant", fmt.Sprintf("team_%d", teamID))
	q.Set("from", from.UTC().Format(time.RFC3339))
	q.Set("to", to.UTC().Format(time.RFC3339))
	endpoint := fmt.Sprintf("%s/v1/internal/usage?%s", s.incidentsURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	internalKey := s.incidentsInternalKey
	if internalKey == "" {
		internalKey = s.monitoringInternalKey
	}
	if internalKey == "" {
		internalKey = s.logSearchAgentKey
	}
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("incidents usage endpoint returned status %d", resp.StatusCode)
	}
	var snap hubsdk.ProductUsageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *serviceImpl) fetchTracesUsage(ctx context.Context, teamID uint, from, to time.Time) (*hubsdk.ProductUsageSnapshot, error) {
	if s.tracesURL == "" {
		return nil, nil
	}
	client := s.monitoringHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	q := url.Values{}
	q.Set("tenant", fmt.Sprintf("team_%d", teamID))
	q.Set("from", from.UTC().Format(time.RFC3339))
	q.Set("to", to.UTC().Format(time.RFC3339))
	endpoint := fmt.Sprintf("%s/v1/internal/usage?%s", s.tracesURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	internalKey := s.tracesInternalKey
	if internalKey == "" {
		internalKey = s.monitoringInternalKey
	}
	if internalKey == "" {
		internalKey = s.logSearchAgentKey
	}
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("traces usage endpoint returned status %d", resp.StatusCode)
	}
	var snap hubsdk.ProductUsageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *serviceImpl) fetchAgentsUsage(ctx context.Context, teamID uint, from, to time.Time) (*hubsdk.ProductUsageSnapshot, error) {
	if s.agentsURL == "" {
		return nil, nil
	}
	client := s.monitoringHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	q := url.Values{}
	q.Set("tenant", fmt.Sprintf("team_%d", teamID))
	q.Set("from", from.UTC().Format(time.RFC3339))
	q.Set("to", to.UTC().Format(time.RFC3339))
	endpoint := fmt.Sprintf("%s/v1/internal/usage?%s", s.agentsURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	internalKey := s.agentsInternalKey
	if internalKey == "" {
		internalKey = s.monitoringInternalKey
	}
	if internalKey == "" {
		internalKey = s.logSearchAgentKey
	}
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		if s.logger != nil {
			s.logger.WithError(err).Warn("failed to fetch standalone agents usage, falling back to local/pushed counters")
		}
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("agents /v1/internal/usage returned status %d", resp.StatusCode)
		if s.logger != nil {
			s.logger.WithError(err).Warn("standalone agents usage returned non-200")
		}
		return nil, err
	}

	var snap hubsdk.ProductUsageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *serviceImpl) fetchMonitoringUsage(ctx context.Context, teamID uint, from, to time.Time) (*hubsdk.ProductUsageSnapshot, error) {
	if s.monitoringURL == "" {
		return nil, nil
	}
	client := s.monitoringHTTPClient
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	q := url.Values{}
	q.Set("tenant", fmt.Sprintf("team_%d", teamID))
	q.Set("from", from.UTC().Format(time.RFC3339))
	q.Set("to", to.UTC().Format(time.RFC3339))
	endpoint := fmt.Sprintf("%s/v1/internal/usage?%s", s.monitoringURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	internalKey := s.monitoringInternalKey
	if internalKey == "" {
		internalKey = s.logSearchAgentKey
	}
	if internalKey != "" {
		req.Header.Set("Authorization", "Bearer "+internalKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		if s.logger != nil {
			s.logger.WithError(err).Warn("failed to fetch standalone monitoring usage, falling back to local queries")
		}
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("monitoring /v1/internal/usage returned status %d", resp.StatusCode)
		if s.logger != nil {
			s.logger.WithError(err).Warn("standalone monitoring usage returned non-200, falling back to local queries")
		}
		return nil, err
	}

	var snap hubsdk.ProductUsageSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		if s.logger != nil {
			s.logger.WithError(err).Warn("failed to decode standalone monitoring usage, falling back to local queries")
		}
		return nil, err
	}
	return &snap, nil
}

func mapNumericFloat(m map[string]interface{}, key string) float64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case uint:
		return float64(n)
	case uint64:
		return float64(n)
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return f
		}
	}
	return 0
}

func parseTopMonitorConsumers(raw []map[string]interface{}, totalProbes int64) []TopMonitorConsumer {
	out := make([]TopMonitorConsumer, 0, len(raw))
	for _, entry := range raw {
		monID := uint64(mapNumericFloat(entry, "monitorId"))
		if monID == 0 {
			monID = uint64(mapNumericFloat(entry, "monitor_id"))
		}
		probes := int64(mapNumericFloat(entry, "probes"))
		name, _ := entry["name"].(string)
		if strings.TrimSpace(name) == "" {
			if monID > 0 {
				name = fmt.Sprintf("Monitor #%d", monID)
			} else {
				name = "Unknown Monitor"
			}
		}
		share := mapNumericFloat(entry, "sharePct")
		if share == 0 {
			share = mapNumericFloat(entry, "share_pct")
		}
		if share == 0 && totalProbes > 0 {
			share = math.Round((float64(probes)/float64(totalProbes))*1000) / 10
		}
		out = append(out, TopMonitorConsumer{
			MonitorID: monID,
			Name:      name,
			Probes:    probes,
			SharePct:  share,
		})
	}
	return out
}

type pantomathUsageAPIResp struct {
	Tenant          string `json:"tenant"`
	IndexedProducts int64  `json:"indexed_products"`
	IndexedRepos    int64  `json:"indexed_repos"`
	VectorChunks    int64  `json:"vector_chunks"`
	GraphEdges      int64  `json:"graph_edges"`
	QueriesExecuted int64  `json:"queries_executed"`
	Products        []struct {
		Product      string `json:"product"`
		RepoCount    int64  `json:"repo_count"`
		VectorChunks int64  `json:"vector_chunks"`
		Source       string `json:"source"`
		Indexing     bool   `json:"indexing"`
	} `json:"products"`
}

func (s *serviceImpl) fetchPantomathUsageForTenant(ctx context.Context, tenant string) (*pantomathUsageAPIResp, error) {
	if s.pantomathURL == "" {
		return nil, nil
	}
	u := fmt.Sprintf("%s/v1/usage", s.pantomathURL)
	if tenant != "" {
		u = fmt.Sprintf("%s?tenant=%s", u, tenant)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if apiKey := strings.TrimSpace(s.logSearchAgentKey); apiKey != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", apiKey))
	}
	if tenant != "" {
		req.Header.Set("X-Opsway-Tenant-ID", tenant)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("pantomath /v1/usage returned status %d", resp.StatusCode)
	}
	var parsed pantomathUsageAPIResp
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}

func (s *serviceImpl) fetchPantomathUsage(ctx context.Context, teamID uint) *pantomathUsageAPIResp {
	if s.pantomathURL == "" {
		return nil
	}
	teamTenant := fmt.Sprintf("team_%d", teamID)
	res, err := s.fetchPantomathUsageForTenant(ctx, teamTenant)
	if err != nil {
		if s.logger != nil {
			s.logger.WithError(err).Warn("failed to fetch pantomath usage")
		}
		return nil
	}
	return res
}

type logSearchUsageAPIResp struct {
	TenantID       string  `json:"tenant_id"`
	EventsIngested int64   `json:"events_ingested"`
	BytesIngested  int64   `json:"bytes_ingested"`
	IngestionGB    float64 `json:"ingestion_gb"`
	ActiveServices int64   `json:"active_services"`
	TopServices    []struct {
		ServiceName string  `json:"service_name"`
		Events      int64   `json:"events"`
		Bytes       int64   `json:"bytes"`
		SharePct    float64 `json:"share_pct"`
	} `json:"top_services"`
	Daily []struct {
		Date   string `json:"date"`
		Events int64  `json:"events"`
		Bytes  int64  `json:"bytes"`
	} `json:"daily"`
}

func (s *serviceImpl) fetchLogSearchUsageForTenant(
	ctx context.Context,
	tenantHeader string,
	from, to time.Time,
) (*logSearchUsageAPIResp, error) {
	if s.logSearchURL == "" {
		return nil, nil
	}
	u := fmt.Sprintf("%s/v1/usage?start_ts=%d&end_ts=%d", s.logSearchURL, from.UnixMilli(), to.UnixMilli())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	apiKey := strings.TrimSpace(s.logSearchAgentKey)
	if apiKey == "" {
		return nil, fmt.Errorf("log-search agent API key is not configured")
	}
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", apiKey))
	if tenantHeader != "" {
		req.Header.Set("X-Opsway-Tenant-ID", tenantHeader)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("log-search /v1/usage returned status %d", resp.StatusCode)
	}
	var parsed logSearchUsageAPIResp
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	return &parsed, nil
}

func (s *serviceImpl) fetchLogSearchUsage(ctx context.Context, teamID uint, from, to time.Time) *logSearchUsageAPIResp {
	if s.logSearchURL == "" {
		return nil
	}
	teamTenant := fmt.Sprintf("team_%d", teamID)
	res, err := s.fetchLogSearchUsageForTenant(ctx, teamTenant, from, to)
	if err != nil {
		if s.logger != nil {
			s.logger.WithError(err).Warn("failed to fetch log-search usage")
		}
		return nil
	}
	return res
}

func (s *serviceImpl) IncrementCounter(
	ctx context.Context,
	teamID uint,
	product entities.ProductSlug,
	metricKey string,
	delta int64,
) error {
	if s.db == nil || teamID == 0 || delta == 0 {
		return nil
	}
	today := time.Now().UTC().Format("2006-01-02")
	row := entities.UsageDailyCounter{
		TeamID:    teamID,
		Date:      today,
		Product:   product,
		MetricKey: metricKey,
		Count:     delta,
	}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "team_id"},
			{Name: "date"},
			{Name: "product"},
			{Name: "metric_key"},
		},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"count":      gorm.Expr("usage_daily_counters.count + ?", delta),
			"updated_at": time.Now().UTC(),
		}),
	}).Create(&row).Error
}

func buildQuotaItem(key, label string, used, limit float64, unit string, projected *float64) QuotaItem {
	roundedUsed := math.Round(used*100) / 100
	if used > 0 && used < 1 {
		roundedUsed = math.Round(used*10000) / 10000
	}
	item := QuotaItem{
		Key:       key,
		Label:     label,
		Used:      roundedUsed,
		Limit:     limit,
		Unit:      unit,
		Projected: projected,
	}
	if limit < 0 {
		item.Status = "unlimited"
		item.Percent = 0
		return item
	}
	if limit == 0 {
		if used > 0 {
			item.Percent = 100
			item.Status = "critical"
		} else {
			item.Percent = 0
			item.Status = "ok"
		}
		return item
	}
	pct := (used / limit) * 100
	item.Percent = math.Round(pct*10) / 10
	switch {
	case pct >= 95:
		item.Status = "critical"
	case pct >= 80:
		item.Status = "warning"
	default:
		item.Status = "ok"
	}
	return item
}

func calculateBillingCycle(now time.Time) BillingCycleInfo {
	utc := now.UTC()
	start := time.Date(utc.Year(), utc.Month(), 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	daysTotal := int(end.Sub(start).Hours() / 24)
	daysElapsed := int(utc.Sub(start).Hours()/24) + 1
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	if daysElapsed > daysTotal {
		daysElapsed = daysTotal
	}
	daysRemaining := daysTotal - daysElapsed
	if daysRemaining < 0 {
		daysRemaining = 0
	}
	return BillingCycleInfo{
		Start:         start,
		End:           end,
		DaysElapsed:   daysElapsed,
		DaysTotal:     daysTotal,
		DaysRemaining: daysRemaining,
	}
}

func projectMonthlyUsage(used float64, cycle BillingCycleInfo) *float64 {
	if used <= 0 || cycle.DaysElapsed <= 0 || cycle.DaysTotal <= 0 {
		return nil
	}
	projected := (used / float64(cycle.DaysElapsed)) * float64(cycle.DaysTotal)
	rounded := math.Round(projected*10) / 10
	return &rounded
}

func escalationPolicyLimit(plan entities.PaymentPlan) int {
	switch plan {
	case entities.PaymentPlanEnterprise:
		return -1
	case entities.PaymentPlanPro, entities.PaymentPlanTeam:
		return 5
	default:
		return 1
	}
}

func buildDateSeries(from, to time.Time) ([]string, map[string]*DailyUsagePoint) {
	startDay := time.Date(from.UTC().Year(), from.UTC().Month(), from.UTC().Day(), 0, 0, 0, 0, time.UTC)
	endDay := time.Date(to.UTC().Year(), to.UTC().Month(), to.UTC().Day(), 0, 0, 0, 0, time.UTC)
	if endDay.Before(startDay) {
		endDay = startDay
	}

	// Cap at 180 days to prevent unbounded responses
	if endDay.Sub(startDay).Hours()/24 > 180 {
		startDay = endDay.AddDate(0, 0, -180)
	}

	var dates []string
	byDate := make(map[string]*DailyUsagePoint)
	for d := startDay; !d.After(endDay); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		dates = append(dates, key)
		byDate[key] = &DailyUsagePoint{Date: key}
	}
	return dates, byDate
}

func (s *serviceImpl) GetTeamUsage(ctx context.Context, teamID uint, from, to time.Time) (*TeamUsageResponse, error) {
	now := time.Now().UTC()
	cycle := calculateBillingCycle(now)

	if from.IsZero() {
		from = cycle.Start
	}
	if to.IsZero() {
		to = now
	}
	if to.Before(from) {
		from, to = to, from
	}

	// 1. Team & entitlements
	var team entities.Team
	if err := s.db.WithContext(ctx).First(&team, teamID).Error; err != nil {
		return nil, err
	}

	isAdminTeam := isPlatformAdminTeam(ctx, s.db, teamID)
	if isAdminTeam {
		team.PaymentPlan = entities.PaymentPlanEnterprise
	}

	entMap := make(map[entities.ProductSlug]entities.TeamEntitlement)
	if s.investigationService != nil {
		if ents, err := s.investigationService.GetEntitlements(ctx, teamID); err == nil {
			for _, e := range ents {
				entMap[e.Product] = e
			}
		}
	}

	getEnt := func(p entities.ProductSlug) entities.TeamEntitlement {
		if isAdminTeam {
			return entities.TeamEntitlement{
				TeamID:       teamID,
				Product:      p,
				Tier:         entities.EntitlementTierScale,
				Enabled:      true,
				MonthlyQuota: entities.DefaultMonthlyQuota(p, entities.EntitlementTierScale),
			}
		}
		if e, ok := entMap[p]; ok {
			e.Tier = entities.NormalizeProductTier(string(e.Tier))
			return e
		}
		tier := entities.NormalizeProductTier(string(team.PaymentPlan))
		return entities.TeamEntitlement{
			TeamID:       teamID,
			Product:      p,
			Tier:         tier,
			Enabled:      true,
			MonthlyQuota: entities.DefaultMonthlyQuota(p, tier),
		}
	}

	monEnt := getEnt(entities.ProductMonitoring)
	logEnt := getEnt(entities.ProductLogSearch)
	agentEnt := getEnt(entities.ProductManagedAgent)
	pantoEnt := getEnt(entities.ProductPantomath)

	// 2. Monitoring counts (pull from standalone Monitoring service when configured, fallback to local Postgres)
	var monitorCount, statusPageCount, escalationPolicyCount, heartbeatCount int64
	var incidentsOpened, notificationsSent, statusPageSubscribers int64
	var totalProbes int64

	upstreamErrors := make(map[entities.ProductSlug]bool)

	monSnap, monErr := s.fetchMonitoringUsage(ctx, teamID, from, to)
	if monErr != nil {
		upstreamErrors[entities.ProductMonitoring] = true
	}
	useRemoteMonitoring := monSnap != nil && monErr == nil
	if useRemoteMonitoring {
		if v, ok := monSnap.UsedQuotas["monitors"]; ok {
			monitorCount = int64(v)
		}
		if v, ok := monSnap.UsedQuotas["status_pages"]; ok {
			statusPageCount = int64(v)
		}
		if v, ok := monSnap.UsedQuotas["escalation_policies"]; ok {
			escalationPolicyCount = int64(v)
		}
		if v, ok := monSnap.Stats["probeExecutions"]; ok {
			totalProbes = v
		}
		if v, ok := monSnap.Stats["activeHeartbeats"]; ok {
			heartbeatCount = v
		}
		if v, ok := monSnap.Stats["notificationsSent"]; ok {
			notificationsSent = v
		}
		if v, ok := monSnap.Stats["incidentsOpened"]; ok {
			incidentsOpened = v
		}
		if v, ok := monSnap.Stats["statusPageSubscribers"]; ok {
			statusPageSubscribers = v
		}
	} else {
		s.db.WithContext(ctx).Model(&entities.Monitor{}).Where("team_id = ?", teamID).Count(&monitorCount)
		s.db.WithContext(ctx).Model(&entities.StatusPage{}).Where("team_id = ?", teamID).Count(&statusPageCount)
		s.db.WithContext(ctx).Model(&entities.EscalationPolicy{}).Where("team_id = ?", teamID).Count(&escalationPolicyCount)
		s.db.WithContext(ctx).Model(&entities.Heartbeat{}).Where("team_id = ?", teamID).Count(&heartbeatCount)
		s.db.WithContext(ctx).Model(&entities.Incident{}).
			Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
			Count(&incidentsOpened)
		s.db.WithContext(ctx).Table("notification_jobs").
			Joins("JOIN incidents ON incidents.id = notification_jobs.incident_id").
			Where("incidents.team_id = ? AND notification_jobs.created_at >= ? AND notification_jobs.created_at <= ?", teamID, from, to).
			Count(&notificationsSent)
		s.db.WithContext(ctx).Table("status_page_subscribers").
			Joins("JOIN status_pages ON status_pages.id = status_page_subscribers.status_page_id").
			Where("status_pages.team_id = ?", teamID).
			Count(&statusPageSubscribers)
	}

	// 3. Platform & Governance counts (Postgres)
	var activeMembers, pendingInvitations, serviceCatalogCount, activeAPIKeys, reportsGenerated int64
	s.db.WithContext(ctx).Model(&entities.TeamUser{}).Where("team_id = ?", teamID).Count(&activeMembers)
	s.db.WithContext(ctx).Model(&entities.TeamInvitation{}).Where("team_id = ?", teamID).Count(&pendingInvitations)
	s.db.WithContext(ctx).Model(&entities.ServiceCatalogItem{}).Where("team_id = ?", teamID).Count(&serviceCatalogCount)
	s.db.WithContext(ctx).Model(&entities.APIKey{}).Where("team_id = ?", teamID).Count(&activeAPIKeys)
	s.db.WithContext(ctx).Model(&entities.Report{}).
		Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
		Count(&reportsGenerated)

	// 4. Autonomous Agents & Investigations counts (pull standalone agents when configured, fallback to local + pushed counters)
	var managedRuns, byoaRuns, activeTriggerRules, logTriggerRules int64
	var logTriggeredInv, pantoTriggeredInv int64
	var remediationsSuggested, remediationsExecuted int64

	type invAgg struct {
		TotalTokens int64
		AvgDuration float64
	}
	var agg invAgg

	agentsSnap, agentsErr := s.fetchAgentsUsage(ctx, teamID, from, to)
	if agentsErr != nil {
		upstreamErrors[entities.ProductManagedAgent] = true
	}
	if agentsSnap != nil && agentsErr == nil {
		if v, ok := agentsSnap.UsedQuotas["investigations"]; ok {
			managedRuns = int64(v)
		}
		if v, ok := agentsSnap.Stats["managedRuns"]; ok {
			managedRuns = v
		}
		if v, ok := agentsSnap.Stats["byoaRuns"]; ok {
			byoaRuns = v
		}
		if v, ok := agentsSnap.Stats["tokensUsed"]; ok {
			agg.TotalTokens = v
		}
		if v, ok := agentsSnap.Stats["avgDurationMs"]; ok {
			agg.AvgDuration = float64(v)
		}
		if v, ok := agentsSnap.Stats["remediationsSuggested"]; ok {
			remediationsSuggested = v
		}
		if v, ok := agentsSnap.Stats["remediationsExecuted"]; ok {
			remediationsExecuted = v
		}
		if v, ok := agentsSnap.Stats["activeTriggerRules"]; ok {
			activeTriggerRules = v
		}
		if v, ok := agentsSnap.Stats["logTriggerRules"]; ok {
			logTriggerRules = v
		}
		if v, ok := agentsSnap.Stats["logTriggeredInvestigations"]; ok {
			logTriggeredInv = v
		}
		if v, ok := agentsSnap.Stats["pantomathTriggeredInvestigations"]; ok {
			pantoTriggeredInv = v
		}
	} else {
		s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
			Where("team_id = ? AND execution_mode = ? AND created_at >= ? AND created_at <= ?",
				teamID, entities.AgentModeManaged, from, to).
			Count(&managedRuns)
		s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
			Where("team_id = ? AND execution_mode != ? AND created_at >= ? AND created_at <= ?",
				teamID, entities.AgentModeManaged, from, to).
			Count(&byoaRuns)
		s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
			Where("team_id = ? AND source_product = ? AND created_at >= ? AND created_at <= ?",
				teamID, "log_search", from, to).
			Count(&logTriggeredInv)
		s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
			Where("team_id = ? AND source_product = ? AND created_at >= ? AND created_at <= ?",
				teamID, "pantomath", from, to).
			Count(&pantoTriggeredInv)

		s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
			Select("COALESCE(SUM(tokens_used), 0) AS total_tokens, COALESCE(AVG(duration_ms), 0) AS avg_duration").
			Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
			Scan(&agg)

		s.db.WithContext(ctx).Model(&entities.RemediationAction{}).
			Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
			Count(&remediationsSuggested)
		s.db.WithContext(ctx).Model(&entities.RemediationAction{}).
			Where("team_id = ? AND status IN ? AND created_at >= ? AND created_at <= ?",
				teamID, []string{"EXECUTED", "VERIFIED"}, from, to).
			Count(&remediationsExecuted)

		s.db.WithContext(ctx).Model(&entities.AgentTriggerRule{}).
			Where("team_id = ? AND enabled = ?", teamID, true).
			Count(&activeTriggerRules)
		s.db.WithContext(ctx).Model(&entities.AgentTriggerRule{}).
			Where("team_id = ? AND product = ?", teamID, "log_search").
			Count(&logTriggerRules)

		// Fold pushed usage_daily_counters (from POST /v1/internal/usage/ingest) when standalone pull was unavailable.
		fromD := from.UTC().Format("2006-01-02")
		toD := to.UTC().Format("2006-01-02")
		var pushedRuns, pushedTokens int64
		s.db.WithContext(ctx).Model(&entities.UsageDailyCounter{}).
			Select("COALESCE(SUM(count), 0)").
			Where("team_id = ? AND product = ? AND metric_key IN ? AND date >= ? AND date <= ?",
				teamID, entities.ProductManagedAgent, []string{"investigations", "runs", "agent_runs"}, fromD, toD).
			Scan(&pushedRuns)
		s.db.WithContext(ctx).Model(&entities.UsageDailyCounter{}).
			Select("COALESCE(SUM(count), 0)").
			Where("team_id = ? AND product = ? AND metric_key = ? AND date >= ? AND date <= ?",
				teamID, entities.ProductManagedAgent, "tokens_used", fromD, toD).
			Scan(&pushedTokens)
		if pushedRuns > managedRuns {
			managedRuns = pushedRuns
		}
		if pushedTokens > agg.TotalTokens {
			agg.TotalTokens = pushedTokens
		}
	}

	// 5. Service catalog metrics for Log-Search & Pantomath
	var catalogItems []entities.ServiceCatalogItem
	s.db.WithContext(ctx).Where("team_id = ?", teamID).Find(&catalogItems)
	logServiceSet := make(map[string]struct{})
	pantoProductSet := make(map[string]struct{})
	var linkedRepos int64
	for _, item := range catalogItems {
		for _, ls := range item.LogSearchServices {
			if ls != "" {
				logServiceSet[ls] = struct{}{}
			}
		}
		if item.PantomathProduct != nil && *item.PantomathProduct != "" {
			pantoProductSet[*item.PantomathProduct] = struct{}{}
		}
		if item.RepositoryURL != nil && *item.RepositoryURL != "" {
			linkedRepos++
		}
	}

	// 6. Daily counter metrics (MCP calls)
	fromDateStr := from.UTC().Format("2006-01-02")
	toDateStr := to.UTC().Format("2006-01-02")
	var mcpCallsTotal, pantoMCPCalls int64
	s.db.WithContext(ctx).Model(&entities.UsageDailyCounter{}).
		Select("COALESCE(SUM(count), 0)").
		Where("team_id = ? AND metric_key = ? AND date >= ? AND date <= ?", teamID, "mcp_calls", fromDateStr, toDateStr).
		Scan(&mcpCallsTotal)
	s.db.WithContext(ctx).Model(&entities.UsageDailyCounter{}).
		Select("COALESCE(SUM(count), 0)").
		Where("team_id = ? AND product = ? AND date >= ? AND date <= ?", teamID, entities.ProductPantomath, fromDateStr, toDateStr).
		Scan(&pantoMCPCalls)

	// 7. Build zero-filled daily timeseries
	dates, byDate := buildDateSeries(from, to)

	// 7a. Probe counts & top monitors (remote Monitoring service or ClickHouse fallback)
	topMonitors := make([]TopMonitorConsumer, 0)
	if useRemoteMonitoring {
		var seriesProbes int64
		for _, d := range monSnap.DailySeries {
			if pt, ok := byDate[d.Date]; ok {
				if v, exists := d.Metrics["probes"]; exists {
					pt.Probes = v
					seriesProbes += v
				}
				if v, exists := d.Metrics["incidents"]; exists {
					pt.Incidents = v
				}
				if v, exists := d.Metrics["notifications"]; exists {
					pt.Notifications = v
				}
			}
		}
		if totalProbes == 0 && seriesProbes > 0 {
			totalProbes = seriesProbes
		}
		topMonitors = parseTopMonitorConsumers(monSnap.TopConsumers, totalProbes)
	} else if s.ch != nil {
		type chDailyRow struct {
			Day   time.Time `gorm:"column:day"`
			Count int64     `gorm:"column:cnt"`
		}
		var chDaily []chDailyRow
		if err := s.ch.WithContext(ctx).Table("checks").
			Select("toStartOfDay(created_at) AS day, count() AS cnt").
			Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
			Group("day").
			Order("day ASC").
			Scan(&chDaily).Error; err != nil {
			s.logger.WithError(err).Warn("failed to query ClickHouse daily probe counts")
		} else {
			for _, r := range chDaily {
				dayKey := r.Day.UTC().Format("2006-01-02")
				totalProbes += r.Count
				if pt, ok := byDate[dayKey]; ok {
					pt.Probes = r.Count
				}
			}
		}

		type chMonitorRow struct {
			MonitorID uint64 `gorm:"column:monitor_id"`
			Count     int64  `gorm:"column:cnt"`
		}
		var chMonitors []chMonitorRow
		if err := s.ch.WithContext(ctx).Table("checks").
			Select("monitor_id, count() AS cnt").
			Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
			Group("monitor_id").
			Order("cnt DESC").
			Limit(10).
			Scan(&chMonitors).Error; err != nil {
			s.logger.WithError(err).Warn("failed to query ClickHouse top monitors")
		} else if len(chMonitors) > 0 {
			monitorIDs := make([]uint64, 0, len(chMonitors))
			for _, m := range chMonitors {
				monitorIDs = append(monitorIDs, m.MonitorID)
			}
			var monitors []entities.Monitor
			s.db.WithContext(ctx).Select("id, name").Where("team_id = ? AND id IN ?", teamID, monitorIDs).Find(&monitors)
			nameByID := make(map[uint64]string, len(monitors))
			for _, m := range monitors {
				nameByID[uint64(m.ID)] = m.Name
			}
			for _, m := range chMonitors {
				name := nameByID[m.MonitorID]
				if name == "" {
					name = "Deleted Monitor"
				}
				var share float64
				if totalProbes > 0 {
					share = math.Round((float64(m.Count)/float64(totalProbes))*1000) / 10
				}
				topMonitors = append(topMonitors, TopMonitorConsumer{
					MonitorID: m.MonitorID,
					Name:      name,
					Probes:    m.Count,
					SharePct:  share,
				})
			}
		}
	}

	// 7b. Postgres daily investigations & tokens
	type pgInvDayRow struct {
		Day    string `gorm:"column:day"`
		Runs   int64  `gorm:"column:runs"`
		Tokens int64  `gorm:"column:tokens"`
	}
	var invDays []pgInvDayRow
	s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
		Select("TO_CHAR(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day, COUNT(*) AS runs, COALESCE(SUM(tokens_used), 0) AS tokens").
		Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
		Group("day").
		Scan(&invDays)
	for _, r := range invDays {
		if pt, ok := byDate[r.Day]; ok {
			pt.AgentRuns = r.Runs
			pt.AgentTokens = r.Tokens
		}
	}

	// 7c. Postgres daily MCP calls
	type pgCounterDayRow struct {
		Date  string `gorm:"column:date"`
		Count int64  `gorm:"column:cnt"`
	}
	var mcpDays []pgCounterDayRow
	s.db.WithContext(ctx).Model(&entities.UsageDailyCounter{}).
		Select("date, COALESCE(SUM(count), 0) AS cnt").
		Where("team_id = ? AND metric_key = ? AND date >= ? AND date <= ?", teamID, "mcp_calls", fromDateStr, toDateStr).
		Group("date").
		Scan(&mcpDays)
	for _, r := range mcpDays {
		if pt, ok := byDate[r.Date]; ok {
			pt.MCPCalls = r.Count
		}
	}

	// 7d. Postgres daily incidents & notifications (skipped when standalone Monitoring provided usage)
	if !useRemoteMonitoring {
		type pgCountDayRow struct {
			Day   string `gorm:"column:day"`
			Count int64  `gorm:"column:cnt"`
		}
		var incDays []pgCountDayRow
		s.db.WithContext(ctx).Model(&entities.Incident{}).
			Select("TO_CHAR(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day, COUNT(*) AS cnt").
			Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
			Group("day").
			Scan(&incDays)
		for _, r := range incDays {
			if pt, ok := byDate[r.Day]; ok {
				pt.Incidents = r.Count
			}
		}

		var notifDays []pgCountDayRow
		s.db.WithContext(ctx).Table("notification_jobs").
			Select("TO_CHAR(notification_jobs.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day, COUNT(*) AS cnt").
			Joins("JOIN incidents ON incidents.id = notification_jobs.incident_id").
			Where("incidents.team_id = ? AND notification_jobs.created_at >= ? AND notification_jobs.created_at <= ?", teamID, from, to).
			Group("day").
			Scan(&notifDays)
		for _, r := range notifDays {
			if pt, ok := byDate[r.Day]; ok {
				pt.Notifications = r.Count
			}
		}
	}

	// 7e. Live Log-Search usage (events, bytes, top services, daily series)
	var logEventsIngested, logBytesIngested int64
	var liveLogIngestionGB float64
	var liveLogActiveServices int64
	topLogServices := make([]TopLogServiceConsumer, 0)
	if lsUsage := s.fetchLogSearchUsage(ctx, teamID, from, to); lsUsage != nil {
		logEventsIngested = lsUsage.EventsIngested
		logBytesIngested = lsUsage.BytesIngested
		liveLogIngestionGB = lsUsage.IngestionGB
		liveLogActiveServices = lsUsage.ActiveServices
		for _, svc := range lsUsage.TopServices {
			topLogServices = append(topLogServices, TopLogServiceConsumer{
				ServiceName: svc.ServiceName,
				Events:      svc.Events,
				Bytes:       svc.Bytes,
				SharePct:    svc.SharePct,
			})
		}
		for _, d := range lsUsage.Daily {
			if pt, ok := byDate[d.Date]; ok {
				pt.LogBytes = d.Bytes
				pt.LogEvents = d.Events
			}
		}
	} else if s.logSearchURL != "" {
		upstreamErrors[entities.ProductLogSearch] = true
	}

	// 7f. Live Pantomath usage (indexed products, repos, vector chunks, graph edges) + downgrade lifecycle
	var livePantoProducts, livePantoRepos, pantoVectorChunks, pantoGraphEdges, pantoQueries int64
	topPantoProducts := make([]TopPantomathProductConsumer, 0)
	var discoveredPantoNames []string
	if pmUsage := s.fetchPantomathUsage(ctx, teamID); pmUsage != nil {
		livePantoProducts = pmUsage.IndexedProducts
		livePantoRepos = pmUsage.IndexedRepos
		pantoVectorChunks = pmUsage.VectorChunks
		pantoGraphEdges = pmUsage.GraphEdges
		pantoQueries = pmUsage.QueriesExecuted
		for _, p := range pmUsage.Products {
			discoveredPantoNames = append(discoveredPantoNames, p.Product)
			topPantoProducts = append(topPantoProducts, TopPantomathProductConsumer{
				Product:      p.Product,
				RepoCount:    p.RepoCount,
				VectorChunks: p.VectorChunks,
				Source:       p.Source,
				Indexing:     p.Indexing,
				Status:       "active",
			})
		}
	} else if s.pantomathURL != "" {
		upstreamErrors[entities.ProductPantomath] = true
	}
	if len(discoveredPantoNames) > 0 {
		gHelper := &Guard{db: s.db, usageSvc: s, httpClient: s.httpClient, logger: s.logger}
		_, lcMap := gHelper.ReconcilePantomathLifecycle(ctx, teamID, team.PaymentPlan, team.AllowOverage, discoveredPantoNames)
		for i := range topPantoProducts {
			if lc, ok := lcMap[topPantoProducts[i].Product]; ok {
				topPantoProducts[i].Status = strings.ToLower(string(lc.Status))
				topPantoProducts[i].DeleteAt = lc.DeleteAt
			}
		}
	}

	timeseries := make([]DailyUsagePoint, 0, len(dates))
	for _, d := range dates {
		timeseries = append(timeseries, *byDate[d])
	}

	// 8. Top agent triggers & services
	type triggerRow struct {
		TriggerSource string  `gorm:"column:trigger_source"`
		Runs          int64   `gorm:"column:runs"`
		Tokens        int64   `gorm:"column:tokens"`
		AvgDuration   float64 `gorm:"column:avg_dur"`
	}
	var triggerRows []triggerRow
	s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
		Select("trigger_source, COUNT(*) AS runs, COALESCE(SUM(tokens_used), 0) AS tokens, COALESCE(AVG(duration_ms), 0) AS avg_dur").
		Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
		Group("trigger_source").
		Order("runs DESC").
		Limit(10).
		Scan(&triggerRows)

	topTriggers := make([]TopTriggerConsumer, 0, len(triggerRows))
	for _, tr := range triggerRows {
		topTriggers = append(topTriggers, TopTriggerConsumer{
			TriggerSource: tr.TriggerSource,
			Runs:          tr.Runs,
			TokensUsed:    tr.Tokens,
			AvgDurationMs: int64(math.Round(tr.AvgDuration)),
		})
	}

	type serviceRow struct {
		ServiceName string `gorm:"column:service_name"`
		Runs        int64  `gorm:"column:runs"`
		Tokens      int64  `gorm:"column:tokens"`
	}
	var serviceRows []serviceRow
	s.db.WithContext(ctx).Model(&entities.IncidentInvestigation{}).
		Select("COALESCE(NULLIF(service_name, ''), 'Unassigned') AS service_name, COUNT(*) AS runs, COALESCE(SUM(tokens_used), 0) AS tokens").
		Where("team_id = ? AND created_at >= ? AND created_at <= ?", teamID, from, to).
		Group("service_name").
		Order("tokens DESC, runs DESC").
		Limit(10).
		Scan(&serviceRows)

	topServices := make([]TopServiceConsumer, 0, len(serviceRows))
	for _, sr := range serviceRows {
		topServices = append(topServices, TopServiceConsumer{
			ServiceName: sr.ServiceName,
			Runs:        sr.Runs,
			TokensUsed:  sr.Tokens,
		})
	}

	// Ensure deterministic ordering of topMonitors
	sort.SliceStable(topMonitors, func(i, j int) bool {
		return topMonitors[i].Probes > topMonitors[j].Probes
	})

	// 9. Assemble quotas (strictly per-product entitlement tiers; unlimited team seats)
	monitorLimit := float64(entities.DefaultMonthlyQuota(entities.ProductMonitoring, monEnt.Tier))
	statusPageLimit := float64(entities.DefaultStatusPageLimit(monEnt.Tier))
	escalationLimit := float64(entities.DefaultEscalationPolicyLimit(monEnt.Tier))
	seatLimit := float64(entities.DefaultTeamMemberLimit(entities.EntitlementTierFree))

	agentUsed := float64(managedRuns)
	if float64(agentEnt.CurrentUsage) > agentUsed {
		agentUsed = float64(agentEnt.CurrentUsage)
	}
	agentLimit := float64(entities.DefaultMonthlyQuota(entities.ProductManagedAgent, agentEnt.Tier))
	if agentEnt.MonthlyQuota != 0 {
		agentLimit = float64(agentEnt.MonthlyQuota)
	}

	logUsedGB := float64(logEnt.CurrentUsage)
	if liveLogIngestionGB > logUsedGB {
		logUsedGB = liveLogIngestionGB
	}
	logLimitGB := float64(entities.DefaultMonthlyQuota(entities.ProductLogSearch, logEnt.Tier))
	if logEnt.MonthlyQuota != 0 {
		logLimitGB = float64(logEnt.MonthlyQuota)
	}
	activeLogServices := int64(len(logServiceSet))
	if liveLogActiveServices > activeLogServices {
		activeLogServices = liveLogActiveServices
	}

	pantoUsed := float64(len(pantoProductSet))
	if float64(livePantoProducts) > pantoUsed {
		pantoUsed = float64(livePantoProducts)
	}
	if float64(pantoEnt.CurrentUsage) > pantoUsed {
		pantoUsed = float64(pantoEnt.CurrentUsage)
	}
	pantoLimit := float64(entities.DefaultMonthlyQuota(entities.ProductPantomath, pantoEnt.Tier))
	if pantoEnt.MonthlyQuota != 0 {
		pantoLimit = float64(pantoEnt.MonthlyQuota)
	}
	pantoRepos := linkedRepos
	if livePantoRepos > pantoRepos {
		pantoRepos = livePantoRepos
	}
	pantoTotalQueries := pantoMCPCalls
	if pantoQueries > pantoTotalQueries {
		pantoTotalQueries = pantoQueries
	}

	tracesEnt := getEnt(entities.ProductTraces)
	var tracesSpans, tracesCount, tracesErrors, tracesServices int64
	tracesSnap, tracesErr := s.fetchTracesUsage(ctx, teamID, from, to)
	if tracesErr != nil {
		upstreamErrors[entities.ProductTraces] = true
	}
	if tracesSnap != nil && tracesErr == nil {
		tracesSpans = tracesSnap.Stats["spans"]
		tracesCount = tracesSnap.Stats["traces"]
		tracesErrors = tracesSnap.Stats["errors"]
		tracesServices = tracesSnap.Stats["services"]
	}
	tracesLimit := float64(entities.DefaultMonthlyQuota(entities.ProductTraces, tracesEnt.Tier))
	if tracesEnt.MonthlyQuota != 0 {
		tracesLimit = float64(tracesEnt.MonthlyQuota)
	}
	tracesQuota := buildQuotaItem("spans", "Monthly Spans", float64(tracesSpans), tracesLimit, "spans", nil)

	incEnt := getEnt(entities.ProductIncidents)
	var incTotal, incOpen, incSchedules, incPolicies, incPostmortems int64
	incSnap, incErr := s.fetchIncidentsUsage(ctx, teamID, from, to)
	if incErr != nil {
		upstreamErrors[entities.ProductIncidents] = true
	}
	if incSnap != nil && incErr == nil {
		incTotal = incSnap.Stats["incidents"]
		incOpen = incSnap.Stats["openIncidents"]
		incSchedules = incSnap.Stats["schedules"]
		incPolicies = incSnap.Stats["escalationPolicies"]
		incPostmortems = incSnap.Stats["postmortems"]
	}
	incLimit := float64(entities.DefaultMonthlyQuota(entities.ProductIncidents, incEnt.Tier))
	if incEnt.MonthlyQuota != 0 {
		incLimit = float64(incEnt.MonthlyQuota)
	}
	incQuota := buildQuotaItem("incidents", "Monthly Incidents", float64(incTotal), incLimit, "incidents", nil)

	rbEnt := getEnt(entities.ProductRunbooks)
	var rbTotal, rbExecs, rbPending, rbSucceeded int64
	rbSnap, rbErr := s.fetchRunbooksUsage(ctx, teamID, from, to)
	if rbErr != nil {
		upstreamErrors[entities.ProductRunbooks] = true
	}
	if rbSnap != nil && rbErr == nil {
		rbTotal = rbSnap.Stats["runbooks"]
		rbExecs = rbSnap.Stats["executions"]
		rbPending = rbSnap.Stats["pendingApprovals"]
		rbSucceeded = rbSnap.Stats["succeededExecutions"]
	}
	rbLimit := float64(entities.DefaultMonthlyQuota(entities.ProductRunbooks, rbEnt.Tier))
	if rbEnt.MonthlyQuota != 0 {
		rbLimit = float64(rbEnt.MonthlyQuota)
	}
	rbQuota := buildQuotaItem("executions", "Monthly Executions", float64(rbExecs), rbLimit, "executions", nil)

	chEnt := getEnt(entities.ProductChanges)
	var chTotal, chProd, chHighRisk, chRollbacks int64
	chSnap, chErr := s.fetchChangesUsage(ctx, teamID, from, to)
	if chErr != nil {
		upstreamErrors[entities.ProductChanges] = true
	}
	if chSnap != nil && chErr == nil {
		chTotal = chSnap.Stats["changes"]
		chProd = chSnap.Stats["productionDeploys"]
		chHighRisk = chSnap.Stats["highRiskChanges"]
		chRollbacks = chSnap.Stats["rollbacks"]
	}
	chLimit := float64(entities.DefaultMonthlyQuota(entities.ProductChanges, chEnt.Tier))
	if chEnt.MonthlyQuota != 0 {
		chLimit = float64(chEnt.MonthlyQuota)
	}
	chQuota := buildQuotaItem("changes", "Monthly Changes", float64(chTotal), chLimit, "changes", nil)

	clEnt := getEnt(entities.ProductClusters)
	var clClusters, clNodes, clPods, clOpenIssues int64
	if clSnap, clErr := s.fetchProductUsage(ctx, "clusters", s.clustersURL, s.clustersInternalKey, teamID, from, to); clErr != nil {
		upstreamErrors[entities.ProductClusters] = true
	} else if clSnap != nil {
		clClusters = clSnap.Stats["clusters"]
		clNodes = clSnap.Stats["nodes"]
		clPods = clSnap.Stats["pods"]
		clOpenIssues = clSnap.Stats["openIssues"]
	}
	clLimit := float64(entities.DefaultMonthlyQuota(entities.ProductClusters, clEnt.Tier))
	if clEnt.MonthlyQuota != 0 {
		clLimit = float64(clEnt.MonthlyQuota)
	}
	clQuota := buildQuotaItem("nodes", "Kubernetes Nodes", float64(clNodes), clLimit, "nodes", nil)

	llmEnt := getEnt(entities.ProductLLM)
	var llmReqs, llmTokens, llmPolicies int64
	if llmSnap, llmErr := s.fetchProductUsage(ctx, "llm", s.llmURL, s.llmInternalKey, teamID, from, to); llmErr != nil {
		upstreamErrors[entities.ProductLLM] = true
	} else if llmSnap != nil {
		llmReqs = llmSnap.Stats["requests"]
		llmTokens = llmSnap.Stats["tokens"]
		llmPolicies = llmSnap.Stats["policies"]
	}
	llmLimit := float64(entities.DefaultMonthlyQuota(entities.ProductLLM, llmEnt.Tier))
	if llmEnt.MonthlyQuota != 0 {
		llmLimit = float64(llmEnt.MonthlyQuota)
	}
	llmQuota := buildQuotaItem("requests", "Monthly LLM Requests", float64(llmReqs), llmLimit, "requests", nil)

	finEnt := getEnt(entities.ProductFinOps)
	var finServices, finAnomalies int64
	if finSnap, finErr := s.fetchProductUsage(ctx, "finops", s.finopsURL, s.finopsInternalKey, teamID, from, to); finErr != nil {
		upstreamErrors[entities.ProductFinOps] = true
	} else if finSnap != nil {
		finServices = finSnap.Stats["trackedServices"]
		finAnomalies = finSnap.Stats["openAnomalies"]
	}
	finLimit := float64(entities.DefaultMonthlyQuota(entities.ProductFinOps, finEnt.Tier))
	if finEnt.MonthlyQuota != 0 {
		finLimit = float64(finEnt.MonthlyQuota)
	}
	finQuota := buildQuotaItem("services", "Tracked Services", float64(finServices), finLimit, "services", nil)

	secEnt := getEnt(entities.ProductSecurity)
	var secFindings, secOpen, secCritReachable int64
	if secSnap, secErr := s.fetchProductUsage(ctx, "security", s.securityURL, s.securityInternalKey, teamID, from, to); secErr != nil {
		upstreamErrors[entities.ProductSecurity] = true
	} else if secSnap != nil {
		secFindings = secSnap.Stats["findings"]
		secOpen = secSnap.Stats["openFindings"]
		secCritReachable = secSnap.Stats["criticalReachable"]
	}
	secLimit := float64(entities.DefaultMonthlyQuota(entities.ProductSecurity, secEnt.Tier))
	if secEnt.MonthlyQuota != 0 {
		secLimit = float64(secEnt.MonthlyQuota)
	}
	secQuota := buildQuotaItem("findings", "Tracked Findings", float64(secFindings), secLimit, "findings", nil)

	hasAnyPaidProduct := entities.IsPaidTier(monEnt.Tier) ||
		entities.IsPaidTier(logEnt.Tier) ||
		entities.IsPaidTier(agentEnt.Tier) ||
		entities.IsPaidTier(pantoEnt.Tier) ||
		entities.IsPaidTier(tracesEnt.Tier) ||
		entities.IsPaidTier(incEnt.Tier) ||
		entities.IsPaidTier(rbEnt.Tier) ||
		entities.IsPaidTier(chEnt.Tier) ||
		entities.IsPaidTier(clEnt.Tier) ||
		entities.IsPaidTier(llmEnt.Tier) ||
		entities.IsPaidTier(finEnt.Tier) ||
		entities.IsPaidTier(secEnt.Tier) ||
		entities.IsPaidTier(entities.NormalizeTier(string(team.PaymentPlan)))
	if platEnt, ok := entMap[entities.ProductPlatform]; ok && entities.IsPaidTier(platEnt.Tier) && platEnt.Enabled {
		hasAnyPaidProduct = true
	}

	cycleStart := cycle.Start.Format("2006-01-02")
	var storedStates []entities.QuotaNotificationState
	s.db.WithContext(ctx).
		Where("team_id = ? AND billing_cycle_start = ?", teamID, cycleStart).
		Find(&storedStates)
	graceByKey := make(map[string]*time.Time, len(storedStates))
	for i := range storedStates {
		graceByKey[string(storedStates[i].Product)+":"+storedStates[i].QuotaKey] = storedStates[i].GraceStartedAt
	}

	buildEnforcement := func(prod entities.ProductSlug, prodTier entities.EntitlementTier, q QuotaItem, hint string) ProductEnforcementSummary {
		st, _, gEnd, overCents := ComputeEnforcementTransition(
			entities.PaymentPlan(prodTier), team.AllowOverage, team.OverageSpendCapCents,
			q.Key, q.Used, q.Limit, graceByKey[string(prod)+":"+q.Key], now,
		)
		var gHours *int
		if gEnd != nil && st == entities.QuotaStateGrace {
			h := int(math.Ceil(time.Until(*gEnd).Hours()))
			if h < 0 {
				h = 0
			}
			gHours = &h
		}
		return ProductEnforcementSummary{
			Product:               prod,
			QuotaKey:              q.Key,
			Label:                 q.Label,
			State:                 st,
			Used:                  q.Used,
			Limit:                 q.Limit,
			Unit:                  q.Unit,
			Percent:               q.Percent,
			GraceExpiresAt:        gEnd,
			GraceHoursRemaining:   gHours,
			EstimatedOverageCents: overCents,
			TopConsumerHint:       hint,
			BehaviorSummary:       DescribeEnforcementBehavior(prod, st),
		}
	}

	monQuota := buildQuotaItem("monitors", "Active Monitors", float64(monitorCount), monitorLimit, "monitors", nil)
	logQuota := buildQuotaItem("ingestion_gb", "Log Ingestion", logUsedGB, logLimitGB, "GB", projectMonthlyUsage(logUsedGB, cycle))
	agentQuota := buildQuotaItem("managed_investigations", "Managed AI Investigations", agentUsed, agentLimit, "runs", projectMonthlyUsage(agentUsed, cycle))
	agentTokenQuota := buildQuotaItem("monthly_tokens", "Monthly LLM Tokens", float64(agg.TotalTokens), float64(entities.AgentMonthlyTokenLimit(agentEnt.Tier)), "tokens", projectMonthlyUsage(float64(agg.TotalTokens), cycle))
	agentTriggerQuota := buildQuotaItem("trigger_rules", "Active Trigger Rules", float64(activeTriggerRules), float64(entities.AgentTriggerRuleLimit(agentEnt.Tier)), "rules", nil)
	pantoQuota := buildQuotaItem("indexed_products", "Indexed Projects", pantoUsed, pantoLimit, "projects", nil)
	pantoRepoQuota := buildQuotaItem("indexed_repos", "Indexed Repositories", float64(pantoRepos), float64(entities.PantomathRepoLimit(pantoEnt.Tier)), "repos", nil)
	pantoChunkQuota := buildQuotaItem("vector_chunks", "Graph Vector Chunks", float64(pantoVectorChunks), float64(entities.PantomathVectorChunkLimit(pantoEnt.Tier)), "chunks", nil)

	topLogHint := ""
	if len(topLogServices) > 0 {
		topLogHint = fmt.Sprintf("Top service: %s (%.1f%%)", topLogServices[0].ServiceName, topLogServices[0].SharePct)
	}
	enforcement := []ProductEnforcementSummary{
		buildEnforcement(entities.ProductMonitoring, monEnt.Tier, monQuota, ""),
		buildEnforcement(entities.ProductLogSearch, logEnt.Tier, logQuota, topLogHint),
		buildEnforcement(entities.ProductManagedAgent, agentEnt.Tier, agentQuota, ""),
		buildEnforcement(entities.ProductManagedAgent, agentEnt.Tier, agentTokenQuota, ""),
		buildEnforcement(entities.ProductPantomath, pantoEnt.Tier, pantoQuota, ""),
		buildEnforcement(entities.ProductPantomath, pantoEnt.Tier, pantoRepoQuota, ""),
		buildEnforcement(entities.ProductPantomath, pantoEnt.Tier, pantoChunkQuota, ""),
	}
	totalOverageCents := 0
	for _, e := range enforcement {
		totalOverageCents += e.EstimatedOverageCents
	}

	resp := &TeamUsageResponse{
		TeamID:       teamID,
		Plan:         string(team.PaymentPlan),
		RangeStart:   from,
		RangeEnd:     to,
		BillingCycle: cycle,
		Overage: OverageSettings{
			AllowOverage:          team.AllowOverage,
			OverageSpendCapCents:  team.OverageSpendCapCents,
			EstimatedOverageCents: totalOverageCents,
			Eligible:              hasAnyPaidProduct,
		},
		Enforcement: enforcement,
		Products: ProductsUsage{
			Monitoring: MonitoringUsage{
				Tier:             monEnt.Tier,
				Enabled:          monEnt.Enabled,
				RetentionDays:    team.EffectiveMonitoringRetentionDays(monEnt.Tier),
				MaxRetentionDays: entities.MaxMonitoringRetentionDays(monEnt.Tier),
				Quotas: []QuotaItem{
					monQuota,
					buildQuotaItem("status_pages", "Status Pages", float64(statusPageCount), statusPageLimit, "pages", nil),
					buildQuotaItem("escalation_policies", "Escalation Policies", float64(escalationPolicyCount), escalationLimit, "policies", nil),
				},
				ProbeExecutions:       totalProbes,
				ActiveHeartbeats:      heartbeatCount,
				NotificationsSent:     notificationsSent,
				IncidentsOpened:       incidentsOpened,
				StatusPageSubscribers: statusPageSubscribers,
			},
			LogSearch: LogSearchUsage{
				Tier:             logEnt.Tier,
				Enabled:          logEnt.Enabled,
				RetentionDays:    team.EffectiveLogRetentionDays(logEnt.Tier),
				MaxRetentionDays: entities.MaxLogRetentionDays(logEnt.Tier),
				Quotas: []QuotaItem{
					logQuota,
				},
				EventsIngested:             logEventsIngested,
				BytesIngested:              logBytesIngested,
				ActiveServices:             activeLogServices,
				TriggerRules:               logTriggerRules,
				LogTriggeredInvestigations: logTriggeredInv,
			},
			ManagedAgent: ManagedAgentUsage{
				Tier:             agentEnt.Tier,
				Enabled:          agentEnt.Enabled,
				RetentionDays:    team.EffectiveAgentRetentionDays(agentEnt.Tier),
				MaxRetentionDays: entities.MaxAgentRetentionDays(agentEnt.Tier),
				Quotas: []QuotaItem{
					agentQuota,
					agentTokenQuota,
					agentTriggerQuota,
				},
				ManagedRuns:           managedRuns,
				ByoaRuns:              byoaRuns,
				TokensUsed:            agg.TotalTokens,
				AvgDurationMs:         int64(math.Round(agg.AvgDuration)),
				MCPCalls:              mcpCallsTotal,
				RemediationsSuggested: remediationsSuggested,
				RemediationsExecuted:  remediationsExecuted,
				ActiveTriggerRules:    activeTriggerRules,
			},
			Pantomath: PantomathUsage{
				Tier:    pantoEnt.Tier,
				Enabled: pantoEnt.Enabled,
				Quotas: []QuotaItem{
					pantoQuota,
					pantoRepoQuota,
					pantoChunkQuota,
				},
				LinkedRepositories:               pantoRepos,
				VectorChunks:                     pantoVectorChunks,
				GraphEdges:                       pantoGraphEdges,
				QueriesExecuted:                  pantoTotalQueries,
				PantomathTriggeredInvestigations: pantoTriggeredInv,
				MCPCalls:                         pantoMCPCalls,
			},
			Traces: TracesUsage{
				Tier:           tracesEnt.Tier,
				Enabled:        tracesEnt.Enabled,
				Quotas:         []QuotaItem{tracesQuota},
				SpansIngested:  tracesSpans,
				TracesIngested: tracesCount,
				ErrorSpans:     tracesErrors,
				ActiveServices: tracesServices,
			},
			Incidents: IncidentsUsage{
				Tier:               incEnt.Tier,
				Enabled:            incEnt.Enabled,
				Quotas:             []QuotaItem{incQuota},
				IncidentsTotal:     incTotal,
				OpenIncidents:      incOpen,
				Schedules:          incSchedules,
				EscalationPolicies: incPolicies,
				Postmortems:        incPostmortems,
			},
			Runbooks: RunbooksUsage{
				Tier:                rbEnt.Tier,
				Enabled:             rbEnt.Enabled,
				Quotas:              []QuotaItem{rbQuota},
				RunbooksTotal:       rbTotal,
				ExecutionsTotal:     rbExecs,
				PendingApprovals:    rbPending,
				SucceededExecutions: rbSucceeded,
			},
			Changes: ChangesUsage{
				Tier:              chEnt.Tier,
				Enabled:           chEnt.Enabled,
				Quotas:            []QuotaItem{chQuota},
				ChangesTotal:      chTotal,
				ProductionDeploys: chProd,
				HighRiskChanges:   chHighRisk,
				Rollbacks:         chRollbacks,
			},
			Clusters: ClustersUsage{
				Tier:       clEnt.Tier,
				Enabled:    clEnt.Enabled,
				Quotas:     []QuotaItem{clQuota},
				Clusters:   clClusters,
				Nodes:      clNodes,
				Pods:       clPods,
				OpenIssues: clOpenIssues,
			},
			LLM: LLMUsage{
				Tier:     llmEnt.Tier,
				Enabled:  llmEnt.Enabled,
				Quotas:   []QuotaItem{llmQuota},
				Requests: llmReqs,
				Tokens:   llmTokens,
				Policies: llmPolicies,
			},
			FinOps: FinOpsUsage{
				Tier:            finEnt.Tier,
				Enabled:         finEnt.Enabled,
				Quotas:          []QuotaItem{finQuota},
				TrackedServices: finServices,
				OpenAnomalies:   finAnomalies,
			},
			Security: SecurityUsage{
				Tier:              secEnt.Tier,
				Enabled:           secEnt.Enabled,
				Quotas:            []QuotaItem{secQuota},
				Findings:          secFindings,
				OpenFindings:      secOpen,
				CriticalReachable: secCritReachable,
			},
		},
		Platform: PlatformUsage{
			TeamSeats:           buildQuotaItem("team_seats", "Team Seats", float64(activeMembers+pendingInvitations), seatLimit, "seats", nil),
			ActiveMembers:       activeMembers,
			PendingInvitations:  pendingInvitations,
			ServiceCatalogCount: serviceCatalogCount,
			ActiveAPIKeys:       activeAPIKeys,
			ReportsGenerated:    reportsGenerated,
		},
		Timeseries: timeseries,
		TopConsumers: TopConsumers{
			Monitors:          topMonitors,
			LogServices:       topLogServices,
			PantomathProducts: topPantoProducts,
			AgentTriggers:     topTriggers,
			Services:          topServices,
		},
		UpstreamErrors: upstreamErrors,
	}

	return resp, nil
}

func (s *serviceImpl) UpdateOverageSettings(
	ctx context.Context,
	teamID uint,
	allowOverage bool,
	spendCapCents *int,
) (*OverageSettings, error) {
	var team entities.Team
	if err := s.db.WithContext(ctx).First(&team, teamID).Error; err != nil {
		return nil, err
	}
	if s.db.Migrator().HasTable(&entities.TeamEntitlement{}) {
		_ = s.db.WithContext(ctx).Where("team_id = ?", teamID).Find(&team.Entitlements).Error
	}
	isPaid := team.HasPaidProduct() || isPlatformAdminTeam(ctx, s.db, teamID)
	if allowOverage && !isPaid {
		return nil, fmt.Errorf("pay-as-you-go overages require at least one paid product plan (Pro or Scale)")
	}
	if spendCapCents != nil && *spendCapCents <= 0 {
		spendCapCents = nil
	}
	if err := s.db.WithContext(ctx).Model(&entities.Team{}).Where("id = ?", teamID).Updates(map[string]interface{}{
		"allow_overage":           allowOverage,
		"overage_spend_cap_cents": spendCapCents,
	}).Error; err != nil {
		return nil, err
	}
	return &OverageSettings{
		AllowOverage:         allowOverage,
		OverageSpendCapCents: spendCapCents,
		Eligible:             isPaid,
	}, nil
}

func (s *serviceImpl) resolveLogSearchTier(ctx context.Context, team *entities.Team) entities.EntitlementTier {
	if isPlatformAdminTeam(ctx, s.db, team.ID) {
		return entities.EntitlementTierEnterprise
	}
	tier := team.MaxEntitlementTier()
	var ent entities.TeamEntitlement
	if err := s.db.WithContext(ctx).Where("team_id = ? AND product = ?", team.ID, entities.ProductLogSearch).First(&ent).Error; err == nil {
		if entities.TierRank(ent.Tier) > entities.TierRank(tier) {
			tier = entities.NormalizeTier(string(ent.Tier))
		}
	}
	return tier
}

func buildLogSettingsResponse(team *entities.Team, tier entities.EntitlementTier) *LogSettings {
	patterns := team.LogRedactCustomPatterns
	if patterns == nil {
		patterns = []string{}
	}
	return &LogSettings{
		RetentionDays:               team.EffectiveLogRetentionDays(tier),
		DefaultRetentionDays:        entities.DefaultLogRetentionDays(tier),
		MaxRetentionDays:            entities.MaxLogRetentionDays(tier),
		ColdRetentionDays:           team.EffectiveLogColdRetentionDays(tier),
		MaxColdSpilloverBytesPerDay: entities.MaxLogColdSpilloverBytesPerDay(tier),
		Tier:                        tier,
		CanCustomizeRetention:       tier == entities.EntitlementTierEnterprise,
		RedactPII:                   team.IsLogRedactPII(),
		RedactCustomPatterns:        patterns,
		DropDebug:                   team.LogDropDebug,
		DropHealthchecks:            team.LogDropHealthchecks,
	}
}

func (s *serviceImpl) GetLogSettings(ctx context.Context, teamID uint) (*LogSettings, error) {
	var team entities.Team
	if err := s.db.WithContext(ctx).First(&team, teamID).Error; err != nil {
		return nil, err
	}
	tier := s.resolveLogSearchTier(ctx, &team)
	return buildLogSettingsResponse(&team, tier), nil
}

func (s *serviceImpl) UpdateLogSettings(ctx context.Context, teamID uint, input UpdateLogSettingsInput) (*LogSettings, error) {
	var team entities.Team
	if err := s.db.WithContext(ctx).First(&team, teamID).Error; err != nil {
		return nil, err
	}
	tier := s.resolveLogSearchTier(ctx, &team)
	maxDays := entities.MaxLogRetentionDays(tier)
	maxColdDays := maxDays
	if maxColdDays < 14 {
		maxColdDays = 14
	}

	updates := map[string]interface{}{}
	if input.RetentionDays != nil {
		days := *input.RetentionDays
		if days <= 0 {
			updates["log_retention_days"] = nil
			team.LogRetentionDays = nil
		} else {
			if days > maxDays {
				return nil, fmt.Errorf("custom retention of %d days exceeds your %s plan maximum of %d days — upgrade Log Search to unlock longer retention", days, tier, maxDays)
			}
			updates["log_retention_days"] = days
			team.LogRetentionDays = &days
		}
	}
	if input.ColdRetentionDays != nil {
		days := *input.ColdRetentionDays
		if days <= 0 {
			updates["log_cold_retention_days"] = nil
			team.LogColdRetentionDays = nil
		} else {
			if days > maxColdDays {
				return nil, fmt.Errorf("cold storage retention of %d days exceeds your %s plan maximum of %d days", days, tier, maxColdDays)
			}
			updates["log_cold_retention_days"] = days
			team.LogColdRetentionDays = &days
		}
	}
	if input.RedactPII != nil {
		val := *input.RedactPII
		updates["log_redact_pii"] = val
		team.LogRedactPII = &val
	}
	if input.RedactCustomPatterns != nil {
		cleaned := make([]string, 0, len(*input.RedactCustomPatterns))
		for _, p := range *input.RedactCustomPatterns {
			trimmed := strings.TrimSpace(p)
			if trimmed != "" && len(trimmed) <= 256 && len(cleaned) < 25 {
				cleaned = append(cleaned, trimmed)
			}
		}
		rawJSON, _ := json.Marshal(cleaned)
		updates["log_redact_custom_patterns"] = string(rawJSON)
		team.LogRedactCustomPatterns = cleaned
	}
	if input.DropDebug != nil {
		updates["log_drop_debug"] = *input.DropDebug
		team.LogDropDebug = *input.DropDebug
	}
	if input.DropHealthchecks != nil {
		updates["log_drop_healthchecks"] = *input.DropHealthchecks
		team.LogDropHealthchecks = *input.DropHealthchecks
	}

	if len(updates) > 0 {
		if err := s.db.WithContext(ctx).Model(&entities.Team{}).Where("id = ?", teamID).Updates(updates).Error; err != nil {
			return nil, err
		}
	}

	return buildLogSettingsResponse(&team, tier), nil
}

func (s *serviceImpl) resolveProductTier(ctx context.Context, team *entities.Team, product entities.ProductSlug) entities.EntitlementTier {
	if isPlatformAdminTeam(ctx, s.db, team.ID) {
		return entities.EntitlementTierScale
	}
	var ent entities.TeamEntitlement
	if err := s.db.WithContext(ctx).Where("team_id = ? AND product = ?", team.ID, product).First(&ent).Error; err == nil {
		return entities.NormalizeProductTier(string(ent.Tier))
	}
	return team.EffectiveProductTier(product)
}

func buildRetentionSettingsResponse(
	team *entities.Team,
	monTier entities.EntitlementTier,
	logTier entities.EntitlementTier,
	agentTier entities.EntitlementTier,
) *TeamRetentionSettings {
	coldDays := team.EffectiveLogColdRetentionDays(logTier)
	maxCold := entities.MaxLogRetentionDays(logTier)
	if maxCold < 14 {
		maxCold = 14
	}
	return &TeamRetentionSettings{
		Monitoring: ProductRetentionPolicy{
			RetentionDays:        team.EffectiveMonitoringRetentionDays(monTier),
			DefaultRetentionDays: entities.DefaultMonitoringRetentionDays(monTier),
			MaxRetentionDays:     entities.MaxMonitoringRetentionDays(monTier),
			Tier:                 monTier,
		},
		LogSearch: ProductRetentionPolicy{
			RetentionDays:        team.EffectiveLogRetentionDays(logTier),
			DefaultRetentionDays: entities.DefaultLogRetentionDays(logTier),
			MaxRetentionDays:     entities.MaxLogRetentionDays(logTier),
			ColdRetentionDays:    &coldDays,
			MaxColdRetentionDays: &maxCold,
			Tier:                 logTier,
		},
		ManagedAgent: ProductRetentionPolicy{
			RetentionDays:        team.EffectiveAgentRetentionDays(agentTier),
			DefaultRetentionDays: entities.DefaultAgentRetentionDays(agentTier),
			MaxRetentionDays:     entities.MaxAgentRetentionDays(agentTier),
			Tier:                 agentTier,
		},
	}
}

func (s *serviceImpl) GetRetentionSettings(ctx context.Context, teamID uint) (*TeamRetentionSettings, error) {
	var team entities.Team
	if err := s.db.WithContext(ctx).First(&team, teamID).Error; err != nil {
		return nil, err
	}
	monTier := s.resolveProductTier(ctx, &team, entities.ProductMonitoring)
	logTier := s.resolveProductTier(ctx, &team, entities.ProductLogSearch)
	agentTier := s.resolveProductTier(ctx, &team, entities.ProductManagedAgent)
	return buildRetentionSettingsResponse(&team, monTier, logTier, agentTier), nil
}

func (s *serviceImpl) UpdateRetentionSettings(ctx context.Context, teamID uint, input UpdateRetentionSettingsInput) (*TeamRetentionSettings, error) {
	var team entities.Team
	if err := s.db.WithContext(ctx).First(&team, teamID).Error; err != nil {
		return nil, err
	}
	monTier := s.resolveProductTier(ctx, &team, entities.ProductMonitoring)
	logTier := s.resolveProductTier(ctx, &team, entities.ProductLogSearch)
	agentTier := s.resolveProductTier(ctx, &team, entities.ProductManagedAgent)

	updates := map[string]interface{}{}

	if input.MonitoringRetentionDays != nil {
		days := *input.MonitoringRetentionDays
		maxDays := entities.MaxMonitoringRetentionDays(monTier)
		if days <= 0 {
			updates["monitoring_retention_days"] = nil
			team.MonitoringRetentionDays = nil
		} else {
			if days > maxDays {
				return nil, fmt.Errorf("monitoring retention of %d days exceeds your %s plan maximum of %d days — upgrade Monitoring to unlock longer retention", days, monTier, maxDays)
			}
			updates["monitoring_retention_days"] = days
			team.MonitoringRetentionDays = &days
		}
	}

	if input.LogRetentionDays != nil {
		days := *input.LogRetentionDays
		maxDays := entities.MaxLogRetentionDays(logTier)
		if days <= 0 {
			updates["log_retention_days"] = nil
			team.LogRetentionDays = nil
		} else {
			if days > maxDays {
				return nil, fmt.Errorf("log retention of %d days exceeds your %s plan maximum of %d days — upgrade Log Search to unlock longer retention", days, logTier, maxDays)
			}
			updates["log_retention_days"] = days
			team.LogRetentionDays = &days
		}
	}

	if input.LogColdRetentionDays != nil {
		days := *input.LogColdRetentionDays
		maxColdDays := entities.MaxLogRetentionDays(logTier)
		if maxColdDays < 14 {
			maxColdDays = 14
		}
		if days <= 0 {
			updates["log_cold_retention_days"] = nil
			team.LogColdRetentionDays = nil
		} else {
			if days > maxColdDays {
				return nil, fmt.Errorf("cold storage retention of %d days exceeds your %s plan maximum of %d days — upgrade Log Search to unlock longer retention", days, logTier, maxColdDays)
			}
			updates["log_cold_retention_days"] = days
			team.LogColdRetentionDays = &days
		}
	}

	if input.AgentRetentionDays != nil {
		days := *input.AgentRetentionDays
		maxDays := entities.MaxAgentRetentionDays(agentTier)
		if days <= 0 {
			updates["agent_retention_days"] = nil
			team.AgentRetentionDays = nil
		} else {
			if days > maxDays {
				return nil, fmt.Errorf("autonomous agent retention of %d days exceeds your %s plan maximum of %d days — upgrade Autonomous Agents to unlock longer retention", days, agentTier, maxDays)
			}
			updates["agent_retention_days"] = days
			team.AgentRetentionDays = &days
		}
	}

	if len(updates) > 0 {
		if err := s.db.WithContext(ctx).Model(&entities.Team{}).Where("id = ?", teamID).Updates(updates).Error; err != nil {
			return nil, err
		}
	}

	return buildRetentionSettingsResponse(&team, monTier, logTier, agentTier), nil
}
