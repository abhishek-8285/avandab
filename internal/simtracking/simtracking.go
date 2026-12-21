// Package simtracking implements SIM/cell-tower based tracking: a tenant
// scoped device registry, idempotent position ingest, the latest fix per
// vehicle and staleness queries. Cell-tower fixes are deliberately low
// accuracy and must never drive geofence transitions (see geofence domain).
package simtracking

import (
	"errors"
	"time"
)

// Device kinds (00216 CHECK constraint).
const (
	KindSIM        = "sim"
	KindGPSTracker = "gps_tracker"
	KindOBDDongle  = "obd_dongle"
	KindMobileApp  = "mobile_app"
)

// Device lifecycle states (00216 CHECK constraint).
const (
	StatusInventory = "inventory"
	StatusAssigned  = "assigned"
	StatusActive    = "active"
	StatusSuspended = "suspended"
	StatusRetired   = "retired"
)

// Position sources (00216 CHECK constraint).
const (
	SourceCellTower   = "cell_tower"
	SourceWiFi        = "wifi"
	SourceGPSFallback = "gps_fallback"
	SourceNetwork     = "network"
	SourceManual      = "manual"
)

// DefaultMaxAccuracyM is the largest accepted accuracy radius. Cell-tower
// fixes are routinely 500-3000 m; anything above this is a country-level
// guess that would put a marker in the wrong district.
const DefaultMaxAccuracyM = 5000.0

// DefaultGPSStaleAfter is how old a GPS fix must be before the SIM fix is
// shown on the map instead. Matches the live-map no_signal clock.
const DefaultGPSStaleAfter = 15 * time.Minute

// DefaultSIMStaleAfter is when a SIM fix stops being trusted as current.
const DefaultSIMStaleAfter = 30 * time.Minute

// Errors returned by the service and repository.
var (
	ErrTenantRequired   = errors.New("simtracking: tenant required")
	ErrNotFound         = errors.New("simtracking: not found")
	ErrConflict         = errors.New("simtracking: device already registered")
	ErrInvalidInput     = errors.New("simtracking: invalid input")
	ErrDeviceNotFound   = errors.New("simtracking: unknown device")
	ErrAccuracyExceeded = errors.New("simtracking: accuracy radius exceeds limit")
)

// Device is one SIM/tracker registered to a tenant. Exactly one of the
// identity fields is normally set; all are unique when non-empty.
type Device struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"-"`
	Kind        string     `json:"kind"`
	IMEI        *string    `json:"imei,omitempty"`
	MSISDN      *string    `json:"msisdn,omitempty"`
	ICCID       *string    `json:"iccid,omitempty"`
	Carrier     string     `json:"carrier"`
	DriverID    *string    `json:"driver_id,omitempty"`
	VehicleID   *string    `json:"vehicle_id,omitempty"`
	Status      string     `json:"status"`
	ActivatedAt *time.Time `json:"activated_at,omitempty"`
	LastSeenAt  *time.Time `json:"last_seen_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// DeviceInput is the create/update payload. Empty optional strings clear the
// column (update is a full replacement).
type DeviceInput struct {
	Kind      string
	IMEI      string
	MSISDN    string
	ICCID     string
	Carrier   string
	DriverID  string
	VehicleID string
	Status    string
}

// Position is one stored radio fix.
type Position struct {
	ID            string
	TenantID      string
	DeviceID      string
	VehicleID     *string
	DriverID      *string
	Source        string
	Latitude      float64
	Longitude     float64
	AccuracyM     *float64
	MCC           *string
	MNC           *string
	LAC           *string
	CellID        *string
	SignalDBM     *int
	ProviderMsgID *string
	ObservedAt    time.Time
	ReceivedAt    time.Time
}

// IngestInput is one position report from a carrier/provider. Any one of the
// device identifiers resolves the device inside the caller's tenant.
type IngestInput struct {
	DeviceID      string
	MSISDN        string
	IMEI          string
	ICCID         string
	ProviderMsgID string
	Source        string
	Latitude      float64
	Longitude     float64
	AccuracyM     *float64
	MCC           string
	MNC           string
	LAC           string
	CellID        string
	SignalDBM     *int
	ObservedAt    time.Time
}

// IngestResult reports what one ingest changed.
type IngestResult struct {
	PositionID    string `json:"position_id"`
	Duplicate     bool   `json:"duplicate"`
	LatestUpdated bool   `json:"latest_updated"`
	LowAccuracy   bool   `json:"low_accuracy"`
}

// MapPosition is the read model for the tracking map: a SIM fix with the
// accuracy radius always present so the UI can draw the uncertainty circle.
type MapPosition struct {
	VehicleID     string    `json:"vehicle_id"`
	VehicleNumber string    `json:"vehicle_number,omitempty"`
	DeviceID      string    `json:"device_id,omitempty"`
	Source        string    `json:"source"`
	Latitude      float64   `json:"latitude"`
	Longitude     float64   `json:"longitude"`
	AccuracyM     float64   `json:"accuracy_m"`
	LowAccuracy   bool      `json:"low_accuracy"`
	ObservedAt    time.Time `json:"observed_at"`
	AgeSeconds    int64     `json:"age_seconds"`
	Stale         bool      `json:"stale"`
}

// ValidSource reports whether source is one the schema accepts.
func ValidSource(source string) bool {
	switch source {
	case SourceCellTower, SourceWiFi, SourceGPSFallback, SourceNetwork, SourceManual:
		return true
	}
	return false
}

// IsLowAccuracy tags the LBS sources that geofencing must ignore.
func IsLowAccuracy(source string) bool { return source == SourceCellTower }

// MapQuery parameterizes the latest-position read.
type MapQuery struct {
	TenantID      string
	GPSStaleAfter time.Duration
	SIMStaleAfter time.Duration
	Now           time.Time
}
