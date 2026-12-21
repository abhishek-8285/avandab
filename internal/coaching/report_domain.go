// Package coaching owns the coaching vertical slice. This file implements the
// weekly auto-generated coaching report domain (migration 00198).
package coaching

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

var (
	ErrNotFound          = errors.New("coaching report not found")
	ErrInvalidInput      = errors.New("invalid coaching report input")
	ErrInvalidTransition = errors.New("invalid coaching report delivery transition")
)

const (
	// DefaultTimezone is the calendar zone when company settings have none.
	DefaultTimezone = "Asia/Kolkata"

	// ReportSchemaVersion versions the frozen snapshot document.
	ReportSchemaVersion = 1

	// MaxOutboxAttempts mirrors comm.DefaultMaxAttempts without importing the
	// delivery worker: a dead outbox row is terminal for the report too.
	MaxOutboxAttempts = 5

	// OutboxIDPrefix links a report to its comm_outbox row (1:1).
	OutboxIDPrefix = "coach-"
)

// RunStatus mirrors coaching_report_runs.status.
type RunStatus string

const (
	RunPending   RunStatus = "PENDING"
	RunRunning   RunStatus = "RUNNING"
	RunCompleted RunStatus = "COMPLETED"
	RunPartial   RunStatus = "PARTIAL"
	RunFailed    RunStatus = "FAILED"
)

// Badge maps a run status to the shared UI badge classes.
func (s RunStatus) Badge() string {
	switch s {
	case RunCompleted:
		return "badge-success"
	case RunPartial:
		return "badge-warning"
	case RunFailed:
		return "badge-alert"
	case RunRunning:
		return "badge-info"
	default:
		return "badge-neutral"
	}
}

// DeliveryChannel mirrors coaching_reports.delivery_channel.
type DeliveryChannel string

const (
	ChannelInApp    DeliveryChannel = "IN_APP"
	ChannelEmail    DeliveryChannel = "EMAIL"
	ChannelWhatsApp DeliveryChannel = "WHATSAPP"
	ChannelSMS      DeliveryChannel = "SMS"
)

// DeliveryStatus mirrors coaching_reports.delivery_status.
type DeliveryStatus string

const (
	DeliveryPending DeliveryStatus = "PENDING"
	DeliverySent    DeliveryStatus = "SENT"
	DeliveryFailed  DeliveryStatus = "FAILED"
	DeliverySkipped DeliveryStatus = "SKIPPED"
)

// Badge maps a delivery status to the shared UI badge classes.
func (s DeliveryStatus) Badge() string {
	switch s {
	case DeliverySent:
		return "badge-success"
	case DeliveryFailed:
		return "badge-alert"
	case DeliverySkipped:
		return "badge-neutral"
	default:
		return "badge-warning"
	}
}

// DeliveryEvent is the input of the per-report delivery state machine.
type DeliveryEvent string

const (
	DeliveryEnqueued  DeliveryEvent = "ENQUEUED"
	DeliveryDelivered DeliveryEvent = "DELIVERED"
	DeliveryFailure   DeliveryEvent = "FAILED"
	DeliveryRetry     DeliveryEvent = "RETRY"
	DeliverySkip      DeliveryEvent = "SKIP"
)

// ApplyDeliveryEvent is the delivery state machine. Terminal states (SENT,
// SKIPPED) never move; only a FAILED report can be retried.
func ApplyDeliveryEvent(current DeliveryStatus, ev DeliveryEvent) (DeliveryStatus, error) {
	if current == "" {
		current = DeliveryPending
	}
	switch current {
	case DeliveryPending:
		switch ev {
		case DeliveryEnqueued:
			return DeliveryPending, nil
		case DeliveryDelivered:
			return DeliverySent, nil
		case DeliveryFailure:
			return DeliveryFailed, nil
		case DeliverySkip:
			return DeliverySkipped, nil
		}
	case DeliveryFailed:
		switch ev {
		case DeliveryRetry:
			return DeliveryPending, nil
		case DeliveryFailure:
			return DeliveryFailed, nil
		}
	}
	return "", fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, current, ev)
}

// EventStats is one driver's weekly event tally across video safety events
// (ADAS/DMS) and driver behaviour events.
type EventStats struct {
	VideoEvents         int            `json:"video_events"`
	BehaviourEvents     int            `json:"behaviour_events"`
	VideoBySeverity     map[string]int `json:"video_by_severity,omitempty"`
	BehaviourBySeverity map[string]int `json:"behaviour_by_severity,omitempty"`
	BehaviourWeight     float64        `json:"behaviour_weight"`
}

// Total is the event count shown in the report.
func (s EventStats) Total() int { return s.VideoEvents + s.BehaviourEvents }

// videoSeverityPenalty weights video events by severity.
func videoSeverityPenalty(severity string) float64 {
	switch strings.ToUpper(severity) {
	case "CRITICAL":
		return 10
	case "HIGH":
		return 6
	case "MEDIUM":
		return 3
	case "LOW":
		return 1
	default:
		return 1
	}
}

// SafetyScore is a 0-100 weekly score: 100 minus video severity penalties and
// the stored behaviour-event weights, clamped and rounded to one decimal. The
// risk tier thresholds match driver_safety_scorecards.
func (s EventStats) SafetyScore() (float64, string) {
	penalty := s.BehaviourWeight
	for severity, n := range s.VideoBySeverity {
		penalty += float64(n) * videoSeverityPenalty(severity)
	}
	score := math.Max(0, math.Min(100, 100-penalty))
	score = math.Round(score*10) / 10
	switch {
	case score >= 85:
		return score, "LOW_RISK"
	case score >= 70:
		return score, "MODERATE_RISK"
	case score >= 50:
		return score, "HIGH_RISK"
	default:
		return score, "CRITICAL_RISK"
	}
}

// ModuleStats is the coaching-module assignment tally for the week.
type ModuleStats struct {
	Assigned  int `json:"assigned"`
	Completed int `json:"completed"`
}

// CompletionPct is completed/assigned as a percentage, one decimal. Zero
// assignments means zero percent (nothing measurable, never a fake 100).
func (m ModuleStats) CompletionPct() float64 {
	if m.Assigned <= 0 {
		return 0
	}
	return math.Round(float64(m.Completed)/float64(m.Assigned)*1000) / 10
}

// ReportSnapshot is the frozen per-driver/week content. It is serialized once
// at generation and never rewritten, so delivered reports cannot drift when
// modules, events or driver data change later.
type ReportSnapshot struct {
	SchemaVersion       int            `json:"schema_version"`
	DriverID            string         `json:"driver_id"`
	DriverCode          string         `json:"driver_code"`
	DriverName          string         `json:"driver_name"`
	WeekStart           time.Time      `json:"week_start"`
	WeekEnd             time.Time      `json:"week_end"`
	Timezone            string         `json:"timezone"`
	SafetyScore         float64        `json:"safety_score"`
	RiskTier            string         `json:"risk_tier"`
	EventsTotal         int            `json:"events_total"`
	VideoEvents         int            `json:"video_events"`
	BehaviourEvents     int            `json:"behaviour_events"`
	VideoBySeverity     map[string]int `json:"video_by_severity,omitempty"`
	BehaviourBySeverity map[string]int `json:"behaviour_by_severity,omitempty"`
	ModulesAssigned     int            `json:"modules_assigned"`
	ModulesCompleted    int            `json:"modules_completed"`
	CompletionPct       float64        `json:"completion_pct"`
	GeneratedAt         time.Time      `json:"generated_at"`
}

// Encode freezes the snapshot as JSON plus its content hash.
func (s ReportSnapshot) Encode() (string, string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", "", fmt.Errorf("marshal coaching snapshot: %w", err)
	}
	sum := sha256.Sum256(b)
	return string(b), hex.EncodeToString(sum[:]), nil
}

// DecodeSnapshot parses a stored snapshot.
func DecodeSnapshot(contentJSON string) (ReportSnapshot, error) {
	var s ReportSnapshot
	if err := json.Unmarshal([]byte(contentJSON), &s); err != nil {
		return ReportSnapshot{}, fmt.Errorf("decode coaching snapshot: %w", err)
	}
	return s, nil
}

// ReportRun is one weekly batch (coaching_report_runs row).
type ReportRun struct {
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	WeekStart        time.Time  `json:"week_start"`
	WeekEnd          time.Time  `json:"week_end"`
	Status           RunStatus  `json:"status"`
	DriversTotal     int        `json:"drivers_total"`
	DriversProcessed int        `json:"drivers_processed"`
	ReportsGenerated int        `json:"reports_generated"`
	ReportsFailed    int        `json:"reports_failed"`
	DeliveriesSent   int        `json:"deliveries_sent"`
	DeliveriesFailed int        `json:"deliveries_failed"`
	Error            string     `json:"error"`
	TriggeredBy      string     `json:"triggered_by"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Report is one frozen driver/week report (coaching_reports row).
type Report struct {
	ID              string          `json:"id"`
	TenantID        string          `json:"tenant_id"`
	RunID           string          `json:"run_id"`
	DriverID        string          `json:"driver_id"`
	WeekStart       time.Time       `json:"week_start"`
	WeekEnd         time.Time       `json:"week_end"`
	ContentJSON     string          `json:"-"`
	ContentHash     string          `json:"content_hash"`
	DeliveryChannel DeliveryChannel `json:"delivery_channel"`
	DeliveryStatus  DeliveryStatus  `json:"delivery_status"`
	DeliveredAt     *time.Time      `json:"delivered_at,omitempty"`
	DeliveryError   string          `json:"delivery_error"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

// ReportView is the API/UI shape: the row plus its decoded frozen snapshot.
type ReportView struct {
	Report
	Snapshot  ReportSnapshot `json:"snapshot"`
	WeekLabel string         `json:"week_label"`
}

// DriverRef is the delivery-relevant driver identity.
type DriverRef struct {
	ID            string
	Code          string
	Name          string
	Phone         string
	Email         string
	CoachingOptIn bool
}

// ReportFilter narrows report lists.
type ReportFilter struct {
	WeekStart      time.Time
	DriverID       string
	DeliveryStatus DeliveryStatus
	Limit          int
	Offset         int
}

// WeekBounds returns the Monday 00:00 local start and next Monday for the
// company calendar zone. Day arithmetic happens in the location so DST weeks
// stay correct.
func WeekBounds(at time.Time, loc *time.Location) (time.Time, time.Time) {
	if loc == nil {
		loc = LoadLocation(DefaultTimezone)
	}
	local := at.In(loc)
	daysSinceMonday := (int(local.Weekday()) + 6) % 7
	start := time.Date(local.Year(), local.Month(), local.Day()-daysSinceMonday, 0, 0, 0, 0, loc)
	return start, start.AddDate(0, 0, 7)
}

// PreviousWeek is the last complete week before at.
func PreviousWeek(at time.Time, loc *time.Location) (time.Time, time.Time) {
	start, _ := WeekBounds(at, loc)
	prev := start.AddDate(0, 0, -7)
	return prev, prev.AddDate(0, 0, 7)
}

// WeekStartFromDate parses YYYY-MM-DD in loc and normalizes it to Monday.
func WeekStartFromDate(date string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = LoadLocation(DefaultTimezone)
	}
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(date), loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: week_start must be YYYY-MM-DD", ErrInvalidInput)
	}
	start, _ := WeekBounds(t, loc)
	return start, nil
}

// LoadLocation resolves an IANA zone, falling back to fixed IST on hosts
// without a zoneinfo database (distroless images).
func LoadLocation(name string) *time.Location {
	name = strings.TrimSpace(name)
	if name == "" {
		name = DefaultTimezone
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.FixedZone("IST", 5*60*60+30*60)
}

// OutboxID is the deterministic comm_outbox id for a report, so delivery state
// can be reconciled and retried without an extra mapping column.
func OutboxID(reportID string) string { return OutboxIDPrefix + reportID }
