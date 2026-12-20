// Package gear turns OBD/telematics gear-shift samples into a per-driver
// gear-usage rollup and a coaching queue. It is the application layer for
// migration 00220 (vehicle gearbox profiles, shift events, daily usage and
// inefficiency flags).
package gear

import (
	"errors"
	"fmt"
	"time"
)

// Sentinel errors. Handlers map ErrNotFound to 404 (never 403) so a
// cross-tenant probe cannot tell "exists elsewhere" from "does not exist".
var (
	ErrNotFound          = errors.New("gear: not found")
	ErrInvalidInput      = errors.New("gear: invalid input")
	ErrInvalidTransition = errors.New("gear: invalid coaching transition")
)

// Source mirrors gear_shift_events.source.
type Source string

const (
	SourceTelemetry Source = "telemetry"
	SourceOBD       Source = "obd"
	SourceManual    Source = "manual"
	SourceVideo     Source = "video"
)

func (s Source) Valid() bool {
	switch s {
	case SourceTelemetry, SourceOBD, SourceManual, SourceVideo:
		return true
	}
	return false
}

// FlagType mirrors the gear_inefficiency_flags.flag_type CHECK. The DB is the
// authority for what can be stored; app-level FlagClass values map onto it.
type FlagType string

const (
	FlagOverRev            FlagType = "over_rev"
	FlagLugging            FlagType = "lugging"
	FlagGearHunting        FlagType = "gear_hunting"
	FlagWrongGear          FlagType = "wrong_gear"
	FlagExcessiveDownshift FlagType = "excessive_downshift"
	FlagIdleInGear         FlagType = "idle_in_gear"
)

// Weight is the inefficiency-score contribution of one stored flag.
func (f FlagType) Weight() float64 {
	switch f {
	case FlagOverRev:
		return 6
	case FlagGearHunting:
		return 6
	case FlagExcessiveDownshift:
		return 5
	case FlagLugging:
		return 4
	case FlagWrongGear:
		return 4
	case FlagIdleInGear:
		return 2
	}
	return 1
}

// FlagClass is the richer detector vocabulary. Several classes collapse onto
// one stored FlagType because 00220's CHECK is the narrower list.
type FlagClass string

const (
	ClassOverRev           FlagClass = "over_rev"
	ClassLugging           FlagClass = "lugging"
	ClassSkipShift         FlagClass = "skip_shift"
	ClassHarshDownshift    FlagClass = "harsh_downshift"
	ClassNeutralCoast      FlagClass = "neutral_coast"
	ClassWrongGearForSpeed FlagClass = "wrong_gear_for_speed"
	ClassGearHunting       FlagClass = "gear_hunting"
	ClassIdleInGear        FlagClass = "idle_in_gear"
)

// StoredType maps a detector class onto the DB flag_type CHECK.
//
//	skip_shift         -> wrong_gear          (wrong ratio selected)
//	harsh_downshift    -> excessive_downshift
//	neutral_coast      -> wrong_gear          (0th gear at road speed)
//	wrong_gear_for_speed -> wrong_gear
func (c FlagClass) StoredType() FlagType {
	switch c {
	case ClassOverRev:
		return FlagOverRev
	case ClassLugging:
		return FlagLugging
	case ClassHarshDownshift:
		return FlagExcessiveDownshift
	case ClassGearHunting:
		return FlagGearHunting
	case ClassIdleInGear:
		return FlagIdleInGear
	default:
		return FlagWrongGear
	}
}

// Severity mirrors gear_inefficiency_flags.severity.
type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

func (s Severity) Valid() bool { return s.Rank() > 0 }

// Rank orders severities; 0 means invalid.
func (s Severity) Rank() int {
	switch s {
	case SeverityLow:
		return 1
	case SeverityMedium:
		return 2
	case SeverityHigh:
		return 3
	case SeverityCritical:
		return 4
	}
	return 0
}

// Next bumps severity one step, capped at critical. Escalation uses it because
// 00220 has no "escalated" coaching_status value.
func (s Severity) Next() Severity {
	switch s {
	case SeverityLow:
		return SeverityMedium
	case SeverityMedium:
		return SeverityHigh
	default:
		return SeverityCritical
	}
}

// CoachingStatus mirrors the gear_inefficiency_flags.coaching_status CHECK.
type CoachingStatus string

const (
	StatusOpen         CoachingStatus = "open"
	StatusAcknowledged CoachingStatus = "acknowledged"
	StatusCoached      CoachingStatus = "coached"
	StatusDismissed    CoachingStatus = "dismissed"
)

func (s CoachingStatus) Valid() bool {
	switch s {
	case StatusOpen, StatusAcknowledged, StatusCoached, StatusDismissed:
		return true
	}
	return false
}

// Pending reports whether the flag still waits on a human.
func (s CoachingStatus) Pending() bool { return s == StatusOpen || s == StatusAcknowledged }

// CoachingAction is the application-level lifecycle verb.
type CoachingAction string

const (
	ActionAcknowledge CoachingAction = "acknowledge"
	ActionCoach       CoachingAction = "coach"
	ActionDismiss     CoachingAction = "dismiss"
	ActionEscalate    CoachingAction = "escalate"
)

func (a CoachingAction) Valid() bool {
	switch a {
	case ActionAcknowledge, ActionCoach, ActionDismiss, ActionEscalate:
		return true
	}
	return false
}

// ApplyCoachingAction validates a lifecycle transition.
// open -> acknowledged | coached | dismissed
// acknowledged -> coached | dismissed
// coached/dismissed are terminal.
//
// "escalate" is not a DB status: 00220's CHECK has no escalated value, so it
// is persisted as acknowledged + a severity bump + an "[escalated]" note.
func ApplyCoachingAction(current CoachingStatus, action CoachingAction, notes string) (CoachingStatus, bool, error) {
	if !current.Valid() {
		return "", false, fmt.Errorf("%w: unknown status %q", ErrInvalidTransition, current)
	}
	if !current.Pending() {
		return "", false, fmt.Errorf("%w: flag is %s", ErrInvalidTransition, current)
	}
	switch action {
	case ActionAcknowledge:
		return StatusAcknowledged, false, nil
	case ActionEscalate:
		return StatusAcknowledged, true, nil
	case ActionCoach:
		if notes == "" {
			return "", false, fmt.Errorf("%w: coaching note is required", ErrInvalidInput)
		}
		return StatusCoached, false, nil
	case ActionDismiss:
		return StatusDismissed, false, nil
	default:
		return "", false, fmt.Errorf("%w: unknown action %q", ErrInvalidTransition, action)
	}
}

// VehicleProfile mirrors vehicle_gear_profiles. Ratios/final drive/tyre
// circumference are not columns in 00220; they come from Drivetrain defaults
// (see drivetrain.go).
type VehicleProfile struct {
	VehicleID     string    `json:"vehicle_id"`
	TenantID      string    `json:"tenant_id"`
	VehicleNumber string    `json:"vehicle_number,omitempty"`
	GearCount     int       `json:"gear_count"`
	TopGear       *int      `json:"top_gear,omitempty"`
	OptimalRPMMin *float64  `json:"optimal_rpm_min,omitempty"`
	OptimalRPMMax *float64  `json:"optimal_rpm_max,omitempty"`
	OverRevRPM    *float64  `json:"over_rev_rpm,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

const (
	defaultGearCount     = 6
	defaultOptimalRPMMin = 1000.0
	defaultOptimalRPMMax = 1800.0
	defaultOverRevRPM    = 2400.0
)

func (p *VehicleProfile) EffectiveGearCount() int {
	if p == nil || p.GearCount <= 0 {
		return defaultGearCount
	}
	return p.GearCount
}

func (p *VehicleProfile) EffectiveTopGear() int {
	n := p.EffectiveGearCount()
	if p == nil || p.TopGear == nil || *p.TopGear <= 0 || *p.TopGear > n {
		return n
	}
	return *p.TopGear
}

func (p *VehicleProfile) OptimalBand() (float64, float64) {
	lo, hi := defaultOptimalRPMMin, defaultOptimalRPMMax
	if p != nil && p.OptimalRPMMin != nil {
		lo = *p.OptimalRPMMin
	}
	if p != nil && p.OptimalRPMMax != nil && *p.OptimalRPMMax >= lo {
		hi = *p.OptimalRPMMax
	}
	return lo, hi
}

func (p *VehicleProfile) OverRevThreshold() float64 {
	if p != nil && p.OverRevRPM != nil && *p.OverRevRPM > 0 {
		return *p.OverRevRPM
	}
	return defaultOverRevRPM
}

// Value accessors keep templates free of pointer-printing surprises.
func (p *VehicleProfile) TopGearValue() int {
	if p == nil || p.TopGear == nil {
		return 0
	}
	return *p.TopGear
}

func (p *VehicleProfile) OptimalRPMMinValue() float64 {
	if p == nil || p.OptimalRPMMin == nil {
		return 0
	}
	return *p.OptimalRPMMin
}

func (p *VehicleProfile) OptimalRPMMaxValue() float64 {
	if p == nil || p.OptimalRPMMax == nil {
		return 0
	}
	return *p.OptimalRPMMax
}

func (p *VehicleProfile) OverRevRPMValue() float64 {
	if p == nil || p.OverRevRPM == nil {
		return 0
	}
	return *p.OverRevRPM
}

// ShiftEvent mirrors gear_shift_events.
type ShiftEvent struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	VehicleID     string    `json:"vehicle_id"`
	DriverID      string    `json:"driver_id,omitempty"`
	TripID        string    `json:"trip_id,omitempty"`
	FromGear      int       `json:"from_gear"`
	ToGear        int       `json:"to_gear"`
	RPM           *float64  `json:"rpm,omitempty"`
	SpeedKMH      *float64  `json:"speed_kmh,omitempty"`
	EngineLoadPct *float64  `json:"engine_load_pct,omitempty"`
	Source        Source    `json:"source"`
	ProviderMsgID string    `json:"provider_msg_id,omitempty"`
	OccurredAt    time.Time `json:"occurred_at"`
	ReceivedAt    time.Time `json:"received_at"`
}

func (e ShiftEvent) Upshift() bool   { return e.ToGear > e.FromGear }
func (e ShiftEvent) Downshift() bool { return e.ToGear < e.FromGear }

// Flag mirrors gear_inefficiency_flags.
type Flag struct {
	ID            string         `json:"id"`
	TenantID      string         `json:"tenant_id"`
	VehicleID     string         `json:"vehicle_id"`
	DriverID      string         `json:"driver_id,omitempty"`
	TripID        string         `json:"trip_id,omitempty"`
	Type          FlagType       `json:"flag_type"`
	Severity      Severity       `json:"severity"`
	PredictedGear *int           `json:"predicted_gear,omitempty"`
	ActualGear    *int           `json:"actual_gear,omitempty"`
	Confidence    float64        `json:"confidence"`
	Status        CoachingStatus `json:"coaching_status"`
	CoachedBy     string         `json:"coached_by,omitempty"`
	CoachedAt     *time.Time     `json:"coached_at,omitempty"`
	Notes         string         `json:"notes"`
	DetectedAt    time.Time      `json:"detected_at"`
}

// FlagView is the coaching-queue row: flag + the driver/vehicle/scorecard
// surfaces it links to.
type FlagView struct {
	Flag
	DriverCode    string   `json:"driver_code,omitempty"`
	DriverName    string   `json:"driver_name,omitempty"`
	DriverTier    string   `json:"driver_tier,omitempty"`
	DriverScore   *float64 `json:"driver_score,omitempty"`
	VehicleNumber string   `json:"vehicle_number,omitempty"`
	Escalated     bool     `json:"escalated"`
}

// DailyUsage mirrors driver_gear_usage_daily.
type DailyUsage struct {
	ID                string   `json:"id"`
	TenantID          string   `json:"tenant_id"`
	DriverID          string   `json:"driver_id"`
	UsageDate         string   `json:"usage_date"`
	TripsCount        int      `json:"trips_count"`
	DistanceKM        float64  `json:"distance_km"`
	ShiftCount        int      `json:"shift_count"`
	UpshiftCount      int      `json:"upshift_count"`
	DownshiftCount    int      `json:"downshift_count"`
	GearHuntingCount  int      `json:"gear_hunting_count"`
	OverRevSeconds    float64  `json:"over_rev_seconds"`
	IdleInGearSeconds float64  `json:"idle_in_gear_seconds"`
	OptimalBandPct    *float64 `json:"optimal_band_pct,omitempty"`
	InefficiencyScore float64  `json:"inefficiency_score"`
}

// DailyUsageView is one rollup row with driver identity and gear-seconds JSON
// (the latter is computed from shift events; 00220 stores no JSON column).
type DailyUsageView struct {
	DailyUsage
	DriverCode  string             `json:"driver_code,omitempty"`
	DriverName  string             `json:"driver_name,omitempty"`
	DriverTier  string             `json:"driver_tier,omitempty"`
	GearSeconds map[string]float64 `json:"gear_seconds"`
}

// DriverGearSummary aggregates daily rows per driver for the dashboard.
type DriverGearSummary struct {
	DriverID          string  `json:"driver_id"`
	DriverCode        string  `json:"driver_code,omitempty"`
	DriverName        string  `json:"driver_name,omitempty"`
	DriverTier        string  `json:"driver_tier,omitempty"`
	Days              int     `json:"days"`
	ShiftCount        int     `json:"shift_count"`
	UpshiftCount      int     `json:"upshift_count"`
	DownshiftCount    int     `json:"downshift_count"`
	GearHuntingCount  int     `json:"gear_hunting_count"`
	OverRevSeconds    float64 `json:"over_rev_seconds"`
	IdleInGearSeconds float64 `json:"idle_in_gear_seconds"`
	AvgOptimalBandPct float64 `json:"avg_optimal_band_pct"`
	AvgIneffScore     float64 `json:"avg_inefficiency_score"`
}

// InefficiencyBarPct clamps the average score to a CSS bar width.
func (s DriverGearSummary) InefficiencyBarPct() float64 { return clamp(s.AvgIneffScore, 0, 100) }

// OptimalBandBarPct clamps the optimal-band average to a CSS bar width.
func (s DriverGearSummary) OptimalBandBarPct() float64 { return clamp(s.AvgOptimalBandPct, 0, 100) }

// SeverityClass maps severity onto the shared badge utilities.
func (f FlagView) SeverityClass() string {
	switch f.Severity {
	case SeverityCritical, SeverityHigh:
		return "badge-alert"
	case SeverityMedium:
		return "badge-warn"
	default:
		return "badge-info"
	}
}

// StatusClass maps coaching status onto the shared badge utilities.
func (f FlagView) StatusClass() string {
	switch f.Status {
	case StatusCoached:
		return "badge-success"
	case StatusDismissed:
		return "badge-neutral"
	case StatusAcknowledged:
		return "badge-warn"
	default:
		return "badge-info"
	}
}

// PredictedGearValue and ActualGearValue keep templates free of pointer
// formatting (nil renders as empty, not an address).
func (f FlagView) PredictedGearValue() string {
	if f.PredictedGear == nil {
		return ""
	}
	return fmt.Sprint(*f.PredictedGear)
}

func (f FlagView) ActualGearValue() string {
	if f.ActualGear == nil {
		return ""
	}
	return fmt.Sprint(*f.ActualGear)
}

// DashboardSummary is the header strip on /gear.
type DashboardSummary struct {
	DriversTracked    int     `json:"drivers_tracked"`
	OpenFlags         int     `json:"open_flags"`
	CoachedFlags      int     `json:"coached_flags"`
	AvgIneffScore     float64 `json:"avg_inefficiency_score"`
	AvgOptimalBandPct float64 `json:"avg_optimal_band_pct"`
	TotalShifts       int     `json:"total_shifts"`
}

// FlagFilter narrows a coaching-queue read. Dates are inclusive YYYY-MM-DD;
// FromTime/ToTime are the precise day-boundary form used by the rollup so IST
// days are not misattributed by the DB's UTC clock.
type FlagFilter struct {
	Status    string
	DriverID  string
	VehicleID string
	FromDate  string
	ToDate    string
	FromTime  *time.Time
	ToTime    *time.Time
	Limit     int
	Offset    int
}

// CoachingInput is the human decision on one flag.
type CoachingInput struct {
	Action CoachingAction `json:"action"`
	Notes  string         `json:"notes"`
	UserID string         `json:"-"`
}

// ProfileInput is the vehicle gearbox admin form/API payload.
type ProfileInput struct {
	GearCount     int      `json:"gear_count"`
	TopGear       *int     `json:"top_gear,omitempty"`
	OptimalRPMMin *float64 `json:"optimal_rpm_min,omitempty"`
	OptimalRPMMax *float64 `json:"optimal_rpm_max,omitempty"`
	OverRevRPM    *float64 `json:"over_rev_rpm,omitempty"`
}

// ShiftInput is one ingested shift sample. ProviderMsgID is the idempotency
// key (unique per vehicle, per 00220's partial index).
type ShiftInput struct {
	VehicleID     string    `json:"vehicle_id"`
	DriverID      string    `json:"driver_id,omitempty"`
	TripID        string    `json:"trip_id,omitempty"`
	FromGear      int       `json:"from_gear"`
	ToGear        int       `json:"to_gear"`
	RPM           *float64  `json:"rpm,omitempty"`
	SpeedKMH      *float64  `json:"speed_kmh,omitempty"`
	EngineLoadPct *float64  `json:"engine_load_pct,omitempty"`
	Source        Source    `json:"source,omitempty"`
	ProviderMsgID string    `json:"provider_msg_id,omitempty"`
	OccurredAt    time.Time `json:"occurred_at"`
}

// IngestResult reports idempotent ingest outcomes.
type IngestResult struct {
	Inserted   int `json:"inserted"`
	Duplicates int `json:"duplicates"`
	Flags      int `json:"flags"`
}
