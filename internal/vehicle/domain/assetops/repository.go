package assetops

import (
	"context"
	"time"
)

// Profile is the vehicle_ops_profiles satellite row.
type Profile struct {
	VehicleID    string
	TenantID     string
	AssetClass   AssetClass
	AssetSubtype string
	EngineHours  float64
}

// AssetSummary is one registry row (vehicle master joined with its profile).
type AssetSummary struct {
	ID                 string
	RegistrationNumber string
	VehicleNumber      string
	Status             string
	Odometer           float64
	AssetClass         AssetClass
	AssetSubtype       string
	EngineHours        float64
}

// Coupling is one trailer_couplings history row.
type Coupling struct {
	ID                   string
	TenantID             string
	TrailerID            string
	PrimeMoverID         string
	Status               string
	CoupledAt            time.Time
	UncoupledAt          *time.Time
	PrimeMoverOdometerKM *float64
	TrailerOdometerKM    *float64
	UncoupledOdometerKM  *float64
	Remarks              string
}

// SiteAssignment is one equipment_site_assignments row.
type SiteAssignment struct {
	ID         string
	TenantID   string
	MachineID  string
	FacilityID string
	SiteLabel  string
	ActiveFrom time.Time
	ActiveTo   *time.Time
	AssignedBy string
	Notes      string
}

// EngineSession is one engine_runtime_sessions row.
type EngineSession struct {
	ID          string
	TenantID    string
	MachineID   string
	DriverID    string
	FacilityID  string
	EngineOnAt  time.Time
	EngineOffAt *time.Time
	EngineHours float64
	IdleHours   float64
	FuelLitres  float64
	Source      string
}

// HourPlan is the hour-based projection fields of a maintenance plan.
type HourPlan struct {
	ID                 string
	PlanNumber         string
	ServiceType        string
	CycleIntervalHours float64
	LastScheduledHours *float64
	NextDueHours       *float64
	CallHorizonPercent float64
}

// Repository persists the asset-class satellites. Every read is tenant
// scoped; a cross-tenant id is indistinguishable from a missing one.
type Repository interface {
	UpsertProfile(ctx context.Context, p Profile) error
	GetProfile(ctx context.Context, tenantID, vehicleID string) (Profile, error)
	ListByClass(ctx context.Context, tenantID string, class AssetClass, limit, offset int) ([]AssetSummary, int64, error)

	VehicleOdometer(ctx context.Context, tenantID, vehicleID string) (float64, error)
	SetVehicleOdometer(ctx context.Context, tenantID, vehicleID string, odo float64) error

	ActiveCouplingByTrailer(ctx context.Context, tenantID, trailerID string) (*Coupling, error)
	ActiveCouplingByTractor(ctx context.Context, tenantID, tractorID string) (*Coupling, error)
	InsertCoupling(ctx context.Context, c Coupling) error
	Uncouple(ctx context.Context, tenantID, couplingID string, at time.Time, uncoupledOdo, trailerOdo float64) error
	ListCouplings(ctx context.Context, tenantID, trailerID string, limit int) ([]Coupling, error)

	ActiveSite(ctx context.Context, tenantID, machineID string) (*SiteAssignment, error)
	AssignSite(ctx context.Context, a SiteAssignment) error

	OpenSession(ctx context.Context, tenantID, machineID string) (*EngineSession, error)
	InsertSession(ctx context.Context, s EngineSession) error
	CloseSession(ctx context.Context, tenantID, sessionID, machineID string, at time.Time, engineHours, idleHours, fuelLitres, newMeter float64) error
	ListSessions(ctx context.Context, tenantID, machineID string, limit int) ([]EngineSession, error)

	HourPlans(ctx context.Context, tenantID, machineID string) ([]HourPlan, error)
	UpdatePlanNextDue(ctx context.Context, tenantID, planID string, nextDue float64) error
}
