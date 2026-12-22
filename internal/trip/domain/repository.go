package domain

import (
	"context"
	"time"

	"transport-app/internal/shared"
	"transport-app/internal/trip/domain/aggregate"
)

// ActiveTripRepository is an optional capability: every non-terminal trip
// linked to a booking. Cancelling a booking must close all of them, not only
// the oldest row a :one lookup happens to return.
type ActiveTripRepository interface {
	FindActiveByBookingID(ctx context.Context, bookingID string, tenantID shared.TenantID) ([]*aggregate.TripAggregate, error)
}

// TripReadModel represents an optimized read model combining trip, driver, vehicle, and route details.
type TripReadModel struct {
	ID                        string
	TripNumber                string
	BookingID                 *string
	DriverID                  *string
	DriverDisplayID           string
	DriverFirstName           string
	DriverLastName            string
	VehicleID                 *string
	VehicleRegistrationNumber string
	VehicleNumber             string
	RouteID                   string
	RouteSource               string
	RouteDestination          string
	DepartureTime             time.Time
	ArrivalTime               *time.Time
	Status                    string
	Remarks                   string
	CreatedAt                 time.Time
	UpdatedAt                 time.Time
	StartedAt                 *time.Time
	ReachedPickupAt           *time.Time
	InTransitAt               *time.Time
	DeliveredAt               *time.Time
	CompletedAt               *time.Time
	CloseOdometer             *float64
	StartOdometer             *float64
	GateFacilityID            string
	ParentTripID              *string
	LegType                   string
	LegSequence               int
}

// LegReadModel is one secondary leg row for the parent trip page / leg list.
type LegReadModel struct {
	ID               string     `json:"id"`
	TripNumber       string     `json:"trip_number"`
	Status           string     `json:"status"`
	LegType          string     `json:"leg_type"`
	LegSequence      int        `json:"leg_sequence"`
	DriverID         *string    `json:"driver_id"`
	VehicleID        *string    `json:"vehicle_id"`
	VehicleNumber    string     `json:"vehicle_number"`
	RouteSource      string     `json:"route_source"`
	RouteDestination string     `json:"route_destination"`
	DepartureTime    time.Time  `json:"departure_time"`
	ArrivalTime      *time.Time `json:"arrival_time"`
	CompletedAt      *time.Time `json:"completed_at"`
}

// DailyRollup is one secondary_job_daily_rollups row.
type DailyRollup struct {
	TenantID        string  `json:"tenant_id"`
	RollupDate      string  `json:"rollup_date"`
	LegType         string  `json:"leg_type"`
	JobCount        int64   `json:"job_count"`
	CompletedCount  int64   `json:"completed_count"`
	DistanceKM      float64 `json:"distance_km"`
	ExpenseMinor    int64   `json:"expense_minor"`
	TollMinor       int64   `json:"toll_minor"`
	SettlementMinor int64   `json:"settlement_minor"`
	MarginMinor     int64   `json:"margin_minor"`
}

// SecondaryJobRepository is the leg/rollup capability of the trip store.
// Optional interface so existing mocks keep compiling.
type SecondaryJobRepository interface {
	// ListLegsByParent returns the parent's legs ordered by leg_sequence.
	ListLegsByParent(ctx context.Context, parentID string, tenantID shared.TenantID) ([]LegReadModel, error)
	// MaxLegSequence returns the highest leg sequence under parent (0 = none).
	MaxLegSequence(ctx context.Context, parentID string, tenantID shared.TenantID) (int, error)
	// LegSequenceTaken reports whether parent already has a leg at sequence.
	LegSequenceTaken(ctx context.Context, parentID string, sequence int, tenantID shared.TenantID) (bool, error)
	// RefreshDailyRollup recomputes the tenant/date rows for every leg type.
	RefreshDailyRollup(ctx context.Context, tenantID shared.TenantID, date string) error
	// ListDailyRollups reads the tenant's rollups in a date range (inclusive).
	ListDailyRollups(ctx context.Context, tenantID shared.TenantID, from, to string) ([]DailyRollup, error)
}

// ConflictInfo describes a trip that conflicts with a proposed assignment.
type ConflictInfo struct {
	ID            string
	TripNumber    string
	Status        string
	DepartureTime time.Time
	ArrivalTime   *time.Time
}

// TripRepository defines the contract for persisting and retrieving TripAggregates and Read Models.
type TripRepository interface {
	Save(ctx context.Context, t *aggregate.TripAggregate) error
	Find(ctx context.Context, id aggregate.TripID, tenantID shared.TenantID) (*aggregate.TripAggregate, error)
	FindByNumber(ctx context.Context, number string, tenantID shared.TenantID) (*aggregate.TripAggregate, error)
	FindByBookingID(ctx context.Context, bookingID string, tenantID shared.TenantID) (*aggregate.TripAggregate, error)
	FindByIdempotencyKey(ctx context.Context, key string, tenantID shared.TenantID) (*aggregate.TripAggregate, error)
	Exists(ctx context.Context, id aggregate.TripID, tenantID shared.TenantID) (bool, error)

	// Read Model Queries
	GetReadModel(ctx context.Context, id aggregate.TripID, tenantID shared.TenantID) (TripReadModel, error)
	SearchReadModels(ctx context.Context, tenantID shared.TenantID, query string, status string, limit int, offset int) ([]TripReadModel, int64, error)
	SearchReadModelsByDriver(ctx context.Context, tenantID shared.TenantID, driverIDs []string, query string, status string, limit int, offset int) ([]TripReadModel, int64, error)

	// Conflict Checks. The window bounds the trip being assigned: only
	// existing trips whose [departure, arrival] overlaps the window count.
	// A nil windowEnd means open-ended. Status-only checks over-blocked
	// drivers/vehicles forever, killing utilization at scale.
	CheckDriverConflict(ctx context.Context, driverID string, tenantID shared.TenantID, excludeTripID string, windowStart time.Time, windowEnd *time.Time) ([]ConflictInfo, error)
	CheckVehicleConflict(ctx context.Context, vehicleID string, tenantID shared.TenantID, excludeTripID string, windowStart time.Time, windowEnd *time.Time) ([]ConflictInfo, error)
}
