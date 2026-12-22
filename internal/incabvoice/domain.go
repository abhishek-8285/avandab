// Package incabvoice renders localized in-cab voice alerts and drains them
// through a priority queue with dedupe and expiry. All rows are tenant-scoped.
package incabvoice

import "errors"

var (
	// ErrNotFound covers missing rows and rows owned by another tenant.
	ErrNotFound = errors.New("in-cab voice: not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("in-cab voice: tenant id required")
	// ErrValidation wraps rejected input.
	ErrValidation = errors.New("in-cab voice: invalid input")
	// ErrTemplateNotFound means no enabled template matched any fallback.
	ErrTemplateNotFound = errors.New("in-cab voice: no template for alert code")
	// ErrIllegalAck rejects a playback state the ledger cannot reach.
	ErrIllegalAck = errors.New("in-cab voice: illegal playback transition")
)

// DefaultLanguage is the last fallback when neither the driver nor the
// tenant names a language.
const DefaultLanguage = "en-IN"

// Priorities, lowest to highest.
const (
	PriorityLow      = "LOW"
	PriorityNormal   = "NORMAL"
	PriorityHigh     = "HIGH"
	PriorityCritical = "CRITICAL"
)

// PriorityRank orders the queue; higher wins.
func PriorityRank(p string) int {
	switch p {
	case PriorityCritical:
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

// Queue states.
const (
	StatusPending = "PENDING"
	StatusPlaying = "PLAYING"
	StatusPlayed  = "PLAYED"
	StatusAcked   = "ACKED"
	StatusExpired = "EXPIRED"
	StatusFailed  = "FAILED"
)

// playbackTransitions is the device playback ledger.
var playbackTransitions = map[string][]string{
	StatusPending: {StatusPlaying, StatusExpired, StatusFailed},
	StatusPlaying: {StatusPlayed, StatusAcked, StatusFailed, StatusExpired},
	StatusPlayed:  {StatusAcked},
	StatusAcked:   nil,
	StatusExpired: nil,
	StatusFailed:  nil,
}

// CanPlaybackTransition reports whether from -> to is allowed.
func CanPlaybackTransition(from, to string) bool {
	for _, allowed := range playbackTransitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// Template is one localized rendering of an alert code.
type Template struct {
	ID           string `json:"id"`
	TenantID     string `json:"tenant_id"`
	AlertCode    string `json:"alert_code"`
	Language     string `json:"language"`
	Title        string `json:"title"`
	BodyTemplate string `json:"body_template"`
	TTSVoice     string `json:"tts_voice"`
	Priority     string `json:"priority"`
	Enabled      bool   `json:"enabled"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// QueueItem is one rendered alert waiting for (or past) playback. Language
// and rendered text are frozen at enqueue time.
type QueueItem struct {
	ID           string `json:"id"`
	TenantID     string `json:"tenant_id"`
	VehicleID    string `json:"vehicle_id"`
	DriverID     string `json:"driver_id,omitempty"`
	AlertID      string `json:"alert_id,omitempty"`
	AlertCode    string `json:"alert_code"`
	TemplateID   string `json:"template_id,omitempty"`
	Language     string `json:"language"`
	RenderedText string `json:"rendered_text"`
	Priority     string `json:"priority"`
	Status       string `json:"status"`
	DedupeKey    string `json:"dedupe_key"`
	ScheduledAt  string `json:"scheduled_at"`
	PlayedAt     string `json:"played_at,omitempty"`
	AckedAt      string `json:"acked_at,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}
