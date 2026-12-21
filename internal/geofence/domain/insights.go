package domain

import (
	"context"
	"fmt"
	"time"
)

// Geofence suggestion review statuses (geofence_suggestions.status CHECK).
const (
	SuggestionPending  = "pending"
	SuggestionApproved = "approved"
	SuggestionRejected = "rejected"
)

// Stoppage bucket kinds for the unknown-POI report.
const (
	StoppageKindZone    = "zone"
	StoppageKindUnknown = "unknown"
)

// StopRun is one contiguous low-speed dwell folded out of telemetry history.
// Lat/Lng are the mean position of the run so a stop at the edge of a zone is
// classified by where the vehicle actually stood, not by one noisy fix.
type StopRun struct {
	VehicleID  string
	Lat        float64
	Lng        float64
	StartedAt  time.Time
	EndedAt    time.Time
	PointCount int
}

// Dwell is the time the vehicle stood still in this run.
func (s StopRun) Dwell() time.Duration { return s.EndedAt.Sub(s.StartedAt) }

// DwellLabel renders a dwell as "2h 15m" / "45m" for templates.
func DwellLabel(seconds int64) string {
	if seconds <= 0 {
		return "0m"
	}
	h := seconds / 3600
	m := (seconds % 3600) / 60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dh %dm", h, m)
	}
}

// StopQuery selects the historical fixes folded into StopRuns.
type StopQuery struct {
	TenantID    string
	VehicleID   string // empty = all vehicles in the tenant
	From        time.Time
	To          time.Time
	MaxSpeedKMH float64
	MaxGap      time.Duration // split a run when fixes are further apart
	MaxDriftM   float64       // split a run when it creeps away from its start
	Limit       int
}

// GeofenceSuggestion is a candidate zone awaiting review.
type GeofenceSuggestion struct {
	ID               string
	TenantID         string
	Name             string
	Kind             string
	Shape            string
	CenterLat        float64
	CenterLng        float64
	RadiusM          float64
	StopCount        int
	DwellSeconds     int64
	VehicleCount     int
	SampleVehicleIDs string
	FirstSeen        *time.Time
	LastSeen         *time.Time
	Status           string
	GeofenceID       *string
	ReviewedBy       *string
	ReviewedAt       *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// DwellLabel renders the clustered dwell for templates.
func (s GeofenceSuggestion) DwellLabel() string { return DwellLabel(s.DwellSeconds) }

// StoppageRow is one line of the dwell report: a known zone or an unknown
// cluster of stops. SuggestionID links an unknown cluster to a pending
// auto-geofencing candidate, so the reviewer can jump straight to it.
type StoppageRow struct {
	Kind         string
	ZoneID       string
	SuggestionID string
	Name         string
	Lat          float64
	Lng          float64
	StopCount    int
	DwellSeconds int64
	VehicleCount int
	VehicleIDs   []string
}

// DwellLabel renders the grouped dwell for templates.
func (r StoppageRow) DwellLabel() string { return DwellLabel(r.DwellSeconds) }

// StoppageReport is the per-vehicle / date-range dwell split between known
// zones and unknown POIs.
type StoppageReport struct {
	TenantID       string
	VehicleID      string
	From           time.Time
	To             time.Time
	KnownSeconds   int64
	UnknownSeconds int64
	Rows           []StoppageRow
}

// KnownLabel renders the known-zone dwell for templates.
func (r StoppageReport) KnownLabel() string { return DwellLabel(r.KnownSeconds) }

// UnknownLabel renders the unknown-POI dwell for templates.
func (r StoppageReport) UnknownLabel() string { return DwellLabel(r.UnknownSeconds) }

// SuggestionRepository stores auto-geofencing candidates and reads the
// historical stop source. All methods honour repository.TxFromContext.
type SuggestionRepository interface {
	ListStopRuns(ctx context.Context, q StopQuery) ([]StopRun, error)
	ListSuggestions(ctx context.Context, tenantID, status string) ([]GeofenceSuggestion, error)
	FindSuggestion(ctx context.Context, tenantID, id string) (*GeofenceSuggestion, error)
	InsertSuggestion(ctx context.Context, s GeofenceSuggestion) error
	// MarkSuggestion moves a pending suggestion to approved/rejected. It
	// returns false when the row was no longer pending (a concurrent review
	// won), so approval never creates a second geofence.
	MarkSuggestion(ctx context.Context, tenantID, id, status string, geofenceID, reviewedBy *string, at time.Time) (bool, error)
}
