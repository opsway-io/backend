package changes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/opsway-io/backend/internal/entities"
	"gorm.io/gorm"
)

var ErrNotFound = errors.New("change not found")

// Input is a change reported by CI/CD, a person, or an agent.
type Input struct {
	ServiceName  string   `json:"serviceName"`
	Environment  string   `json:"environment"`
	Kind         string   `json:"kind"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Author       string   `json:"author"`
	Repository   string   `json:"repository"`
	CommitSHA    string   `json:"commitSha"`
	PRURL        string   `json:"prUrl"`
	Version      string   `json:"version"`
	Status       string   `json:"status"`
	FilesChanged int      `json:"filesChanged"`
	LinesChanged int      `json:"linesChanged"`
	BlastRadius  []string `json:"blastRadius"`
	OccurredAt   string   `json:"occurredAt"`
}

// FluxEvent is the body Flux's generic notification provider sends.
type FluxEvent struct {
	InvolvedObject struct {
		Kind      string `json:"kind"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
	} `json:"involvedObject"`
	Severity            string            `json:"severity"`
	Timestamp           string            `json:"timestamp"`
	Message             string            `json:"message"`
	Reason              string            `json:"reason"`
	Metadata            map[string]string `json:"metadata"`
	ReportingController string            `json:"reportingController"`
}

type ListFilter struct {
	Service     string
	Environment string
	Kind        string
	RiskLevel   string
	Limit       int
}

type Summary struct {
	TotalChanges      int64 `json:"totalChanges"`
	ProductionDeploys int64 `json:"productionDeploys"`
	HighRiskChanges   int64 `json:"highRiskChanges"`
	Rollbacks         int64 `json:"rollbacks"`
}

type Service interface {
	Record(ctx context.Context, teamID uint, in Input) (*entities.ChangeEvent, error)
	// RecordFlux records a Flux event. It returns a nil change when the event
	// is ignored (no object name, non-deployment object) and deduplicated=true
	// when it repeats the service's latest commit and status.
	RecordFlux(ctx context.Context, teamID uint, ev FluxEvent) (change *entities.ChangeEvent, deduplicated bool, err error)
	List(ctx context.Context, teamID uint, f ListFilter) ([]entities.ChangeEvent, error)
	Get(ctx context.Context, teamID, id uint) (*entities.ChangeEvent, error)
	MarkRolledBack(ctx context.Context, teamID, id uint) (*entities.ChangeEvent, error)
	Correlate(ctx context.Context, teamID uint, service string, around time.Time, windowMins int) ([]entities.ChangeEvent, error)
	Summary(ctx context.Context, teamID uint) (Summary, error)
}

type ServiceImpl struct {
	db *gorm.DB
}

func NewService(db *gorm.DB) Service {
	return &ServiceImpl{db: db}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (s *ServiceImpl) Record(ctx context.Context, teamID uint, in Input) (*entities.ChangeEvent, error) {
	if strings.TrimSpace(in.Title) == "" {
		return nil, fmt.Errorf("title is required")
	}
	occ := time.Now().UTC()
	if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(in.OccurredAt)); err == nil {
		occ = ts.UTC()
	}
	blast := in.BlastRadius
	if blast == nil {
		blast = []string{}
	}
	brBytes, _ := json.Marshal(blast)
	ev := entities.ChangeEvent{
		TeamID:          teamID,
		ServiceName:     firstNonEmpty(in.ServiceName, "platform"),
		Environment:     firstNonEmpty(strings.ToLower(in.Environment), "production"),
		Kind:            firstNonEmpty(strings.ToUpper(in.Kind), "DEPLOYMENT"),
		Title:           strings.TrimSpace(in.Title),
		Description:     strings.TrimSpace(in.Description),
		Author:          firstNonEmpty(in.Author, "ci-bot"),
		Repository:      strings.TrimSpace(in.Repository),
		CommitSHA:       strings.TrimSpace(in.CommitSHA),
		PRURL:           strings.TrimSpace(in.PRURL),
		Version:         strings.TrimSpace(in.Version),
		Status:          firstNonEmpty(strings.ToUpper(in.Status), "DEPLOYED"),
		FilesChanged:    in.FilesChanged,
		LinesChanged:    in.LinesChanged,
		BlastRadiusJSON: string(brBytes),
		BlastRadius:     blast,
		OccurredAt:      occ,
	}
	ev.ComputeRiskScore()
	if err := s.db.WithContext(ctx).Create(&ev).Error; err != nil {
		return nil, err
	}
	ev.Hydrate()
	return &ev, nil
}

func (s *ServiceImpl) RecordFlux(ctx context.Context, teamID uint, payload FluxEvent) (*entities.ChangeEvent, bool, error) {
	objName := strings.TrimSpace(payload.InvolvedObject.Name)
	objKind := strings.TrimSpace(payload.InvolvedObject.Kind)
	if objName == "" {
		return nil, false, nil
	}
	// Source and image-scanning objects reconcile constantly without deploying anything.
	if strings.EqualFold(objKind, "GitRepository") || strings.EqualFold(objKind, "ImageRepository") || strings.EqualFold(objKind, "ImagePolicy") {
		return nil, false, nil
	}

	kind := "DEPLOYMENT"
	switch objKind {
	case "HelmRelease":
		kind = "HELM_RELEASE"
	case "ImageUpdateAutomation":
		kind = "IMAGE_UPDATE"
	case "Kustomization":
		kind = "FLUX_SYNC"
	}

	status := "DEPLOYED"
	if strings.EqualFold(payload.Severity, "error") || strings.Contains(strings.ToLower(payload.Reason), "fail") {
		status = "FAILED"
	}

	rev := strings.TrimSpace(payload.Metadata["revision"])
	commitSHA := ""
	version := rev
	if idx := strings.Index(rev, "sha1:"); idx >= 0 {
		commitSHA = shortSHA(rev[idx+5:])
		version = rev[:idx+5] + commitSHA
	} else if idx := strings.Index(rev, "@"); idx >= 0 && idx+1 < len(rev) {
		commitSHA = shortSHA(rev[idx+1:])
	}

	// Skip no-op re-reconciliations of the commit and status already recorded.
	if commitSHA != "" {
		var latest entities.ChangeEvent
		if err := s.db.WithContext(ctx).
			Where("team_id = ? AND service_name = ?", teamID, objName).
			Order("occurred_at DESC, id DESC").
			First(&latest).Error; err == nil && latest.CommitSHA == commitSHA && latest.Status == status {
			latest.Hydrate()
			return &latest, true, nil
		}
	}

	title := fmt.Sprintf("Flux %s '%s' %s", firstNonEmpty(objKind, "Release"), objName, strings.ToLower(status))
	if commitSHA != "" {
		title = fmt.Sprintf("%s (%s)", title, commitSHA)
	}
	desc := strings.TrimSpace(payload.Message)
	if payload.Reason != "" && !strings.Contains(desc, payload.Reason) {
		if desc != "" {
			desc = fmt.Sprintf("[%s] %s", payload.Reason, desc)
		} else {
			desc = payload.Reason
		}
	}

	ev, err := s.Record(ctx, teamID, Input{
		ServiceName: objName,
		Environment: firstNonEmpty(payload.Metadata["cluster"], payload.Metadata["environment"], "production"),
		Kind:        kind,
		Title:       title,
		Description: desc,
		Author:      firstNonEmpty(payload.ReportingController, "flux-cd"),
		Repository:  payload.Metadata["repository"],
		CommitSHA:   commitSHA,
		Version:     version,
		Status:      status,
		BlastRadius: []string{objName},
		OccurredAt:  payload.Timestamp,
	})
	return ev, false, err
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func (s *ServiceImpl) List(ctx context.Context, teamID uint, f ListFilter) ([]entities.ChangeEvent, error) {
	q := s.db.WithContext(ctx).Where("team_id = ?", teamID)
	if svc := strings.TrimSpace(f.Service); svc != "" {
		q = q.Where("service_name = ?", svc)
	}
	if env := strings.TrimSpace(f.Environment); env != "" && !strings.EqualFold(env, "ALL") {
		q = q.Where("environment = ?", strings.ToLower(env))
	}
	if kind := strings.TrimSpace(f.Kind); kind != "" && !strings.EqualFold(kind, "ALL") {
		q = q.Where("kind = ?", strings.ToUpper(kind))
	}
	if risk := strings.TrimSpace(f.RiskLevel); risk != "" && !strings.EqualFold(risk, "ALL") {
		q = q.Where("risk_level = ?", strings.ToUpper(risk))
	}
	limit := f.Limit
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	var list []entities.ChangeEvent
	if err := q.Order("occurred_at DESC").Limit(limit).Find(&list).Error; err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Hydrate()
	}
	return list, nil
}

func (s *ServiceImpl) Get(ctx context.Context, teamID, id uint) (*entities.ChangeEvent, error) {
	var ev entities.ChangeEvent
	err := s.db.WithContext(ctx).Where("id = ? AND team_id = ?", id, teamID).First(&ev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	ev.Hydrate()
	return &ev, nil
}

// MarkRolledBack records that a change was rolled back. It does not roll
// anything back itself.
func (s *ServiceImpl) MarkRolledBack(ctx context.Context, teamID, id uint) (*entities.ChangeEvent, error) {
	ev, err := s.Get(ctx, teamID, id)
	if err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Model(&entities.ChangeEvent{}).Where("id = ?", ev.ID).Update("status", "ROLLED_BACK").Error; err != nil {
		return nil, err
	}
	ev.Status = "ROLLED_BACK"
	return ev, nil
}

// Correlate returns the riskiest changes from windowMins before around up to
// 15 minutes after it, optionally limited to a service or its blast radius.
func (s *ServiceImpl) Correlate(ctx context.Context, teamID uint, service string, around time.Time, windowMins int) ([]entities.ChangeEvent, error) {
	if windowMins <= 0 || windowMins > 1440 {
		windowMins = 120
	}
	from := around.Add(-time.Duration(windowMins) * time.Minute)
	to := around.Add(15 * time.Minute)
	q := s.db.WithContext(ctx).Where("team_id = ? AND occurred_at >= ? AND occurred_at <= ?", teamID, from, to)
	if service = strings.TrimSpace(service); service != "" {
		q = q.Where("service_name = ? OR blast_radius_json LIKE ?", service, "%\""+service+"\"%")
	}
	var list []entities.ChangeEvent
	if err := q.Order("risk_score DESC, occurred_at DESC").Limit(25).Find(&list).Error; err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Hydrate()
	}
	return list, nil
}

func (s *ServiceImpl) Summary(ctx context.Context, teamID uint) (Summary, error) {
	var sum Summary
	base := func() *gorm.DB {
		return s.db.WithContext(ctx).Model(&entities.ChangeEvent{}).Where("team_id = ?", teamID)
	}
	if err := base().Count(&sum.TotalChanges).Error; err != nil {
		return sum, err
	}
	base().Where("environment = ?", "production").Count(&sum.ProductionDeploys)
	base().Where("risk_level IN ?", []string{"HIGH", "CRITICAL"}).Count(&sum.HighRiskChanges)
	base().Where("status = ?", "ROLLED_BACK").Count(&sum.Rollbacks)
	return sum, nil
}
