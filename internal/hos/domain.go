// Package hos tracks driver duty status, derives driving from telemetry and
// evaluates a configurable hours-of-service rule set.
//
// The rule set is a documented fleet policy (see rules.go), not a legal
// certification of any jurisdiction's regulation. Operators remain
// responsible for compliance with the rules that apply to them.
package hos

import (
	"errors"
	"fmt"
	"time"
)

// DutyStatus is the driver's current duty state.
type DutyStatus string

const (
	StatusOffDuty          DutyStatus = "off_duty"
	StatusSleeper          DutyStatus = "sleeper"
	StatusDriving          DutyStatus = "driving"
	StatusOnDutyNotDriving DutyStatus = "on_duty_not_driving"
)

// Valid reports whether the status is one of the four canonical states.
func (s DutyStatus) Valid() bool {
	switch s {
	case StatusOffDuty, StatusSleeper, StatusDriving, StatusOnDutyNotDriving:
		return true
	}
	return false
}

// IsRest reports whether the status counts toward break and daily rest time.
func (s DutyStatus) IsRest() bool { return s == StatusOffDuty || s == StatusSleeper }

// Label is the human-readable name used by the UI and alert text.
func (s DutyStatus) Label() string {
	switch s {
	case StatusOffDuty:
		return "Off duty"
	case StatusSleeper:
		return "Sleeper berth"
	case StatusDriving:
		return "Driving"
	case StatusOnDutyNotDriving:
		return "On duty (not driving)"
	default:
		return string(s)
	}
}

// Source records who set a duty-status row.
type Source string

const (
	SourceManual     Source = "manual"
	SourceApp        Source = "app"
	SourceTelematics Source = "telematics"
)

// Valid reports whether the source is known.
func (s Source) Valid() bool {
	return s == SourceManual || s == SourceApp || s == SourceTelematics
}

// DutyRecord is one append-only duty-status interval. EndedAt is nil for the
// current status; a following record's StartedAt closes the previous one.
type DutyRecord struct {
	ID        string
	TenantID  string
	DriverID  string
	Status    DutyStatus
	Source    Source
	StartedAt time.Time
	Location  string
	Note      string
	CreatedBy string
	CreatedAt time.Time
}

// Violation is one persisted rule breach. DedupeKey makes repeated
// evaluations of the same window idempotent.
type Violation struct {
	ID          string
	TenantID    string
	DriverID    string
	Rule        string
	Severity    string
	Detail      string
	WindowStart time.Time
	WindowEnd   time.Time
	DetectedAt  time.Time
	Status      string
	DedupeKey   string
}

// Violation lifecycle statuses.
const (
	ViolationOpen         = "open"
	ViolationAcknowledged = "acknowledged"
	ViolationResolved     = "resolved"
)

// Rule identifiers persisted on violations.
const (
	RuleDriveBreak = "drive_break"
	RuleDailyDrive = "daily_drive"
	RuleDailyRest  = "daily_rest"
	RuleWeekly     = "weekly_drive"
)

// RuleLabel is the human-readable rule name.
func RuleLabel(rule string) string {
	switch rule {
	case RuleDriveBreak:
		return "Break required"
	case RuleDailyDrive:
		return "Daily driving limit"
	case RuleDailyRest:
		return "Daily rest overdue"
	case RuleWeekly:
		return "Weekly driving limit"
	default:
		return rule
	}
}

// DriverSummary is the driver master row the HOS board needs.
type DriverSummary struct {
	ID     string
	Code   string
	Name   string
	Status string
}

// DriverActivity is the latest telemetry/trip fact used for derivation.
type DriverActivity struct {
	DriverID   string
	VehicleID  string
	LastSeen   time.Time
	MaxSpeed   float64
	TripActive bool
}

// Domain errors. Handlers map these to HTTP status codes.
var (
	ErrNotFound       = errors.New("hos: not found")
	ErrInvalidStatus  = errors.New("hos: invalid duty status")
	ErrInvalidSource  = errors.New("hos: invalid source")
	ErrBackdated      = errors.New("hos: duty status starts before the current one")
	ErrDriverNotFound = errors.New("hos: driver not found")
)

// ValidationError wraps a field-level input problem.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }
