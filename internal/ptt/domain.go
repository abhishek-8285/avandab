// Package ptt stores half-duplex push-to-talk messages between cab and
// dispatch: direction, audio reference, transcript, language and delivery
// state. All rows are tenant-scoped.
package ptt

import "errors"

var (
	// ErrNotFound covers missing rows and rows owned by another tenant.
	ErrNotFound = errors.New("ptt: not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("ptt: tenant id required")
	// ErrValidation wraps rejected input.
	ErrValidation = errors.New("ptt: invalid input")
	// ErrIllegalStatus rejects a delivery state the log cannot reach.
	ErrIllegalStatus = errors.New("ptt: illegal message status transition")
	// ErrExpired means the safe-delivery window closed before pickup.
	ErrExpired = errors.New("ptt: message expired")
	// ErrRetriesExhausted means the persisted attempt count hit the cap.
	ErrRetriesExhausted = errors.New("ptt: retry limit reached")
)

// Directions.
const (
	DriverToDispatch = "DRIVER_TO_DISPATCH"
	DispatchToDriver = "DISPATCH_TO_DRIVER"
)

// Delivery states from 00204's CHECK constraint.
const (
	StatusQueued    = "QUEUED"
	StatusSent      = "SENT"
	StatusDelivered = "DELIVERED"
	StatusPlayed    = "PLAYED"
	StatusFailed    = "FAILED"
	StatusCancelled = "CANCELLED"
)

// Priorities.
const (
	PriorityLow    = "LOW"
	PriorityNormal = "NORMAL"
	PriorityHigh   = "HIGH"
	PriorityUrgent = "URGENT"
)

// PriorityRank orders the device queue; higher wins.
func PriorityRank(p string) int {
	switch p {
	case PriorityUrgent:
		return 4
	case PriorityHigh:
		return 3
	case PriorityNormal:
		return 2
	case PriorityLow:
		return 1
	}
	return 0
}

// transitions is the delivery log state machine.
var transitions = map[string][]string{
	StatusQueued:    {StatusSent, StatusFailed, StatusCancelled},
	StatusSent:      {StatusDelivered, StatusFailed, StatusCancelled},
	StatusDelivered: {StatusPlayed, StatusFailed},
	StatusPlayed:    nil,
	StatusFailed:    {StatusQueued, StatusCancelled},
	StatusCancelled: nil,
}

// CanTransition reports whether from -> to is allowed.
func CanTransition(from, to string) bool {
	for _, allowed := range transitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// Message is one PTT log row. attempts, eligible_after and expires_at are
// persisted 00231 columns: the delivery window is no longer recomputed from
// created_at at read time.
type Message struct {
	ID              string `json:"id"`
	TenantID        string `json:"tenant_id"`
	VehicleID       string `json:"vehicle_id"`
	DeviceID        string `json:"device_id,omitempty"`
	DriverID        string `json:"driver_id,omitempty"`
	TripID          string `json:"trip_id,omitempty"`
	Direction       string `json:"direction"`
	AudioURL        string `json:"audio_url"`
	AudioBytes      int64  `json:"audio_bytes"`
	DurationSeconds int64  `json:"duration_seconds"`
	Transcript      string `json:"transcript"`
	Language        string `json:"language"`
	Priority        string `json:"priority"`
	Status          string `json:"status"`
	IdempotencyKey  string `json:"idempotency_key,omitempty"`
	SentAt          string `json:"sent_at,omitempty"`
	DeliveredAt     string `json:"delivered_at,omitempty"`
	PlayedAt        string `json:"played_at,omitempty"`
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
	Attempts        int    `json:"attempts"`
	EligibleAfter   string `json:"eligible_after,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
}
