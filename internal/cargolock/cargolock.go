// Package cargolock owns cargo e-lock devices, their tamper/unlock event
// ledger and the geofence rules that decide whether an unlock is allowed.
// Every read and write is tenant-scoped (migration 00206).
package cargolock

import (
	"errors"
	"time"
)

var (
	// ErrNotFound covers missing rows and rows owned by another tenant.
	ErrNotFound = errors.New("cargo lock not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("tenant id required")
	// ErrValidation wraps rejected input.
	ErrValidation = errors.New("invalid cargo lock input")
	// ErrDuplicateSerial is the per-tenant serial uniqueness violation.
	ErrDuplicateSerial = errors.New("serial number already registered for this tenant")
	// ErrPINRequired means the matching rule demands a PIN and none was sent.
	ErrPINRequired = errors.New("pin required for unlock")
	// ErrPINInvalid means the supplied PIN did not match the stored hash.
	ErrPINInvalid = errors.New("invalid pin")
	// ErrUnlockDenied means the rule evaluation refused the unlock.
	ErrUnlockDenied = errors.New("unlock denied by geofence rule")
	// ErrRuleNotFound means the geofence rule id is unknown to the tenant.
	ErrRuleNotFound = errors.New("cargo lock rule not found")
)

// Lock types and device status mirror the 00206 CHECK lists.
const (
	TypeELock      = "ELOCK"
	TypeSeal       = "SEAL"
	TypePadlock    = "PADLOCK"
	TypeDoorSensor = "DOOR_SENSOR"

	StatusOnline   = "ONLINE"
	StatusOffline  = "OFFLINE"
	StatusLocked   = "LOCKED"
	StatusUnlocked = "UNLOCKED"
	StatusTampered = "TAMPERED"
	StatusUnknown  = "UNKNOWN"
)

// LastSeenLabel is the display form of the nullable timestamp.
func (d Device) LastSeenLabel() string {
	if d.LastSeenAt == nil {
		return "never"
	}
	return d.LastSeenAt.Format("02-01-2006 15:04")
}

// Event types mirror the cargo_lock_events CHECK list.
const (
	EventLocked         = "LOCKED"
	EventUnlocked       = "UNLOCKED"
	EventUnlockDenied   = "UNLOCK_DENIED"
	EventPINFailed      = "PIN_FAILED"
	EventTamperDetected = "TAMPER_DETECTED"
	EventDoorOpened     = "DOOR_OPENED"
	EventDoorClosed     = "DOOR_CLOSED"
	EventBatteryLow     = "BATTERY_LOW"
	EventGeofenceBreach = "GEOFENCE_BREACH"
)

// Event sources mirror the cargo_lock_events CHECK list.
const (
	SourceDevice     = "DEVICE"
	SourceDriverApp  = "DRIVER_APP"
	SourceDispatch   = "DISPATCH"
	SourceAutomation = "AUTOMATION"
	SourceGeofence   = "GEOFENCE"
)

// Rule actions mirror cargo_lock_unlock_rules.action.
const (
	RuleAllow      = "ALLOW"
	RuleDeny       = "DENY"
	RuleRequirePIN = "REQUIRE_PIN"
)

// Unlock reason codes returned by EvaluateUnlock (also stored in details).
const (
	ReasonAllowed        = "allowed"
	ReasonDenyRule       = "deny_rule"
	ReasonPINRequired    = "pin_required"
	ReasonMaxSpeed       = "max_speed_exceeded"
	ReasonNoMatchingRule = "no_matching_rule"
	ReasonOutsideFence   = "outside_geofence"
)

// Device is one registered cargo lock.
type Device struct {
	ID              string `json:"id"`
	TenantID        string `json:"tenant_id"`
	SerialNumber    string `json:"serial_number"`
	LockType        string `json:"lock_type"`
	VehicleID       string `json:"vehicle_id,omitempty"`
	ContainerRef    string `json:"container_ref,omitempty"`
	HasPIN          bool   `json:"has_pin"`
	pinHash         string
	Status          string     `json:"status"`
	BatteryPct      *int       `json:"battery_pct,omitempty"`
	FirmwareVersion string     `json:"firmware_version,omitempty"`
	LastSeenAt      *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// Event is one ledger row.
type Event struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	LockID      string    `json:"lock_id"`
	VehicleID   string    `json:"vehicle_id,omitempty"`
	EventType   string    `json:"event_type"`
	Source      string    `json:"source"`
	PINVerified bool      `json:"pin_verified"`
	Latitude    *float64  `json:"latitude,omitempty"`
	Longitude   *float64  `json:"longitude,omitempty"`
	GeofenceID  string    `json:"geofence_id,omitempty"`
	Details     string    `json:"details"`
	OccurredAt  time.Time `json:"occurred_at"`
	CreatedAt   time.Time `json:"created_at"`
}

// UnlockRule binds one lock to one geofence with an action.
type UnlockRule struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	LockID      string    `json:"lock_id"`
	GeofenceID  string    `json:"geofence_id"`
	Action      string    `json:"action"`
	RequirePIN  bool      `json:"require_pin"`
	MaxSpeedKMH *float64  `json:"max_speed_kmh,omitempty"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// UnlockInput is one driver/device unlock request.
type UnlockInput struct {
	TenantID      string
	LockID        string
	Latitude      *float64
	Longitude     *float64
	SpeedKMH      *float64
	PIN           string
	Source        string
	DeviceEventID string
}

// UnlockDecision is the pure rule-evaluation result.
type UnlockDecision struct {
	Allowed     bool     `json:"allowed"`
	RequirePIN  bool     `json:"require_pin"`
	Reason      string   `json:"reason"`
	GeofenceID  string   `json:"geofence_id,omitempty"`
	RuleID      string   `json:"rule_id,omitempty"`
	MaxSpeedKMH *float64 `json:"max_speed_kmh,omitempty"`
}

// evaluateInput is the pure data a decision needs.
type evaluateInput struct {
	Rules       []UnlockRule
	InsideFence map[string]bool
	SpeedKMH    float64
}

// EvaluateUnlock applies rule precedence: an explicit DENY always wins, then
// the speed ceiling, then REQUIRE_PIN, then ALLOW. No matching enabled rule
// fails closed. It is pure so precedence is unit-testable without a DB.
func EvaluateUnlock(rules []UnlockRule, insideFence map[string]bool, speedKMH *float64) UnlockDecision {
	var matched []UnlockRule
	for _, r := range rules {
		if r.Enabled && insideFence[r.GeofenceID] {
			matched = append(matched, r)
		}
	}
	if len(matched) == 0 {
		return UnlockDecision{Reason: ReasonNoMatchingRule}
	}

	// 1. DENY wins over every ALLOW.
	for _, r := range matched {
		if r.Action == RuleDeny {
			return UnlockDecision{Reason: ReasonDenyRule, GeofenceID: r.GeofenceID, RuleID: r.ID}
		}
	}

	// 2. Speed ceiling on any matching rule (checked before allowing).
	for _, r := range matched {
		if r.MaxSpeedKMH == nil {
			continue
		}
		// Unknown speed fails closed: a missing/invalid reading must never
		// count as 0 km/h and slip past the ceiling.
		if speedKMH == nil || *speedKMH > *r.MaxSpeedKMH {
			max := *r.MaxSpeedKMH
			return UnlockDecision{Reason: ReasonMaxSpeed, GeofenceID: r.GeofenceID, RuleID: r.ID, MaxSpeedKMH: &max}
		}
	}

	// 3. PIN gate if any matching rule demands it (action or flag).
	for _, r := range matched {
		if r.Action == RuleRequirePIN || r.RequirePIN {
			return UnlockDecision{RequirePIN: true, Reason: ReasonPINRequired, GeofenceID: r.GeofenceID, RuleID: r.ID}
		}
	}

	// 4. At least one ALLOW, no deny/pin gate.
	for _, r := range matched {
		if r.Action == RuleAllow {
			return UnlockDecision{Allowed: true, Reason: ReasonAllowed, GeofenceID: r.GeofenceID, RuleID: r.ID}
		}
	}
	return UnlockDecision{Reason: ReasonNoMatchingRule}
}
