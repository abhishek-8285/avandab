// Package calljobs runs AI dispatch calls: a dispatch offer becomes an
// outbound voice call, DTMF/speech answers are captured as an intent, and the
// intent is applied through the driver command path (never by writing offer
// state directly). All reads and writes are tenant-scoped.
package calljobs

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrNotFound covers missing rows and rows owned by another tenant.
	ErrNotFound = errors.New("call job not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("tenant id required")
	// ErrValidation wraps rejected input.
	ErrValidation = errors.New("invalid call job")
	// ErrNoPhone means neither the driver, the emergency contact nor the
	// manual override supplied a phone number.
	ErrNoPhone = errors.New("no phone number available for recipient")
	// ErrLiveCallExists enforces one live call per dispatch offer.
	ErrLiveCallExists = errors.New("a live call already exists for this dispatch offer")
	// ErrNotDialable means the job is not in a state that can start a call.
	ErrNotDialable = errors.New("call job is not dialable")
	// ErrNotCancellable means the job already reached a terminal state.
	ErrNotCancellable = errors.New("call job is not cancellable")
	// ErrAttemptNotFound means no attempt owns the provider call id.
	ErrAttemptNotFound = errors.New("call attempt not found")
	// ErrProviderNotConfigured is the fail-closed answer of the voice stub.
	ErrProviderNotConfigured = errors.New("call provider not configured")
	// ErrInvalidWebhookSignature rejects unsigned or tampered callbacks.
	ErrInvalidWebhookSignature = errors.New("invalid webhook signature")
	// ErrCooldownActive means an IVR call for this alert/number was opened
	// inside the configured cooldown window.
	ErrCooldownActive = errors.New("alert IVR cooldown is active")
)

const (
	PurposeDispatchAI   = "dispatch_ai"
	PurposeAlertIVR     = "alert_ivr"
	RecipientDriver     = "driver"
	RecipientDispatcher = "dispatcher"

	JobQueued     = "queued"
	JobDialing    = "dialing"
	JobInProgress = "in_progress"
	JobCompleted  = "completed"
	JobFailed     = "failed"
	JobNoAnswer   = "no_answer"
	JobCancelled  = "cancelled"

	AttemptInitiated = "initiated"
	AttemptRinging   = "ringing"
	AttemptAnswered  = "answered"
	AttemptCompleted = "completed"
	AttemptFailed    = "failed"
	AttemptNoAnswer  = "no_answer"
	AttemptBusy      = "busy"
	AttemptCancelled = "cancelled"

	IntentAccept   = "accept"
	IntentDecline  = "decline"
	IntentETA      = "eta"
	IntentCallback = "callback"

	// Alert IVR intents: acknowledge, escalate now, request a callback.
	IntentAck      = "ack"
	IntentEscalate = "escalate"
)

var etaPattern = regexp.MustCompile(`(?i)(\d{1,3})\s*(?:min|mins|minutes?)`)

// Job is one outbound call job.
type Job struct {
	ID                    string     `json:"id"`
	TenantID              string     `json:"tenant_id"`
	Purpose               string     `json:"purpose"`
	BookingID             string     `json:"booking_id,omitempty"`
	TripID                string     `json:"trip_id,omitempty"`
	DispatchOfferID       string     `json:"dispatch_offer_id,omitempty"`
	AlertID               string     `json:"alert_id,omitempty"`
	RecipientType         string     `json:"recipient_type"`
	RecipientID           string     `json:"recipient_id,omitempty"`
	RecipientName         string     `json:"recipient_name"`
	RecipientRole         string     `json:"recipient_role"`
	RecipientPhone        string     `json:"recipient_phone"`
	PhoneResolutionSource string     `json:"phone_resolution_source"`
	Provider              string     `json:"provider"`
	Status                string     `json:"status"`
	Attempts              int        `json:"attempts"`
	NextAttemptAt         *time.Time `json:"next_attempt_at,omitempty"`
	Outcome               string     `json:"outcome,omitempty"`
	DispatchEffect        string     `json:"dispatch_effect,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

// Attempt is one provider call attempt for a job.
type Attempt struct {
	ID             string     `json:"id"`
	TenantID       string     `json:"tenant_id"`
	JobID          string     `json:"job_id"`
	AttemptNo      int        `json:"attempt_no"`
	ProviderCallID string     `json:"provider_call_id,omitempty"`
	Status         string     `json:"status"`
	DTMFDigits     string     `json:"dtmf_digits,omitempty"`
	AckStatus      string     `json:"ack_status,omitempty"`
	AckAt          *time.Time `json:"ack_at,omitempty"`
	Intent         string     `json:"intent,omitempty"`
	Confidence     *float64   `json:"confidence,omitempty"`
	TranscriptRef  string     `json:"transcript_ref,omitempty"`
	RecordingRef   string     `json:"recording_ref,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
}

// Detail is a job with its attempt timeline.
type Detail struct {
	Job      Job       `json:"job"`
	Attempts []Attempt `json:"attempts"`
}

// Intent is the interpreted answer of the person on the call.
type Intent struct {
	Kind       string `json:"kind"`
	ETAMinutes int    `json:"eta_minutes,omitempty"`
	Raw        string `json:"raw,omitempty"`
}

// ParseIntent maps DTMF digits or speech text onto a dispatch intent.
// DTMF: 1 accept, 2 decline, 3 callback, 4 ETA. Speech is keyword-based and
// deliberately conservative: an unknown phrase yields no intent.
func ParseIntent(dtmf, speech string) Intent {
	digits := strings.TrimSpace(dtmf)
	if digits != "" {
		switch digits[0] {
		case '1':
			return Intent{Kind: IntentAccept, Raw: digits}
		case '2':
			return Intent{Kind: IntentDecline, Raw: digits}
		case '3':
			return Intent{Kind: IntentCallback, Raw: digits}
		case '4':
			return Intent{Kind: IntentETA, Raw: digits}
		}
	}
	text := strings.ToLower(strings.TrimSpace(speech))
	if text == "" {
		return Intent{}
	}
	switch {
	case strings.Contains(text, "accept") || strings.Contains(text, "confirm") || strings.Contains(text, "yes"):
		return Intent{Kind: IntentAccept, Raw: speech}
	case strings.Contains(text, "decline") || strings.Contains(text, "reject") || strings.Contains(text, "cannot") || strings.Contains(text, "no"):
		return Intent{Kind: IntentDecline, Raw: speech}
	case strings.Contains(text, "callback") || strings.Contains(text, "call back") || strings.Contains(text, "call me back") || strings.Contains(text, "later"):
		return Intent{Kind: IntentCallback, Raw: speech}
	case strings.Contains(text, "eta") || strings.Contains(text, "minute") || strings.Contains(text, "min"):
		in := Intent{Kind: IntentETA, Raw: speech}
		if m := etaPattern.FindStringSubmatch(speech); len(m) == 2 {
			in.ETAMinutes, _ = strconv.Atoi(m[1])
		}
		return in
	}
	return Intent{}
}

func (in Intent) outcome() string {
	switch in.Kind {
	case IntentAccept:
		return "accepted"
	case IntentDecline:
		return "declined"
	case IntentCallback:
		return "callback_requested"
	case IntentETA:
		return "eta_confirmed"
	case IntentAck:
		return "alert_acked"
	case IntentEscalate:
		return "alert_escalated"
	}
	return ""
}

// ParseAlertIntent maps the alert IVR keypad onto an alert action:
// 1 acknowledge, 2 escalate now, 3 request a callback. Speech is matched
// with the same conservative keywords as dispatch intents.
func ParseAlertIntent(dtmf, speech string) Intent {
	digits := strings.TrimSpace(dtmf)
	if digits != "" {
		switch digits[0] {
		case '1':
			return Intent{Kind: IntentAck, Raw: digits}
		case '2':
			return Intent{Kind: IntentEscalate, Raw: digits}
		case '3':
			return Intent{Kind: IntentCallback, Raw: digits}
		}
	}
	text := strings.ToLower(strings.TrimSpace(speech))
	switch {
	case text == "":
		return Intent{}
	case strings.Contains(text, "acknowledge") || strings.Contains(text, "ack") || strings.Contains(text, "yes"):
		return Intent{Kind: IntentAck, Raw: speech}
	case strings.Contains(text, "escalate") || strings.Contains(text, "urgent") || strings.Contains(text, "help"):
		return Intent{Kind: IntentEscalate, Raw: speech}
	case strings.Contains(text, "callback") || strings.Contains(text, "call back") || strings.Contains(text, "later"):
		return Intent{Kind: IntentCallback, Raw: speech}
	}
	return Intent{}
}

func (in Intent) effect() string {
	if in.Kind == IntentETA && in.ETAMinutes > 0 {
		return "eta:" + strconv.Itoa(in.ETAMinutes)
	}
	return in.Kind
}

// NextAttemptLabel is the queue's display form of the nullable timestamp.
func (j Job) NextAttemptLabel() string {
	if j.NextAttemptAt == nil {
		return ""
	}
	return j.NextAttemptAt.Format("02-01-2006 15:04")
}

// EndedLabel is the timeline's display form of the nullable timestamp.
func (a Attempt) EndedLabel() string {
	if a.EndedAt == nil {
		return ""
	}
	return a.EndedAt.Format("02-01-2006 15:04")
}

func isTerminalAttempt(status string) bool {
	switch status {
	case AttemptCompleted, AttemptFailed, AttemptNoAnswer, AttemptBusy, AttemptCancelled:
		return true
	}
	return false
}

func attemptRank(status string) int {
	switch status {
	case AttemptRinging:
		return 1
	case AttemptAnswered:
		return 2
	case AttemptCompleted, AttemptFailed, AttemptNoAnswer, AttemptBusy, AttemptCancelled:
		return 3
	}
	return 0
}

// mapProviderStatus normalizes Twilio's call status vocabulary.
func mapProviderStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "initiated", "accepted":
		return AttemptInitiated
	case "ringing":
		return AttemptRinging
	case "in-progress", "in_progress", "answered":
		return AttemptAnswered
	case "completed":
		return AttemptCompleted
	case "busy":
		return AttemptBusy
	case "no-answer", "no_answer":
		return AttemptNoAnswer
	case "failed":
		return AttemptFailed
	case "canceled", "cancelled":
		return AttemptCancelled
	}
	return ""
}
