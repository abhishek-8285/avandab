// Package voiceescalation runs the multilingual voice escalation ladder: an
// ordered set of steps per alert type/severity, each with a delay, an action
// (in-cab TTS, PTT announcement, TTS call to driver/supervisor), a template
// and a target role. Evaluation freezes the resolved language, action and
// template into an append-only log row, links the in-cab playback queue or a
// call job when the step used one, and never opens a second live attempt for
// the same alert level. All rows are tenant-scoped.
package voiceescalation

import (
	"errors"
	"strings"
	"time"
)

var (
	// ErrNotFound covers missing rows and rows owned by another tenant.
	ErrNotFound = errors.New("voice escalation: not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("voice escalation: tenant id required")
	// ErrValidation wraps rejected input.
	ErrValidation = errors.New("voice escalation: invalid input")
	// ErrIllegalStatus rejects a log status transition the lifecycle cannot reach.
	ErrIllegalStatus = errors.New("voice escalation: illegal status transition")
	// ErrNoPhone means no recipient phone could be resolved for a call step.
	ErrNoPhone = errors.New("voice escalation: no phone for recipient")
)

// Severities accepted by voice_escalation_levels.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

// Log statuses (mirrors the migration CHECK).
const (
	StatusPending = "PENDING"
	StatusSent    = "SENT"
	StatusPlayed  = "PLAYED"
	StatusAcked   = "ACKED"
	StatusFailed  = "FAILED"
	StatusSkipped = "SKIPPED"
)

// Database actions allowed by voice_escalation_levels.action. The ladder's
// richer action names are folded onto these because the migration CHECK is
// authoritative.
const (
	ActionVoice    = "VOICE"
	ActionNotify   = "NOTIFY"
	ActionCall     = "CALL"
	ActionSMS      = "SMS"
	ActionEscalate = "ESCALATE"
)

// Ladder action names exposed to operators.
const (
	LadderInCabTTS          = "IN_CAB_TTS"
	LadderPTTAnnounce       = "PTT_ANNOUNCE"
	LadderTTSCallDriver     = "TTS_CALL_DRIVER"
	LadderTTSCallSupervisor = "TTS_CALL_SUPERVISOR"
)

// Target roles used by the default mappings.
const (
	RoleDriver     = "driver"
	RoleDispatcher = "dispatcher"
	RoleSupervisor = "supervisor"
)

// DefaultLanguage is the last language fallback.
const DefaultLanguage = "en"

// Level is one rung of a tenant's ladder.
type Level struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	AlertType    string    `json:"alert_type"`
	Severity     string    `json:"severity"`
	Level        int       `json:"level"`
	AfterSeconds int       `json:"after_seconds"`
	Action       string    `json:"action"`
	TemplateID   string    `json:"template_id,omitempty"`
	TargetRole   string    `json:"target_role"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// LadderAction names the operator-facing action for this rung.
func (l Level) LadderAction() string { return LadderAction(l.Action, l.TargetRole) }

// LadderAction maps a DB action + target role onto the ladder vocabulary.
func LadderAction(dbAction, targetRole string) string {
	role := strings.ToLower(strings.TrimSpace(targetRole))
	switch strings.ToUpper(strings.TrimSpace(dbAction)) {
	case ActionVoice:
		if role == RoleDriver {
			return LadderInCabTTS
		}
		return LadderPTTAnnounce
	case ActionCall:
		if role == RoleDriver {
			return LadderTTSCallDriver
		}
		return LadderTTSCallSupervisor
	default:
		return strings.ToUpper(strings.TrimSpace(dbAction))
	}
}

// NormalizeAction accepts either a ladder action or a DB action and returns
// the DB action plus the target role it implies (when the caller gave none).
func NormalizeAction(action, targetRole string) (string, string, error) {
	role := strings.ToLower(strings.TrimSpace(targetRole))
	act := strings.ToUpper(strings.TrimSpace(action))
	switch act {
	case LadderInCabTTS:
		if role == "" {
			role = RoleDriver
		}
		return ActionVoice, role, nil
	case LadderPTTAnnounce:
		if role == "" {
			role = RoleDispatcher
		}
		return ActionVoice, role, nil
	case LadderTTSCallDriver:
		if role == "" {
			role = RoleDriver
		}
		return ActionCall, role, nil
	case LadderTTSCallSupervisor:
		if role == "" {
			role = RoleSupervisor
		}
		return ActionCall, role, nil
	case ActionVoice, ActionNotify, ActionCall, ActionSMS, ActionEscalate:
		if role == "" {
			role = RoleDispatcher
		}
		return act, role, nil
	default:
		return "", "", ErrValidation
	}
}

// Log is one attempt taken for an alert level.
type Log struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	AlertID      string    `json:"alert_id,omitempty"`
	LevelID      string    `json:"level_id,omitempty"`
	Level        int       `json:"level"`
	DriverID     string    `json:"driver_id,omitempty"`
	VehicleID    string    `json:"vehicle_id,omitempty"`
	Language     string    `json:"language"`
	Action       string    `json:"action"`
	Status       string    `json:"status"`
	VoiceQueueID string    `json:"voice_queue_id,omitempty"`
	Details      string    `json:"details"`
	TriggeredAt  time.Time `json:"triggered_at"`
	CreatedAt    time.Time `json:"created_at"`
}

// Snapshot is the frozen decision stored in Log.Details.
type Snapshot struct {
	RequestedAction string `json:"requested_action"`
	DBAction        string `json:"db_action"`
	TargetRole      string `json:"target_role"`
	Language        string `json:"language"`
	TemplateID      string `json:"template_id,omitempty"`
	TemplateTitle   string `json:"template_title,omitempty"`
	TemplateBody    string `json:"template_body,omitempty"`
	RenderedText    string `json:"rendered_text,omitempty"`
	VoiceQueueID    string `json:"voice_queue_id,omitempty"`
	CallJobID       string `json:"call_job_id,omitempty"`
	Reason          string `json:"reason,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Log transitions: an attempt moves forward only.
var logTransitions = map[string][]string{
	StatusPending: {StatusSent, StatusFailed, StatusSkipped},
	StatusSent:    {StatusPlayed, StatusAcked, StatusFailed},
	StatusPlayed:  {StatusAcked},
}

// CanTransition reports whether from -> to is a legal log move.
func CanTransition(from, to string) bool {
	for _, allowed := range logTransitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// Template is the frozen slice of voice_alert_templates a step needs.
type Template struct {
	ID           string
	AlertCode    string
	Language     string
	Title        string
	BodyTemplate string
	Priority     string
}

// Alert is the frozen slice of the canonical alert the ladder reads.
type Alert struct {
	ID          string
	TenantID    string
	AlertType   string
	Severity    string
	EntityType  string
	EntityID    string
	Title       string
	Metadata    string
	FirstSeenAt time.Time
}
