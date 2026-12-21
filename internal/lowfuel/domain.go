// Package lowfuel evaluates telemetry fuel levels into latched low-fuel
// alerts: median smoothing, debounce counters and rearm hysteresis keep
// sloshing tanks from storming the alerts inbox. Alert rows themselves are
// created by the canonical alerts pipeline (rule_low_fuel); this package owns
// the per-vehicle latch (low_fuel_alert_states) and its transition ledger
// (low_fuel_alert_events).
package lowfuel

import (
	"errors"
	"math"
	"sort"
	"strings"
	"time"
)

var (
	// ErrNotFound covers missing vehicles/states and rows of another tenant.
	ErrNotFound = errors.New("low fuel: not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("low fuel: tenant id required")
	// ErrValidation wraps rejected input.
	ErrValidation = errors.New("low fuel: invalid input")
	// ErrSensorFault means the reading cannot be normalized (out of range,
	// unknown unit, or missing tank capacity for litre readings).
	ErrSensorFault = errors.New("low fuel: sensor fault")
)

// Latched states.
const (
	StateNormal  = "normal"
	StateWarning = "warning"
)

// Ledger event types (mirrors the migration CHECK).
const (
	EventRaised           = "raised"
	EventCleared          = "cleared"
	EventSuppressed       = "suppressed"
	EventSensorFault      = "sensor_fault"
	EventThresholdChanged = "threshold_changed"
)

// Level units and sample sources.
const (
	UnitPercent     = "percent"
	UnitLitres      = "litres"
	SourceTelemetry = "telemetry"
	SourceManual    = "manual"
	SourceBackfill  = "backfill"
)

// AlertTypeLowFuel is the pipeline alert type seeded by rule_low_fuel.
const AlertTypeLowFuel = "low_fuel"

// LowFuelDedupKey is the pipeline dedup key for one vehicle's low-fuel alert.
func LowFuelDedupKey(vehicleID string) string {
	return "fuel:" + AlertTypeLowFuel + ":" + vehicleID
}

// Sample is one fuel reading. Unit may be empty, in which case the tenant's
// fuel.level_unit config decides; TankCapacityLitres may be empty, in which
// case the vehicle row supplies it.
type Sample struct {
	TenantID           string
	VehicleID          string
	DriverID           string
	TripID             string
	Level              float64
	Unit               string
	TankCapacityLitres float64
	Latitude           *float64
	Longitude          *float64
	OccurredAt         time.Time
	Source             string
}

// State is the latched per-vehicle row.
type State struct {
	VehicleID        string     `json:"vehicle_id"`
	TenantID         string     `json:"tenant_id"`
	State            string     `json:"state"`
	SmoothedLevelPct *float64   `json:"smoothed_level_pct,omitempty"`
	LastLevelPct     *float64   `json:"last_level_pct,omitempty"`
	LastLevelRaw     *float64   `json:"last_level_raw,omitempty"`
	LevelUnit        string     `json:"level_unit,omitempty"`
	ConsecutiveBelow int        `json:"consecutive_below"`
	ConsecutiveAbove int        `json:"consecutive_above"`
	BelowSince       *time.Time `json:"below_since,omitempty"`
	ActiveAlertID    string     `json:"active_alert_id,omitempty"`
	LastEvaluatedAt  time.Time  `json:"last_evaluated_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Event is one immutable transition ledger row.
type Event struct {
	ID                 string    `json:"id"`
	TenantID           string    `json:"tenant_id"`
	VehicleID          string    `json:"vehicle_id"`
	AlertID            string    `json:"alert_id,omitempty"`
	DriverID           string    `json:"driver_id,omitempty"`
	TripID             string    `json:"trip_id,omitempty"`
	EventType          string    `json:"event_type"`
	FuelLevelPct       *float64  `json:"fuel_level_pct,omitempty"`
	SmoothedLevelPct   *float64  `json:"smoothed_level_pct,omitempty"`
	ThresholdPct       float64   `json:"threshold_pct"`
	RearmPct           *float64  `json:"rearm_pct,omitempty"`
	TankCapacityLitres *float64  `json:"tank_capacity_litres,omitempty"`
	EstimatedLitres    *float64  `json:"estimated_litres,omitempty"`
	Source             string    `json:"source"`
	Latitude           *float64  `json:"latitude,omitempty"`
	Longitude          *float64  `json:"longitude,omitempty"`
	Details            string    `json:"details"`
	OccurredAt         time.Time `json:"occurred_at"`
	CreatedAt          time.Time `json:"created_at"`
}

// RuleConfig is the effective low-fuel rule for one tenant/vehicle: the
// alert_rules seed with any rule_overrides row applied.
type RuleConfig struct {
	ThresholdPct       float64
	RearmPct           float64
	DebounceSamples    int
	CooldownSeconds    int
	StormWindowSeconds int
}

// Result reports what one evaluation did.
type Result struct {
	State       *State   `json:"state,omitempty"`
	Action      string   `json:"action"` // raised|cleared|suppressed|sensor_fault|none
	AlertID     string   `json:"alert_id,omitempty"`
	SmoothedPct *float64 `json:"smoothed_pct,omitempty"`
}

// NormalizeLevel converts a raw reading to percent. Percent readings must be
// inside 0..100; litre readings need a positive tank capacity and may not
// exceed it (5% sensor headroom tolerated). Everything else is a sensor fault.
func NormalizeLevel(level float64, unit string, tankCapacityLitres float64) (float64, error) {
	if math.IsNaN(level) || math.IsInf(level, 0) {
		return 0, ErrSensorFault
	}
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "", UnitPercent:
		if level < 0 || level > 100 {
			return 0, ErrSensorFault
		}
		return level, nil
	case UnitLitres:
		if tankCapacityLitres <= 0 || level < 0 || level > tankCapacityLitres*1.05 {
			return 0, ErrSensorFault
		}
		pct := level / tankCapacityLitres * 100
		if pct > 100 {
			pct = 100
		}
		return pct, nil
	default:
		return 0, ErrSensorFault
	}
}

// Median returns the median of values (0 for an empty slice).
func Median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[mid]
	}
	return (sorted[mid-1] + sorted[mid]) / 2
}
