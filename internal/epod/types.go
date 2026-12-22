// Package epod is the ePOD exception agent: deterministic exception detection
// on proof-of-delivery submission, accountability (who must fix it), an
// SLA-driven resolution loop and an optional, approval-gated AI assist.
//
// Detection and accountability are pure functions over an explicit submission;
// persistence, tenant scoping and the alert fan-out live in Service and
// Repository. The AI assist can only summarize and propose - it has no path to
// resolve an exception (see Assist).
package epod

import (
	"errors"
	"time"
)

// Exception types produced by the deterministic detector.
const (
	TypeMissingSignature        = "missing_signature"
	TypeMissingPhoto            = "missing_photo"
	TypeDuplicatePhoto          = "duplicate_photo"
	TypeOTPMismatch             = "otp_mismatch"
	TypeGPSMismatch             = "gps_mismatch"
	TypeTimestampBeforeArrival  = "timestamp_before_arrival"
	TypeTimestampExcessiveDelay = "timestamp_excessive_delay"
	TypeQuantityShortfall       = "quantity_shortfall"
	TypeDuplicatePOD            = "duplicate_pod"
	TypeSuspiciousAttachment    = "suspicious_attachment"
)

// Severities. High and critical exceptions are also raised on the alerts
// pipeline; every exception gets an SLA-based follow-up due date.
const (
	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"
)

// The party accountable for fixing an exception.
const (
	ResponsibleDriver    = "driver"
	ResponsibleConsignee = "consignee"
	ResponsibleOps       = "ops"
)

// Exception lifecycle. open -> acknowledged -> resolved|dismissed; resolved
// and dismissed are terminal.
const (
	StatusOpen         = "open"
	StatusAcknowledged = "acknowledged"
	StatusResolved     = "resolved"
	StatusDismissed    = "dismissed"
)

// Action labels recorded in the append-only audit trail.
const (
	ActionDetected     = "detected"
	ActionAcknowledged = "acknowledged"
	ActionRequestRepod = "request_repod"
	ActionAccept       = "accept"
	ActionDispute      = "dispute"
	ActionWriteOff     = "write_off"
	ActionDismiss      = "dismiss"
	ActionEscalated    = "escalated"
	ActionAISummary    = "ai_summary"
	ActionAIProposal   = "ai_proposal"
)

// Resolution action -> resulting status. request_repod and dispute keep the
// exception live (acknowledged) so the SLA clock keeps running.
var resolutionStatus = map[string]string{
	ActionRequestRepod: StatusAcknowledged,
	ActionAccept:       StatusResolved,
	ActionDispute:      StatusAcknowledged,
	ActionWriteOff:     StatusResolved,
	ActionDismiss:      StatusDismissed,
}

var (
	ErrTenantRequired = errors.New("epod: tenant required")
	ErrNotFound       = errors.New("epod: exception not found")
	ErrTerminal       = errors.New("epod: exception already resolved or dismissed")
	ErrInvalidAction  = errors.New("epod: unknown resolution action")
	ErrReasonRequired = errors.New("epod: this action requires a reason")
	ErrAIUnavailable  = errors.New("epod: AI assist is not configured")
)

// Exception is one persisted ePOD exception.
type Exception struct {
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	TripID           string     `json:"trip_id"`
	StopID           string     `json:"stop_id"`
	Type             string     `json:"exception_type"`
	Severity         string     `json:"severity"`
	Status           string     `json:"status"`
	AssignedTo       string     `json:"assigned_to"`
	EvidenceJSON     string     `json:"evidence_json"`
	DedupeKey        string     `json:"dedupe_key"`
	PODSHA256        string     `json:"pod_sha256,omitempty"`
	SignatureSHA256  string     `json:"signature_sha256,omitempty"`
	SLAHours         int        `json:"sla_hours"`
	DueAt            *time.Time `json:"due_at,omitempty"`
	EscalatedAt      *time.Time `json:"escalated_at,omitempty"`
	ResolutionAction string     `json:"resolution_action,omitempty"`
	ResolutionReason string     `json:"resolution_reason,omitempty"`
	ResolvedBy       string     `json:"resolved_by,omitempty"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Action is one audit row for an exception.
type Action struct {
	ID          string    `json:"id"`
	ExceptionID string    `json:"exception_id"`
	Action      string    `json:"action"`
	Reason      string    `json:"reason"`
	Actor       string    `json:"actor"`
	CreatedAt   time.Time `json:"created_at"`
}

// Filter narrows the queue listing.
type Filter struct {
	Status     string
	Severity   string
	AssignedTo string
	TripID     string
	Limit      int
	Offset     int
}

// SLAHoursFor maps severity to the follow-up SLA. Critical exceptions must be
// touched within a shift, low ones within three days.
func SLAHoursFor(severity string) int {
	switch severity {
	case SeverityCritical:
		return 4
	case SeverityHigh:
		return 12
	case SeverityMedium:
		return 24
	default:
		return 72
	}
}
