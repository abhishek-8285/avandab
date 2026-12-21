// Package lockdown owns the vehicle lockdown command lifecycle: a cargo-lock
// tamper alert requests a LOCKDOWN, an approval gate decides, dispatch/ack
// transitions are audited append-only, and a per-vehicle projection tracks
// whether the vehicle is locked. Schema: migration 00223.
//
// LIMITATION (documented, not worked around): migration 00137's
// vehicle_commands.command_type CHECK only accepts the legacy AV command set,
// so LOCKDOWN is persisted as E_STOP and UNLOCK as RESUME_MISSION while
// request_mode ('LOCKDOWN'/'UNLOCK') carries the real intent. The partial
// unique index uq_vehicle_commands_inflight_lockdown keys on the CHECK values
// and therefore never fires for these rows; one-in-flight is enforced
// transactionally here. Widen the CHECK (table rebuild) to switch.
package lockdown

import (
	"errors"
	"time"
)

var (
	ErrNotFound          = errors.New("lockdown command not found")
	ErrTenantRequired    = errors.New("tenant id required")
	ErrValidation        = errors.New("invalid lockdown input")
	ErrAlreadyInFlight   = errors.New("a lockdown command is already in flight for this vehicle")
	ErrInvalidTransition = errors.New("invalid lockdown command transition")
	ErrApprovalRequired  = errors.New("lockdown command requires approval")
	ErrOverrideMismatch  = errors.New("unlock override does not match an active lockdown")
	ErrUnsafeMotion      = errors.New("vehicle is moving: safe-stop is required or telemetry is unavailable")
	ErrExpired           = errors.New("lockdown command has expired")
	ErrSelfApproval      = errors.New("the requester cannot approve their own lockdown command")
)

// stationarySpeedKMH is the ceiling below which a vehicle counts as stopped
// for a non-safe-stop lockdown. Missing telemetry never counts as stopped.
const stationarySpeedKMH = 1.0

// Request modes stored in vehicle_commands.request_mode.
const (
	ModeLockdown = "LOCKDOWN"
	ModeUnlock   = "UNLOCK"
)

// Legacy physical command types (00137 CHECK). See the package comment.
const (
	LegacyLockCommandType   = "E_STOP"
	LegacyUnlockCommandType = "RESUME_MISSION"
)

// Approval gate values (app-enforced text, no DB enum).
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
)

// vehicle_commands.status values (00137 CHECK).
const (
	StatusPending      = "pending"
	StatusTransmitted  = "transmitted"
	StatusAcknowledged = "acknowledged"
	StatusExecuted     = "executed"
	StatusFailed       = "failed"
	StatusCancelled    = "cancelled"
)

// vehicle_lockdown_states.status values (00223 CHECK).
const (
	StateClear           = "clear"
	StateLockRequested   = "lock_requested"
	StateLocked          = "locked"
	StateUnlockRequested = "unlock_requested"
	StateReleased        = "released"
)

// vehicle_command_events.event_type values (00223 CHECK).
const (
	EventRequested    = "requested"
	EventApproved     = "approved"
	EventRejected     = "rejected"
	EventDispatched   = "dispatched"
	EventAcknowledged = "acknowledged"
	EventExecuted     = "executed"
	EventFailed       = "failed"
	EventCancelled    = "cancelled"
	EventExpired      = "expired"
	EventOverridden   = "overridden"
)

// Reason codes recorded on the command.
const (
	ReasonCargoTamper    = "CARGO_LOCK_TAMPER"
	ReasonManual         = "MANUAL"
	ReasonManualOverride = "MANUAL_OVERRIDE"
)

// DefaultTTL bounds how long a command may stay in flight before expiry.
const DefaultTTL = 30 * time.Minute

// Command is one vehicle_commands row plus the 00223 lifecycle columns.
type Command struct {
	ID                  string     `json:"id"`
	TenantID            string     `json:"tenant_id"`
	VehicleID           string     `json:"vehicle_id"`
	CommandType         string     `json:"command_type"`
	ParametersJSON      string     `json:"parameters_json"`
	Status              string     `json:"status"`
	IssuedBy            string     `json:"issued_by"`
	ApprovalStatus      string     `json:"approval_status,omitempty"`
	ApprovedBy          string     `json:"approved_by,omitempty"`
	ApprovedAt          *time.Time `json:"approved_at,omitempty"`
	ApprovalNote        string     `json:"approval_note,omitempty"`
	ReasonCode          string     `json:"reason_code,omitempty"`
	SourceAlertID       string     `json:"source_alert_id,omitempty"`
	RequestMode         string     `json:"request_mode,omitempty"`
	DispatchedAt        *time.Time `json:"dispatched_at,omitempty"`
	AttemptCount        int        `json:"attempt_count"`
	LastAttemptAt       *time.Time `json:"last_attempt_at,omitempty"`
	DeviceCommandID     string     `json:"device_command_id,omitempty"`
	ResultCode          string     `json:"result_code,omitempty"`
	OverrideOfCommandID string     `json:"override_of_command_id,omitempty"`
	ExpiresAt           *time.Time `json:"expires_at,omitempty"`
	AcknowledgedAt      *time.Time `json:"acknowledged_at,omitempty"`
	ExecutedAt          *time.Time `json:"executed_at,omitempty"`
	ErrorMessage        string     `json:"error_message,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
}

// ExpiresLabel is the display form of the nullable TTL timestamp.
func (c Command) ExpiresLabel() string {
	if c.ExpiresAt == nil {
		return "—"
	}
	return c.ExpiresAt.Format("02-01-2006 15:04")
}

// Event is one append-only vehicle_command_events row.
type Event struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	CommandID   string    `json:"command_id"`
	VehicleID   string    `json:"vehicle_id"`
	EventType   string    `json:"event_type"`
	FromStatus  string    `json:"from_status,omitempty"`
	ToStatus    string    `json:"to_status,omitempty"`
	Actor       string    `json:"actor"`
	DetailsJSON string    `json:"details_json"`
	OccurredAt  time.Time `json:"occurred_at"`
}

// State is the projection of the latest lockdown state for one vehicle.
type State struct {
	VehicleID       string     `json:"vehicle_id"`
	TenantID        string     `json:"tenant_id"`
	Status          string     `json:"status"`
	Reason          string     `json:"reason"`
	SourceAlertID   string     `json:"source_alert_id,omitempty"`
	ActiveCommandID string     `json:"active_command_id,omitempty"`
	LockedAt        *time.Time `json:"locked_at,omitempty"`
	UnlockedAt      *time.Time `json:"unlocked_at,omitempty"`
	LastCommandAt   *time.Time `json:"last_command_at,omitempty"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// Detail is a command with its audit timeline.
type Detail struct {
	Command Command `json:"command"`
	Events  []Event `json:"events"`
}

// RequestInput opens a lockdown for one vehicle, normally from a tamper
// alert. Every request goes through the approval gate; SafeStop defaults to
// true and a SafeStop=false request is only accepted for a stationary vehicle.
type RequestInput struct {
	TenantID      string
	VehicleID     string
	SourceAlertID string
	Reason        string
	ReasonCode    string
	IssuedBy      string
	SafeStop      *bool
	TTL           time.Duration
}

// UnlockInput requests the release of an active lockdown. OverrideOf defaults
// to the vehicle's active lockdown command.
type UnlockInput struct {
	TenantID   string
	VehicleID  string
	OverrideOf string
	Reason     string
	IssuedBy   string
	TTL        time.Duration
}
