// Package fota implements over-the-air firmware delivery: a release catalog,
// rollout campaigns and the per-device update job state machine with its
// append-only event ledger. Every read and write is tenant-scoped.
package fota

import "errors"

var (
	// ErrNotFound covers missing rows and rows owned by another tenant.
	ErrNotFound = errors.New("fota: not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("fota: tenant id required")
	// ErrValidation wraps rejected input.
	ErrValidation = errors.New("fota: invalid input")
	// ErrChecksumRequired rejects releases without an integrity checksum.
	ErrChecksumRequired = errors.New("fota: checksum_sha256 required")
	// ErrIllegalTransition rejects a state the machine cannot reach.
	ErrIllegalTransition = errors.New("fota: illegal job transition")
	// ErrRollbackTarget rejects a rollback version that is not a published
	// release for the same device model.
	ErrRollbackTarget = errors.New("fota: rollback target must be a published release for the same device model")
)

// Release lifecycle.
const (
	ReleaseDraft     = "DRAFT"
	ReleasePublished = "PUBLISHED"
	ReleaseRevoked   = "REVOKED"
)

// Campaign lifecycle.
const (
	CampaignDraft     = "DRAFT"
	CampaignScheduled = "SCHEDULED"
	CampaignActive    = "ACTIVE"
	CampaignPaused    = "PAUSED"
	CampaignCompleted = "COMPLETED"
	CampaignCancelled = "CANCELLED"
)

// Job statuses are exactly the values allowed by 00202's CHECK constraint.
// The product vocabulary maps onto them: QUEUED=PENDING,
// DISPATCHED=PENDING after the device fetched it (ledger event),
// VERIFYING=READY, SUCCEEDED=SUCCESS. The migration is authoritative.
const (
	JobPending     = "PENDING"
	JobDownloading = "DOWNLOADING"
	JobReady       = "READY"
	JobInstalling  = "INSTALLING"
	JobRebooting   = "REBOOTING"
	JobSuccess     = "SUCCESS"
	JobFailed      = "FAILED"
	JobRolledBack  = "ROLLED_BACK"
	JobCancelled   = "CANCELLED"
)

// jobTransitions is the per-device state machine. FAILED can re-enter
// DOWNLOADING as a retry; terminal states have no outgoing edges.
var jobTransitions = map[string][]string{
	JobPending:     {JobDownloading, JobFailed, JobCancelled},
	JobDownloading: {JobReady, JobFailed, JobCancelled},
	JobReady:       {JobInstalling, JobFailed, JobCancelled},
	JobInstalling:  {JobRebooting, JobFailed},
	JobRebooting:   {JobSuccess, JobFailed, JobRolledBack},
	JobFailed:      {JobDownloading, JobRolledBack, JobCancelled},
	JobSuccess:     nil,
	JobRolledBack:  nil,
	JobCancelled:   nil,
}

// CanTransition reports whether the job state machine allows from -> to.
func CanTransition(from, to string) bool {
	for _, allowed := range jobTransitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// IsTerminal reports whether a job status ends the update.
func IsTerminal(status string) bool {
	return status == JobSuccess || status == JobRolledBack || status == JobCancelled
}

// Release is one firmware package for a device model.
type Release struct {
	ID             string `json:"id"`
	TenantID       string `json:"tenant_id"`
	DeviceModel    string `json:"device_model"`
	Version        string `json:"version"`
	PackageURL     string `json:"package_url"`
	ChecksumSHA256 string `json:"checksum_sha256"`
	PackageBytes   int64  `json:"package_bytes"`
	ReleaseNotes   string `json:"release_notes"`
	Mandatory      bool   `json:"mandatory"`
	Status         string `json:"status"`
	PublishedAt    string `json:"published_at,omitempty"`
	CreatedBy      string `json:"created_by"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// Campaign targets a release at a device population.
type Campaign struct {
	ID             string `json:"id"`
	TenantID       string `json:"tenant_id"`
	Name           string `json:"name"`
	ReleaseID      string `json:"release_id"`
	DeviceModel    string `json:"device_model"`
	Status         string `json:"status"`
	RolloutPercent int    `json:"rollout_percent"`
	TargetJSON     string `json:"target_json"`
	ScheduledAt    string `json:"scheduled_at,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	CompletedAt    string `json:"completed_at,omitempty"`
	CreatedBy      string `json:"created_by"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// Job is one device's update within a campaign. Retries advance this row;
// (campaign_id, device_id) is unique so history never forks.
type Job struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	CampaignID  string `json:"campaign_id"`
	DeviceID    string `json:"device_id"`
	VehicleID   string `json:"vehicle_id,omitempty"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
	Status      string `json:"status"`
	ProgressPct int    `json:"progress_pct"`
	Attempts    int    `json:"attempts"`
	LastError   string `json:"last_error"`
	StartedAt   string `json:"started_at,omitempty"`
	FinishedAt  string `json:"finished_at,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// JobEvent is one append-only ledger entry.
type JobEvent struct {
	ID         string `json:"id"`
	TenantID   string `json:"tenant_id"`
	JobID      string `json:"job_id"`
	EventType  string `json:"event_type"`
	FromStatus string `json:"from_status,omitempty"`
	ToStatus   string `json:"to_status,omitempty"`
	Message    string `json:"message"`
	Details    string `json:"details"`
	OccurredAt string `json:"occurred_at"`
}

// TargetFilter is the device filter stored in fota_campaigns.target_json.
// Unknown JSON keys are ignored; the zero value targets every device of the
// release's model.
type TargetFilter struct {
	Status     string   `json:"status"`
	DeviceType string   `json:"device_type"`
	VehicleIDs []string `json:"vehicle_ids"`
}
