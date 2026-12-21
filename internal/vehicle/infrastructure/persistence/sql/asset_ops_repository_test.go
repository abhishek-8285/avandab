package sql

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/vehicle/domain/assetops"
)

const assetOpsTestSchema = `
CREATE TABLE vehicles (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    registration_number TEXT NOT NULL UNIQUE,
    vehicle_number TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'available',
    odometer REAL NOT NULL DEFAULT 0,
    current_mileage REAL,
    updated_at DATETIME
);
CREATE TABLE vehicle_ops_profiles (
    vehicle_id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    asset_class TEXT NOT NULL DEFAULT 'prime_mover',
    asset_subtype TEXT,
    engine_hours REAL NOT NULL DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE trailer_couplings (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    trailer_id TEXT NOT NULL,
    prime_mover_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'coupled' CHECK (status IN ('coupled','uncoupled')),
    coupled_at DATETIME NOT NULL,
    uncoupled_at DATETIME,
    prime_mover_odometer_km REAL,
    trailer_odometer_km REAL,
    uncoupled_odometer_km REAL,
    remarks TEXT NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX idx_trailer_couplings_active_trailer ON trailer_couplings(trailer_id) WHERE status = 'coupled';
CREATE UNIQUE INDEX idx_trailer_couplings_active_tractor ON trailer_couplings(prime_mover_id) WHERE status = 'coupled';
CREATE TABLE equipment_site_assignments (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    machine_id TEXT NOT NULL,
    facility_id TEXT,
    site_label TEXT NOT NULL DEFAULT '',
    active_from DATETIME NOT NULL,
    active_to DATETIME,
    assigned_by TEXT,
    notes TEXT NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE engine_runtime_sessions (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    machine_id TEXT NOT NULL,
    driver_id TEXT,
    facility_id TEXT,
    engine_on_at DATETIME NOT NULL,
    engine_off_at DATETIME,
    engine_hours REAL NOT NULL DEFAULT 0 CHECK (engine_hours >= 0),
    idle_hours REAL NOT NULL DEFAULT 0 CHECK (idle_hours >= 0),
    fuel_consumed_litres REAL NOT NULL DEFAULT 0 CHECK (fuel_consumed_litres >= 0),
    source TEXT NOT NULL DEFAULT 'telemetry',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    CHECK (idle_hours <= engine_hours)
);
CREATE UNIQUE INDEX idx_engine_runtime_open_machine ON engine_runtime_sessions(machine_id) WHERE engine_off_at IS NULL;
CREATE TABLE maintenance_plans (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL,
    vehicle_id TEXT NOT NULL,
    plan_number TEXT NOT NULL,
    service_type TEXT NOT NULL,
    cycle_interval_hours REAL,
    last_scheduled_hours REAL,
    next_due_hours REAL,
    call_horizon_percent REAL DEFAULT 100,
    status TEXT NOT NULL DEFAULT 'active',
    updated_at DATETIME
);
`

func setupAssetOpsTestDB(t *testing.T) (*sql.DB, *AssetOpsRepository) {
	t.Helper()
	name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	dbConn, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared")
	require.NoError(t, err)
	t.Cleanup(func() { _ = dbConn.Close() })
	_, err = dbConn.Exec(assetOpsTestSchema)
	require.NoError(t, err)
	return dbConn, NewAssetOpsRepository(dbConn)
}

func insertAssetVehicle(t *testing.T, dbConn *sql.DB, tenant, id string, odometer float64) {
	t.Helper()
	_, err := dbConn.Exec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, status, odometer)
		VALUES ($1,$2,$3,$4,'available',$5)`, id, tenant, "REG-"+id, "V-"+id, odometer)
	require.NoError(t, err)
}

func TestAssetOpsRepository_ProfileTenantIsolation(t *testing.T) {
	ctx := context.Background()
	dbConn, repo := setupAssetOpsTestDB(t)
	insertAssetVehicle(t, dbConn, "t1", "v1", 0)
	insertAssetVehicle(t, dbConn, "t2", "v2", 0)

	require.NoError(t, repo.UpsertProfile(ctx, assetops.Profile{VehicleID: "v1", TenantID: "t1", AssetClass: assetops.AssetClassTrailer}))
	require.NoError(t, repo.UpsertProfile(ctx, assetops.Profile{VehicleID: "v2", TenantID: "t2", AssetClass: assetops.AssetClassMachinery, AssetSubtype: assetops.SubtypeCrane}))

	got, err := repo.GetProfile(ctx, "t1", "v1")
	require.NoError(t, err)
	assert.Equal(t, assetops.AssetClassTrailer, got.AssetClass)

	_, err = repo.GetProfile(ctx, "t2", "v1")
	require.ErrorIs(t, err, sql.ErrNoRows)

	rows, total, err := repo.ListByClass(ctx, "t1", assetops.AssetClassTrailer, 10, 0)
	require.NoError(t, err)
	assert.EqualValues(t, 1, total)
	require.Len(t, rows, 1)
	assert.Equal(t, "v1", rows[0].ID)

	_, total, err = repo.ListByClass(ctx, "t2", assetops.AssetClassTrailer, 10, 0)
	require.NoError(t, err)
	assert.EqualValues(t, 0, total)

	// A different tenant can never overwrite the profile.
	err = repo.UpsertProfile(ctx, assetops.Profile{VehicleID: "v1", TenantID: "t2", AssetClass: assetops.AssetClassMachinery})
	require.Error(t, err)
	got, err = repo.GetProfile(ctx, "t1", "v1")
	require.NoError(t, err)
	assert.Equal(t, assetops.AssetClassTrailer, got.AssetClass)
}

func TestAssetOpsRepository_CouplingInvariantsAndUncouple(t *testing.T) {
	ctx := context.Background()
	dbConn, repo := setupAssetOpsTestDB(t)
	for _, id := range []string{"tr1", "tr2", "pm1", "pm2"} {
		insertAssetVehicle(t, dbConn, "t1", id, 1000)
	}

	now := time.Now().UTC().Truncate(time.Second)
	odo1, odo2 := 1000.0, 100.0
	require.NoError(t, repo.InsertCoupling(ctx, assetops.Coupling{
		ID: "c1", TenantID: "t1", TrailerID: "tr1", PrimeMoverID: "pm1",
		Status: "coupled", CoupledAt: now, PrimeMoverOdometerKM: &odo1, TrailerOdometerKM: &odo2,
	}))

	// One active coupling per trailer and per tractor.
	require.ErrorIs(t, repo.InsertCoupling(ctx, assetops.Coupling{
		ID: "c2", TenantID: "t1", TrailerID: "tr1", PrimeMoverID: "pm2", Status: "coupled", CoupledAt: now,
	}), assetops.ErrAlreadyCoupled)
	require.ErrorIs(t, repo.InsertCoupling(ctx, assetops.Coupling{
		ID: "c3", TenantID: "t1", TrailerID: "tr2", PrimeMoverID: "pm1", Status: "coupled", CoupledAt: now,
	}), assetops.ErrAlreadyCoupled)

	active, err := repo.ActiveCouplingByTrailer(ctx, "t1", "tr1")
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, "pm1", active.PrimeMoverID)

	cross, err := repo.ActiveCouplingByTrailer(ctx, "t2", "tr1")
	require.NoError(t, err)
	assert.Nil(t, cross)

	// Uncouple at 1250km on the tractor: 250km accumulate on the trailer.
	require.NoError(t, repo.Uncouple(ctx, "t1", "c1", now.Add(time.Hour), 1250, 350))
	var trailerOdo float64
	require.NoError(t, dbConn.QueryRow(`SELECT odometer FROM vehicles WHERE id='tr1'`).Scan(&trailerOdo))
	assert.Equal(t, 350.0, trailerOdo)

	active, err = repo.ActiveCouplingByTrailer(ctx, "t1", "tr1")
	require.NoError(t, err)
	assert.Nil(t, active)

	// After closing, the trailer can be coupled again.
	require.NoError(t, repo.InsertCoupling(ctx, assetops.Coupling{
		ID: "c4", TenantID: "t1", TrailerID: "tr1", PrimeMoverID: "pm2", Status: "coupled", CoupledAt: now,
	}))
}

func TestAssetOpsRepository_MachinerySatellites(t *testing.T) {
	ctx := context.Background()
	dbConn, repo := setupAssetOpsTestDB(t)
	insertAssetVehicle(t, dbConn, "t1", "m1", 0)

	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, repo.AssignSite(ctx, assetops.SiteAssignment{
		ID: "a1", TenantID: "t1", MachineID: "m1", SiteLabel: "Site A", ActiveFrom: now,
	}))
	require.NoError(t, repo.AssignSite(ctx, assetops.SiteAssignment{
		ID: "a2", TenantID: "t1", MachineID: "m1", SiteLabel: "Site B", ActiveFrom: now.Add(time.Hour),
	}))
	active, err := repo.ActiveSite(ctx, "t1", "m1")
	require.NoError(t, err)
	require.NotNil(t, active)
	assert.Equal(t, "a2", active.ID)

	var activeCount int
	require.NoError(t, dbConn.QueryRow(`SELECT COUNT(*) FROM equipment_site_assignments WHERE machine_id='m1' AND active_to IS NULL`).Scan(&activeCount))
	assert.Equal(t, 1, activeCount)

	// Only one open engine session per machine.
	require.NoError(t, repo.InsertSession(ctx, assetops.EngineSession{
		ID: "s1", TenantID: "t1", MachineID: "m1", EngineOnAt: now, Source: "manual",
	}))
	require.ErrorIs(t, repo.InsertSession(ctx, assetops.EngineSession{
		ID: "s2", TenantID: "t1", MachineID: "m1", EngineOnAt: now.Add(time.Minute), Source: "manual",
	}), assetops.ErrSessionOpen)
	open, err := repo.OpenSession(ctx, "t1", "m1")
	require.NoError(t, err)
	require.NotNil(t, open)
	assert.Equal(t, "s1", open.ID)

	// Close once, never twice.
	require.NoError(t, repo.CloseSession(ctx, "t1", "s1", "m1", now.Add(2*time.Hour), 10, 2, 5, 110))
	require.ErrorIs(t, repo.CloseSession(ctx, "t1", "s1", "m1", now.Add(3*time.Hour), 12, 2, 6, 112), assetops.ErrNoOpenSession)
	open, err = repo.OpenSession(ctx, "t1", "m1")
	require.NoError(t, err)
	assert.Nil(t, open)

	// Hour plans are tenant scoped and projectable.
	_, err = dbConn.Exec(`INSERT INTO maintenance_plans (id, tenant_id, vehicle_id, plan_number, service_type, cycle_interval_hours, last_scheduled_hours, call_horizon_percent)
		VALUES ('p1','t1','m1','MP-1','oil_change',250,1000,100)`)
	require.NoError(t, err)
	plans, err := repo.HourPlans(ctx, "t1", "m1")
	require.NoError(t, err)
	require.Len(t, plans, 1)
	assert.Equal(t, 250.0, plans[0].CycleIntervalHours)
	plansOtherTenant, err := repo.HourPlans(ctx, "t2", "m1")
	require.NoError(t, err)
	assert.Empty(t, plansOtherTenant)

	require.NoError(t, repo.UpdatePlanNextDue(ctx, "t1", "p1", 1250))
	var next sql.NullFloat64
	require.NoError(t, dbConn.QueryRow(`SELECT next_due_hours FROM maintenance_plans WHERE id='p1'`).Scan(&next))
	assert.Equal(t, 1250.0, next.Float64)
}
