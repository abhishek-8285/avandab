package fota

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"

	"github.com/google/uuid"
)

func newID() string { return uuid.NewString() }

// Options tunes a Service. Zero values keep the defaults.
type Options struct {
	// RolloutBucket overrides rollout bucketing in tests; it must return
	// 0..99 for a campaign+device pair.
	RolloutBucket func(campaignID, deviceID string) int
}

// Service owns release, campaign and job lifecycle rules.
type Service struct {
	repo *Repository
	opt  Options
}

func NewService(db *sql.DB, opts ...Options) *Service {
	s := &Service{repo: NewRepository(db)}
	if len(opts) > 0 {
		s.opt = opts[0]
	}
	return s
}

// ReleaseInput registers a firmware package.
type ReleaseInput struct {
	TenantID       string
	DeviceModel    string
	Version        string
	PackageURL     string
	ChecksumSHA256 string
	PackageBytes   int64
	ReleaseNotes   string
	Mandatory      bool
	CreatedBy      string
}

// CampaignInput targets a release at a device population.
type CampaignInput struct {
	TenantID       string
	Name           string
	ReleaseID      string
	DeviceModel    string
	RolloutPercent *int
	TargetJSON     string
	ScheduledAt    string
	CreatedBy      string
}

// ProgressInput is a device-reported job update.
type ProgressInput struct {
	TenantID    string
	DeviceID    string
	JobID       string
	Status      string
	ProgressPct int
	Message     string
	Details     string
}

func requireTenant(tenantID string) (string, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return "", ErrTenantRequired
	}
	return tenantID, nil
}

func (s *Service) CreateRelease(ctx context.Context, in ReleaseInput) (Release, error) {
	tenantID, err := requireTenant(in.TenantID)
	if err != nil {
		return Release{}, err
	}
	model := strings.TrimSpace(in.DeviceModel)
	version := strings.TrimSpace(in.Version)
	checksum := strings.TrimSpace(in.ChecksumSHA256)
	if model == "" || version == "" {
		return Release{}, fmt.Errorf("%w: device_model and version required", ErrValidation)
	}
	if checksum == "" {
		return Release{}, ErrChecksumRequired
	}
	if in.PackageBytes < 0 {
		return Release{}, fmt.Errorf("%w: package_bytes must be >= 0", ErrValidation)
	}
	return s.repo.CreateRelease(ctx, Release{
		ID:             "fw_" + newID(),
		TenantID:       tenantID,
		DeviceModel:    model,
		Version:        version,
		PackageURL:     strings.TrimSpace(in.PackageURL),
		ChecksumSHA256: checksum,
		PackageBytes:   in.PackageBytes,
		ReleaseNotes:   in.ReleaseNotes,
		Mandatory:      in.Mandatory,
		CreatedBy:      in.CreatedBy,
	})
}

func (s *Service) PublishRelease(ctx context.Context, tenantID, id string) (Release, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Release{}, err
	}
	rel, err := s.repo.GetRelease(ctx, tenantID, id)
	if err != nil {
		return Release{}, err
	}
	if rel.Status != ReleaseDraft {
		return Release{}, fmt.Errorf("%w: release is %s", ErrValidation, rel.Status)
	}
	if err := s.repo.SetReleaseStatus(ctx, tenantID, id, ReleaseDraft, ReleasePublished); err != nil {
		return Release{}, err
	}
	return s.repo.GetRelease(ctx, tenantID, id)
}

func (s *Service) RevokeRelease(ctx context.Context, tenantID, id string) (Release, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Release{}, err
	}
	rel, err := s.repo.GetRelease(ctx, tenantID, id)
	if err != nil {
		return Release{}, err
	}
	if rel.Status != ReleasePublished {
		return Release{}, fmt.Errorf("%w: release is %s", ErrValidation, rel.Status)
	}
	if err := s.repo.SetReleaseStatus(ctx, tenantID, id, ReleasePublished, ReleaseRevoked); err != nil {
		return Release{}, err
	}
	return s.repo.GetRelease(ctx, tenantID, id)
}

func (s *Service) GetRelease(ctx context.Context, tenantID, id string) (Release, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Release{}, err
	}
	return s.repo.GetRelease(ctx, tenantID, id)
}

func (s *Service) ListReleases(ctx context.Context, tenantID string, limit int) ([]Release, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	return s.repo.ListReleases(ctx, tenantID, limit)
}

func (s *Service) CreateCampaign(ctx context.Context, in CampaignInput) (Campaign, error) {
	tenantID, err := requireTenant(in.TenantID)
	if err != nil {
		return Campaign{}, err
	}
	name := strings.TrimSpace(in.Name)
	releaseID := strings.TrimSpace(in.ReleaseID)
	if name == "" || releaseID == "" {
		return Campaign{}, fmt.Errorf("%w: name and release_id required", ErrValidation)
	}
	release, err := s.repo.GetRelease(ctx, tenantID, releaseID)
	if err != nil {
		return Campaign{}, err
	}
	model := strings.TrimSpace(in.DeviceModel)
	if model == "" {
		model = release.DeviceModel
	}
	rollout := 100
	if in.RolloutPercent != nil {
		rollout = *in.RolloutPercent
	}
	if rollout < 0 || rollout > 100 {
		return Campaign{}, fmt.Errorf("%w: rollout_percent must be 0..100", ErrValidation)
	}
	target := strings.TrimSpace(in.TargetJSON)
	if target == "" {
		target = "{}"
	}
	var filter TargetFilter
	if err := json.Unmarshal([]byte(target), &filter); err != nil {
		return Campaign{}, fmt.Errorf("%w: target_json: %v", ErrValidation, err)
	}
	return s.repo.CreateCampaign(ctx, Campaign{
		ID:             "fota_camp_" + newID(),
		TenantID:       tenantID,
		Name:           name,
		ReleaseID:      releaseID,
		DeviceModel:    model,
		RolloutPercent: rollout,
		TargetJSON:     target,
		ScheduledAt:    strings.TrimSpace(in.ScheduledAt),
		CreatedBy:      in.CreatedBy,
	})
}

func (s *Service) GetCampaign(ctx context.Context, tenantID, id string) (Campaign, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Campaign{}, err
	}
	return s.repo.GetCampaign(ctx, tenantID, id)
}

func (s *Service) ListCampaigns(ctx context.Context, tenantID string, limit int) ([]Campaign, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	return s.repo.ListCampaigns(ctx, tenantID, limit)
}

// StartCampaign activates a campaign and materializes its device jobs.
func (s *Service) StartCampaign(ctx context.Context, tenantID, id string) (Campaign, int, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Campaign{}, 0, err
	}
	c, err := s.repo.GetCampaign(ctx, tenantID, id)
	if err != nil {
		return Campaign{}, 0, err
	}
	switch c.Status {
	case CampaignActive:
	case CampaignDraft, CampaignScheduled, CampaignPaused:
		if err := s.repo.SetCampaignStatus(ctx, tenantID, id, c.Status, CampaignActive); err != nil {
			return Campaign{}, 0, err
		}
	default:
		return Campaign{}, 0, fmt.Errorf("%w: campaign is %s", ErrValidation, c.Status)
	}
	created, err := s.GenerateJobs(ctx, tenantID, id)
	if err != nil {
		return Campaign{}, 0, err
	}
	c, err = s.repo.GetCampaign(ctx, tenantID, id)
	return c, created, err
}

// PauseCampaign stops new dispatches; existing jobs keep their state.
func (s *Service) PauseCampaign(ctx context.Context, tenantID, id string) (Campaign, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Campaign{}, err
	}
	c, err := s.repo.GetCampaign(ctx, tenantID, id)
	if err != nil {
		return Campaign{}, err
	}
	if c.Status != CampaignActive {
		return Campaign{}, fmt.Errorf("%w: campaign is %s", ErrValidation, c.Status)
	}
	if err := s.repo.SetCampaignStatus(ctx, tenantID, id, CampaignActive, CampaignPaused); err != nil {
		return Campaign{}, err
	}
	return s.repo.GetCampaign(ctx, tenantID, id)
}

// GenerateJobs creates at most one job per (campaign, device) for devices
// matching the campaign filter and rollout bucket. Calling it twice is safe.
func (s *Service) GenerateJobs(ctx context.Context, tenantID, campaignID string) (int, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return 0, err
	}
	c, err := s.repo.GetCampaign(ctx, tenantID, campaignID)
	if err != nil {
		return 0, err
	}
	release, err := s.repo.GetRelease(ctx, tenantID, c.ReleaseID)
	if err != nil {
		return 0, err
	}
	model := c.DeviceModel
	if model == "" {
		model = release.DeviceModel
	}
	var filter TargetFilter
	if strings.TrimSpace(c.TargetJSON) != "" {
		if err := json.Unmarshal([]byte(c.TargetJSON), &filter); err != nil {
			return 0, fmt.Errorf("%w: target_json: %v", ErrValidation, err)
		}
	}
	devices, err := s.repo.ListDevicesForModel(ctx, tenantID, model)
	if err != nil {
		return 0, err
	}
	created := 0
	for _, d := range devices {
		if !filter.matches(d) {
			continue
		}
		if !s.inRollout(c.ID, d.ID, c.RolloutPercent) {
			continue
		}
		ok, err := s.repo.InsertJobIfMissing(ctx, Job{
			ID:          "fota_job_" + newID(),
			TenantID:    tenantID,
			CampaignID:  c.ID,
			DeviceID:    d.ID,
			VehicleID:   d.VehicleID,
			FromVersion: d.FirmwareVersion,
			ToVersion:   release.Version,
		})
		if err != nil {
			return created, err
		}
		if ok {
			created++
		}
	}
	return created, nil
}

func (f TargetFilter) matches(d DeviceSnapshot) bool {
	if f.Status != "" && d.Status != f.Status {
		return false
	}
	if f.DeviceType != "" && d.DeviceType != f.DeviceType {
		return false
	}
	if len(f.VehicleIDs) > 0 {
		found := false
		for _, v := range f.VehicleIDs {
			if v == d.VehicleID {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func rolloutBucket(campaignID, deviceID string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(campaignID + "|" + deviceID))
	return int(h.Sum32() % 100)
}

func (s *Service) inRollout(campaignID, deviceID string, percent int) bool {
	switch {
	case percent <= 0:
		return false
	case percent >= 100:
		return true
	}
	bucket := rolloutBucket(campaignID, deviceID)
	if s.opt.RolloutBucket != nil {
		bucket = s.opt.RolloutBucket(campaignID, deviceID)
	}
	return bucket < percent
}

// ValidDeviceStatus reports whether a device may report this status.
func ValidDeviceStatus(status string) bool {
	switch status {
	case JobDownloading, JobReady, JobInstalling, JobRebooting, JobSuccess, JobFailed, JobRolledBack:
		return true
	}
	return false
}

func (s *Service) ReportProgress(ctx context.Context, in ProgressInput) (Job, error) {
	tenantID, err := requireTenant(in.TenantID)
	if err != nil {
		return Job{}, err
	}
	if strings.TrimSpace(in.DeviceID) == "" {
		return Job{}, fmt.Errorf("%w: device_id required", ErrValidation)
	}
	if in.ProgressPct < 0 || in.ProgressPct > 100 {
		return Job{}, fmt.Errorf("%w: progress_pct must be 0..100", ErrValidation)
	}
	to := strings.ToUpper(strings.TrimSpace(in.Status))
	if !ValidDeviceStatus(to) {
		return Job{}, fmt.Errorf("%w: unsupported device status %q", ErrValidation, in.Status)
	}
	job, err := s.repo.GetJob(ctx, tenantID, in.JobID)
	if err != nil {
		return Job{}, err
	}
	if job.DeviceID != in.DeviceID {
		return Job{}, ErrNotFound
	}
	if job.Status == to {
		return job, nil
	}
	if !CanTransition(job.Status, to) {
		return Job{}, fmt.Errorf("%w: %s -> %s", ErrIllegalTransition, job.Status, to)
	}
	details := in.Details
	if strings.TrimSpace(details) == "" {
		details = "{}"
	}
	return s.repo.AdvanceJob(ctx, job, to, in.ProgressPct, in.Message, details, to == JobDownloading)
}

// FetchJobsForDevice returns a device's jobs and records the first fetch as
// the DISPATCHED ledger event (attempts increment once per dispatch).
func (s *Service) FetchJobsForDevice(ctx context.Context, tenantID, deviceID string) ([]Job, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	ok, err := s.repo.DeviceExists(ctx, tenantID, deviceID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	jobs, err := s.repo.ListJobsForDevice(ctx, tenantID, deviceID, 50)
	if err != nil {
		return nil, err
	}
	dispatched := false
	for _, j := range jobs {
		if j.Status == JobPending && j.Attempts == 0 {
			ok, err := s.repo.RecordDispatch(ctx, j)
			if err != nil {
				return nil, err
			}
			if ok {
				dispatched = true
			}
		}
	}
	if dispatched {
		return s.repo.ListJobsForDevice(ctx, tenantID, deviceID, 50)
	}
	return jobs, nil
}

func (s *Service) ListCampaignJobs(ctx context.Context, tenantID, campaignID string) ([]Job, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	if _, err := s.repo.GetCampaign(ctx, tenantID, campaignID); err != nil {
		return nil, err
	}
	return s.repo.ListCampaignJobs(ctx, tenantID, campaignID)
}

func (s *Service) GetJob(ctx context.Context, tenantID, id string) (Job, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Job{}, err
	}
	return s.repo.GetJob(ctx, tenantID, id)
}

func (s *Service) ListJobEvents(ctx context.Context, tenantID, jobID string) ([]JobEvent, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	if _, err := s.repo.GetJob(ctx, tenantID, jobID); err != nil {
		return nil, err
	}
	return s.repo.ListJobEvents(ctx, tenantID, jobID)
}

// Rollback validates that targetVersion is a published release for the same
// device model before moving the job to ROLLED_BACK.
func (s *Service) Rollback(ctx context.Context, tenantID, jobID, targetVersion string) (Job, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Job{}, err
	}
	targetVersion = strings.TrimSpace(targetVersion)
	if targetVersion == "" {
		return Job{}, fmt.Errorf("%w: target_version required", ErrValidation)
	}
	job, err := s.repo.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return Job{}, err
	}
	model, err := s.repo.DeviceModelForJob(ctx, tenantID, jobID)
	if err != nil {
		return Job{}, err
	}
	ok, err := s.repo.ReleaseExistsForModel(ctx, tenantID, model, targetVersion)
	if err != nil {
		return Job{}, err
	}
	if !ok {
		return Job{}, ErrRollbackTarget
	}
	if !CanTransition(job.Status, JobRolledBack) {
		return Job{}, fmt.Errorf("%w: %s -> %s", ErrIllegalTransition, job.Status, JobRolledBack)
	}
	details := fmt.Sprintf(`{"target_version":%q}`, targetVersion)
	return s.repo.AdvanceJob(ctx, job, JobRolledBack, job.ProgressPct, "rolled back to "+targetVersion, details, false)
}
