package fota

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository is the tenant-scoped SQL layer for FOTA.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "duplicate key")
}

func nullToStr(ns sql.NullString) string {
	if ns.Valid {
		return ns.String
	}
	return ""
}

const releaseColumns = `id, tenant_id, device_model, version, package_url, checksum_sha256,
	package_bytes, release_notes, mandatory, status, published_at, created_by, created_at, updated_at`

func scanRelease(row interface{ Scan(...any) error }) (Release, error) {
	var rel Release
	var mandatory int
	var published, created, updated sql.NullString
	err := row.Scan(&rel.ID, &rel.TenantID, &rel.DeviceModel, &rel.Version, &rel.PackageURL,
		&rel.ChecksumSHA256, &rel.PackageBytes, &rel.ReleaseNotes, &mandatory, &rel.Status,
		&published, &rel.CreatedBy, &created, &updated)
	if err != nil {
		return Release{}, err
	}
	rel.Mandatory = mandatory == 1
	rel.PublishedAt = nullToStr(published)
	rel.CreatedAt = nullToStr(created)
	rel.UpdatedAt = nullToStr(updated)
	return rel, nil
}

func (r *Repository) CreateRelease(ctx context.Context, rel Release) (Release, error) {
	mandatory := 0
	if rel.Mandatory {
		mandatory = 1
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO firmware_releases
		(id, tenant_id, device_model, version, package_url, checksum_sha256, package_bytes,
		 release_notes, mandatory, status, created_by, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$12)`,
		rel.ID, rel.TenantID, rel.DeviceModel, rel.Version, rel.PackageURL, rel.ChecksumSHA256,
		rel.PackageBytes, rel.ReleaseNotes, mandatory, ReleaseDraft, rel.CreatedBy, time.Now().UTC())
	if isUniqueViolation(err) {
		return Release{}, fmt.Errorf("%w: release %s %s already exists", ErrValidation, rel.DeviceModel, rel.Version)
	}
	if err != nil {
		return Release{}, fmt.Errorf("insert firmware release: %w", err)
	}
	return r.GetRelease(ctx, rel.TenantID, rel.ID)
}

func (r *Repository) GetRelease(ctx context.Context, tenantID, id string) (Release, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM firmware_releases WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	rel, err := scanRelease(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Release{}, ErrNotFound
	}
	if err != nil {
		return Release{}, fmt.Errorf("load firmware release: %w", err)
	}
	return rel, nil
}

func (r *Repository) ListReleases(ctx context.Context, tenantID string, limit int) ([]Release, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+releaseColumns+` FROM firmware_releases
		WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("list firmware releases: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Release{}
	for rows.Next() {
		rel, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rel)
	}
	return out, rows.Err()
}

func (r *Repository) SetReleaseStatus(ctx context.Context, tenantID, id, from, to string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE firmware_releases
		SET status = $1, published_at = CASE WHEN $1 = 'PUBLISHED' THEN $2 ELSE published_at END,
		    updated_at = $2
		WHERE id = $3 AND tenant_id = $4 AND status = $5`,
		to, time.Now().UTC(), id, tenantID, from)
	if err != nil {
		return fmt.Errorf("update firmware release status: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

const campaignColumns = `id, tenant_id, name, release_id, device_model, status, rollout_percent,
	target_json, scheduled_at, started_at, completed_at, created_by, created_at, updated_at`

func scanCampaign(row interface{ Scan(...any) error }) (Campaign, error) {
	var c Campaign
	var scheduled, started, completed, created, updated sql.NullString
	err := row.Scan(&c.ID, &c.TenantID, &c.Name, &c.ReleaseID, &c.DeviceModel, &c.Status,
		&c.RolloutPercent, &c.TargetJSON, &scheduled, &started, &completed, &c.CreatedBy, &created, &updated)
	if err != nil {
		return Campaign{}, err
	}
	c.ScheduledAt = nullToStr(scheduled)
	c.StartedAt = nullToStr(started)
	c.CompletedAt = nullToStr(completed)
	c.CreatedAt = nullToStr(created)
	c.UpdatedAt = nullToStr(updated)
	return c, nil
}

func (r *Repository) CreateCampaign(ctx context.Context, c Campaign) (Campaign, error) {
	_, err := r.db.ExecContext(ctx, `INSERT INTO fota_campaigns
		(id, tenant_id, name, release_id, device_model, status, rollout_percent, target_json,
		 scheduled_at, created_by, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)`,
		c.ID, c.TenantID, c.Name, c.ReleaseID, c.DeviceModel, CampaignDraft, c.RolloutPercent,
		c.TargetJSON, nilOrTime(c.ScheduledAt), c.CreatedBy, time.Now().UTC())
	if err != nil {
		return Campaign{}, fmt.Errorf("insert fota campaign: %w", err)
	}
	return r.GetCampaign(ctx, c.TenantID, c.ID)
}

func nilOrTime(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

func (r *Repository) GetCampaign(ctx context.Context, tenantID, id string) (Campaign, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+campaignColumns+` FROM fota_campaigns WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	c, err := scanCampaign(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Campaign{}, ErrNotFound
	}
	if err != nil {
		return Campaign{}, fmt.Errorf("load fota campaign: %w", err)
	}
	return c, nil
}

func (r *Repository) ListCampaigns(ctx context.Context, tenantID string, limit int) ([]Campaign, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+campaignColumns+` FROM fota_campaigns
		WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("list fota campaigns: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Campaign{}
	for rows.Next() {
		c, err := scanCampaign(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *Repository) SetCampaignStatus(ctx context.Context, tenantID, id, from, to string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE fota_campaigns
		SET status = $1,
		    started_at = CASE WHEN $1 = 'ACTIVE' AND started_at IS NULL THEN $2 ELSE started_at END,
		    completed_at = CASE WHEN $1 = 'COMPLETED' THEN $2 ELSE completed_at END,
		    updated_at = $2
		WHERE id = $3 AND tenant_id = $4 AND status = $5`,
		to, time.Now().UTC(), id, tenantID, from)
	if err != nil {
		return fmt.Errorf("update fota campaign status: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeviceSnapshot is the subset of telemetry_devices a rollout targets.
type DeviceSnapshot struct {
	ID              string
	VehicleID       string
	FirmwareVersion string
	Status          string
	DeviceType      string
}

func (r *Repository) ListDevicesForModel(ctx context.Context, tenantID, deviceModel string) ([]DeviceSnapshot, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, COALESCE(vehicle_id,''), COALESCE(firmware_version,''), status, device_type
		FROM telemetry_devices WHERE tenant_id = $1 AND device_model = $2 ORDER BY id`, tenantID, deviceModel)
	if err != nil {
		return nil, fmt.Errorf("list rollout devices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []DeviceSnapshot{}
	for rows.Next() {
		var d DeviceSnapshot
		if err := rows.Scan(&d.ID, &d.VehicleID, &d.FirmwareVersion, &d.Status, &d.DeviceType); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *Repository) DeviceExists(ctx context.Context, tenantID, deviceID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM telemetry_devices WHERE id = $1 AND tenant_id = $2`, deviceID, tenantID).Scan(&n); err != nil {
		return false, fmt.Errorf("check device: %w", err)
	}
	return n > 0, nil
}

// InsertJobIfMissing enforces one job per (campaign, device); it reports
// whether a new row was created.
func (r *Repository) InsertJobIfMissing(ctx context.Context, j Job) (bool, error) {
	var vehicle any
	if j.VehicleID != "" {
		vehicle = j.VehicleID
	}
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `INSERT INTO fota_update_jobs
		(id, tenant_id, campaign_id, device_id, vehicle_id, from_version, to_version, status,
		 progress_pct, attempts, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,0,0,$9,$9)
		ON CONFLICT (campaign_id, device_id) DO NOTHING`,
		j.ID, j.TenantID, j.CampaignID, j.DeviceID, vehicle, j.FromVersion, j.ToVersion, JobPending, now)
	if err != nil {
		return false, fmt.Errorf("insert fota job: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const jobColumns = `id, tenant_id, campaign_id, device_id, COALESCE(vehicle_id,''), from_version,
	to_version, status, progress_pct, attempts, last_error, started_at, finished_at, created_at, updated_at`

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var started, finished, created, updated sql.NullString
	err := row.Scan(&j.ID, &j.TenantID, &j.CampaignID, &j.DeviceID, &j.VehicleID, &j.FromVersion,
		&j.ToVersion, &j.Status, &j.ProgressPct, &j.Attempts, &j.LastError, &started, &finished, &created, &updated)
	if err != nil {
		return Job{}, err
	}
	j.StartedAt = nullToStr(started)
	j.FinishedAt = nullToStr(finished)
	j.CreatedAt = nullToStr(created)
	j.UpdatedAt = nullToStr(updated)
	return j, nil
}

func (r *Repository) GetJob(ctx context.Context, tenantID, id string) (Job, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM fota_update_jobs WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("load fota job: %w", err)
	}
	return j, nil
}

func (r *Repository) ListJobsForDevice(ctx context.Context, tenantID, deviceID string, limit int) ([]Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	// Only hand out jobs whose rollout is live: a paused/completed campaign or
	// a revoked release must stop further device fetches.
	rows, err := r.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM fota_update_jobs
		WHERE tenant_id = $1 AND device_id = $2
		  AND campaign_id IN (
			SELECT c.id FROM fota_campaigns c
			JOIN firmware_releases rel ON rel.id = c.release_id AND rel.tenant_id = c.tenant_id
			WHERE c.tenant_id = $1 AND c.status = 'ACTIVE' AND rel.status = 'PUBLISHED')
		ORDER BY created_at DESC LIMIT $3`, tenantID, deviceID, limit)
	if err != nil {
		return nil, fmt.Errorf("list device fota jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (r *Repository) ListCampaignJobs(ctx context.Context, tenantID, campaignID string) ([]Job, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM fota_update_jobs
		WHERE tenant_id = $1 AND campaign_id = $2 ORDER BY created_at`, tenantID, campaignID)
	if err != nil {
		return nil, fmt.Errorf("list campaign jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// AdvanceJob applies one validated transition and appends its ledger event
// atomically. The WHERE status guard makes concurrent reports lose cleanly.
func (r *Repository) AdvanceJob(ctx context.Context, j Job, to string, progress int, message, details string, attempt bool) (Job, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	attemptInc := 0
	if attempt {
		attemptInc = 1
	}
	res, err := tx.ExecContext(ctx, `UPDATE fota_update_jobs
		SET status = $1, progress_pct = $2, attempts = attempts + $3,
		    last_error = CASE WHEN $1 = 'FAILED' THEN $4 ELSE last_error END,
		    started_at = CASE WHEN started_at IS NULL AND $1 != 'PENDING' THEN $5 ELSE started_at END,
		    finished_at = CASE WHEN $1 IN ('SUCCESS','FAILED','ROLLED_BACK','CANCELLED') THEN $5 ELSE finished_at END,
		    updated_at = $5
		WHERE id = $6 AND tenant_id = $7 AND status = $8`,
		to, progress, attemptInc, message, now, j.ID, j.TenantID, j.Status)
	if err != nil {
		return Job{}, fmt.Errorf("advance fota job: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return Job{}, ErrIllegalTransition
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO fota_job_events
		(id, tenant_id, job_id, event_type, from_status, to_status, message, details, occurred_at, created_at)
		VALUES ($1,$2,$3,'STATUS_CHANGE',$4,$5,$6,$7,$8,$8)`,
		"fev_"+newID(), j.TenantID, j.ID, j.Status, to, message, details, now); err != nil {
		return Job{}, fmt.Errorf("append fota job event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return r.GetJob(ctx, j.TenantID, j.ID)
}

// RecordDispatch logs a device fetch without changing the job status; the
// product ledger calls this DISPATCHED. The attempts CAS makes concurrent
// fetches dispatch once: false means another fetch already won.
func (r *Repository) RecordDispatch(ctx context.Context, j Job) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, `UPDATE fota_update_jobs SET attempts = attempts + 1, updated_at = $1
		WHERE id = $2 AND tenant_id = $3 AND status = 'PENDING' AND attempts = $4`,
		now, j.ID, j.TenantID, j.Attempts)
	if err != nil {
		return false, fmt.Errorf("record fota dispatch: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO fota_job_events
		(id, tenant_id, job_id, event_type, from_status, to_status, message, details, occurred_at, created_at)
		VALUES ($1,$2,$3,'DISPATCHED',$4,$4,'device fetched update','{}',$5,$5)`,
		"fev_"+newID(), j.TenantID, j.ID, j.Status, now); err != nil {
		return false, fmt.Errorf("append fota dispatch event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (r *Repository) ListJobEvents(ctx context.Context, tenantID, jobID string) ([]JobEvent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, tenant_id, job_id, event_type, COALESCE(from_status,''),
		COALESCE(to_status,''), message, details, occurred_at
		FROM fota_job_events WHERE tenant_id = $1 AND job_id = $2 ORDER BY occurred_at`, tenantID, jobID)
	if err != nil {
		return nil, fmt.Errorf("list fota job events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []JobEvent{}
	for rows.Next() {
		var e JobEvent
		var occurred sql.NullString
		if err := rows.Scan(&e.ID, &e.TenantID, &e.JobID, &e.EventType, &e.FromStatus, &e.ToStatus, &e.Message, &e.Details, &occurred); err != nil {
			return nil, err
		}
		e.OccurredAt = nullToStr(occurred)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ReleaseExistsForModel backs rollback target validation.
func (r *Repository) ReleaseExistsForModel(ctx context.Context, tenantID, deviceModel, version string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM firmware_releases
		WHERE tenant_id = $1 AND device_model = $2 AND version = $3 AND status = 'PUBLISHED'`,
		tenantID, deviceModel, version).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("check rollback target: %w", err)
	}
	return n > 0, nil
}

// DeviceModelForJob resolves the model from the campaign, falling back to the
// device registry.
func (r *Repository) DeviceModelForJob(ctx context.Context, tenantID, jobID string) (string, error) {
	var model sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT NULLIF(c.device_model, '')
		FROM fota_update_jobs j JOIN fota_campaigns c ON c.id = j.campaign_id
		WHERE j.id = $1 AND j.tenant_id = $2`, jobID, tenantID).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resolve job device model: %w", err)
	}
	if model.Valid && model.String != "" {
		return model.String, nil
	}
	err = r.db.QueryRowContext(ctx, `SELECT d.device_model FROM fota_update_jobs j
		JOIN telemetry_devices d ON d.id = j.device_id WHERE j.id = $1 AND j.tenant_id = $2`, jobID, tenantID).Scan(&model)
	if err != nil {
		return "", fmt.Errorf("resolve device model: %w", err)
	}
	return model.String, nil
}
