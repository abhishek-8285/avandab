package loadplan_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/loadplan"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_loadplan_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	migrationsDir := "../../db/migrations"
	if _, err := os.Stat(migrationsDir); os.IsNotExist(err) {
		for _, cand := range []string{"db/migrations", "../db/migrations", "../../db/migrations"} {
			if _, err := os.Stat(cand); err == nil {
				migrationsDir = cand
				break
			}
		}
	}
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, migrationsDir))

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'),
		('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return db
}

type seed struct {
	tripID    string
	vehicleID string
	bookingID string
}

func seedFleet(t *testing.T, db *sql.DB, tenant, suffix string, withBooking bool) seed {
	t.Helper()
	s := seed{
		tripID:    "trip-" + suffix,
		vehicleID: "veh-" + suffix,
		bookingID: "bk-" + suffix,
	}
	_, err := db.Exec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, fuel_type, status)
		VALUES ($1,$2,$3,$4,'truck',15000,'diesel','available')`,
		s.vehicleID, tenant, "MH12-"+suffix, "V-"+suffix)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO routes (id, tenant_id, source, destination, distance, estimated_hours, standard_fare)
		VALUES ($1,$2,'Pune','Mumbai',150,3,9000)`, "rt-"+suffix, tenant)
	require.NoError(t, err)

	var bookingArg interface{}
	if withBooking {
		_, err = db.Exec(`INSERT INTO customers (id, tenant_id, name, phone) VALUES ($1,$2,$3,'+919000000000')`,
			"cust-"+suffix, tenant, "Customer "+suffix)
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO bookings (id, tenant_id, booking_number, customer_id, pickup_date, route_id, vehicle_type, price, cargo_weight, status)
			VALUES ($1,$2,$3,$4,$5,$6,'truck',5000,250,'confirmed')`,
			s.bookingID, tenant, "BK-"+suffix, "cust-"+suffix, time.Now(), "rt-"+suffix)
		require.NoError(t, err)
		bookingArg = s.bookingID
	}
	_, err = db.Exec(`INSERT INTO trips (id, tenant_id, trip_number, vehicle_id, booking_id, route_id, departure_time, status)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'draft')`,
		s.tripID, tenant, "TRIP-"+suffix, s.vehicleID, bookingArg, "rt-"+suffix, time.Now())
	require.NoError(t, err)
	return s
}

func seedStops(t *testing.T, db *sql.DB, tenant, tripID string) {
	t.Helper()
	rows := []struct {
		id   string
		seq  int
		typ  string
		name string
	}{
		{"stop-" + tripID + "-1", 1, "pickup", "Origin"},
		{"stop-" + tripID + "-2", 2, "drop", "Drop A"},
		{"stop-" + tripID + "-3", 3, "drop", "Drop B"},
	}
	for _, row := range rows {
		_, err := db.Exec(`INSERT INTO trip_stops (id, tenant_id, trip_id, stop_sequence, stop_type, location_name, address)
			VALUES ($1,$2,$3,$4,$5,$6,$6)`, row.id, tenant, tripID, row.seq, row.typ, row.name)
		require.NoError(t, err)
	}
}

func seedProfile(t *testing.T, db *sql.DB, tenant, vehicleID string, l, w, h int, payload float64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vehicle_load_profiles
		(vehicle_id, tenant_id, cargo_length_mm, cargo_width_mm, cargo_height_mm, payload_capacity_kg)
		VALUES ($1,$2,$3,$4,$5,$6)`, vehicleID, tenant, l, w, h, payload)
	require.NoError(t, err)
}

func addItem(t *testing.T, svc *loadplan.Service, tenant, planID string, in loadplan.ItemInput) *loadplan.Item {
	t.Helper()
	it, err := svc.AddItem(context.Background(), tenant, planID, in)
	require.NoError(t, err)
	return it
}

func TestCreateFromTripSnapshotsBayAndBookingItem(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "a", true)
	seedProfile(t, db, "tenant-a", s.vehicleID, 6000, 2400, 2600, 5000)
	svc := loadplan.NewService(db)

	plan, err := svc.CreateFromTrip(ctx, "tenant-a", s.tripID, "user-a")
	require.NoError(t, err)
	require.NotNil(t, plan.BayLengthMM)
	assert.Equal(t, 6000.0, *plan.BayLengthMM)
	assert.Equal(t, 2400.0, *plan.BayWidthMM)
	assert.Equal(t, 2600.0, *plan.BayHeightMM)
	require.NotNil(t, plan.MaxPayloadKG)
	assert.Equal(t, 5000.0, *plan.MaxPayloadKG)
	assert.Equal(t, s.vehicleID, plan.VehicleID)
	assert.Equal(t, loadplan.StatusDraft, plan.Status)
	require.Len(t, plan.Items, 1)
	assert.Equal(t, loadplan.SourceBooking, plan.Items[0].SourceType)
	assert.Equal(t, s.bookingID, plan.Items[0].SourceBookingID)
	assert.Equal(t, 250.0, plan.Items[0].WeightKG)
	assert.Equal(t, "BK-a", plan.Items[0].HandlingUnitCode)
	assert.InDelta(t, 5, plan.UtilizationPct, 1e-9)
}

func TestOneLivePlanPerTrip(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "a", false)
	svc := loadplan.NewService(db)

	first, err := svc.CreateFromTrip(ctx, "tenant-a", s.tripID, "user-a")
	require.NoError(t, err)
	_, err = svc.CreateFromTrip(ctx, "tenant-a", s.tripID, "user-a")
	assert.ErrorIs(t, err, loadplan.ErrLivePlanExists)

	_, err = svc.Transition(ctx, "tenant-a", first.ID, loadplan.StatusCancelled)
	require.NoError(t, err)

	second, err := svc.CreateFromTrip(ctx, "tenant-a", s.tripID, "user-a")
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, second.ID)
}

func TestPlacementValidationLeavesPlanUntouched(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "a", false)
	svc := loadplan.NewService(db)
	plan, err := svc.CreatePlan(ctx, "tenant-a", loadplan.CreatePlanInput{
		TripID: s.tripID, BayLengthMM: ptr(3000), BayWidthMM: ptr(3000), BayHeightMM: ptr(2000), MaxPayloadKG: ptr(1000),
	})
	require.NoError(t, err)

	base := addItem(t, svc, "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "HU-1", LengthMM: 1000, WidthMM: 1000, HeightMM: 500,
	})
	require.Equal(t, 0, base.StackLevel)

	_, err = svc.AddItem(ctx, "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "OVERLAP", LengthMM: 500, WidthMM: 500, HeightMM: 500, Placement: loadplan.Placement{PositionXMM: 500, PositionYMM: 500},
	})
	assert.ErrorIs(t, err, loadplan.ErrCollision)

	_, err = svc.AddItem(ctx, "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "OUT", LengthMM: 2500, WidthMM: 500, HeightMM: 500, Placement: loadplan.Placement{PositionXMM: 1000},
	})
	assert.ErrorIs(t, err, loadplan.ErrOutOfBounds)

	_, err = svc.AddItem(ctx, "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "ROT", LengthMM: 500, WidthMM: 500, HeightMM: 500, Placement: loadplan.Placement{RotationDeg: 45},
	})
	assert.ErrorIs(t, err, loadplan.ErrInvalidRotation)

	_, err = svc.AddItem(ctx, "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "FLOAT", LengthMM: 500, WidthMM: 500, HeightMM: 500, Placement: loadplan.Placement{StackLevel: 1, PositionZMM: 800},
	})
	assert.ErrorIs(t, err, loadplan.ErrUnsupportedStack)

	_, err = svc.PlaceItem(ctx, "tenant-a", plan.ID, base.ID, loadplan.Placement{PositionXMM: 2500, RotationDeg: 0})
	assert.ErrorIs(t, err, loadplan.ErrOutOfBounds)

	moved, err := svc.PlaceItem(ctx, "tenant-a", plan.ID, base.ID, loadplan.Placement{PositionXMM: 1000})
	require.NoError(t, err)
	assert.Equal(t, 1000.0, moved.PositionXMM)

	top := addItem(t, svc, "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "TOP", LengthMM: 500, WidthMM: 500, HeightMM: 300, Placement: loadplan.Placement{StackLevel: 1, PositionXMM: 1000, PositionZMM: 500},
	})
	assert.Equal(t, 1, top.StackLevel)

	reloaded, err := svc.GetPlan(ctx, "tenant-a", plan.ID)
	require.NoError(t, err)
	assert.Len(t, reloaded.Items, 2)

	// Moving the base out from under a stacked unit is refused.
	_, err = svc.PlaceItem(ctx, "tenant-a", plan.ID, base.ID, loadplan.Placement{PositionXMM: 0})
	assert.ErrorIs(t, err, loadplan.ErrUnsupportedStack)
	// Removing the supporting base is refused while the stack exists.
	assert.ErrorIs(t, svc.RemoveItem(ctx, "tenant-a", plan.ID, base.ID), loadplan.ErrUnsupportedStack)

	require.NoError(t, svc.RemoveItem(ctx, "tenant-a", plan.ID, top.ID))
	require.NoError(t, svc.RemoveItem(ctx, "tenant-a", plan.ID, base.ID))
	reloaded, err = svc.GetPlan(ctx, "tenant-a", plan.ID)
	require.NoError(t, err)
	assert.Len(t, reloaded.Items, 0)
}

func TestUtilizationOverloadIsFlaggedButStoredClamped(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "a", false)
	svc := loadplan.NewService(db)
	plan, err := svc.CreatePlan(ctx, "tenant-a", loadplan.CreatePlanInput{
		TripID: s.tripID, BayLengthMM: ptr(2000), BayWidthMM: ptr(2000), BayHeightMM: ptr(1000), MaxPayloadKG: ptr(1000),
	})
	require.NoError(t, err)

	addItem(t, svc, "tenant-a", plan.ID, loadplan.ItemInput{HandlingUnitCode: "A", LengthMM: 1000, WidthMM: 1000, HeightMM: 1000, WeightKG: 500})
	addItem(t, svc, "tenant-a", plan.ID, loadplan.ItemInput{HandlingUnitCode: "B", LengthMM: 1000, WidthMM: 1000, HeightMM: 1000, WeightKG: 1000, Placement: loadplan.Placement{PositionXMM: 1000}})

	got, err := svc.GetPlan(ctx, "tenant-a", plan.ID)
	require.NoError(t, err)
	assert.Equal(t, 1500.0, got.PayloadWeightKG)
	assert.Equal(t, 100.0, got.UtilizationPct, "DB CHECK clamps at 100")
	assert.InDelta(t, 150, got.UtilizationRawPct, 1e-9)
	assert.True(t, got.Overload)
}

func TestSequenceByStopOrderPersists(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "a", true)
	seedStops(t, db, "tenant-a", s.tripID)
	svc := loadplan.NewService(db)

	plan, err := svc.CreateFromTrip(ctx, "tenant-a", s.tripID, "user-a")
	require.NoError(t, err)
	addItem(t, svc, "tenant-a", plan.ID, loadplan.ItemInput{HandlingUnitCode: "MANUAL", LengthMM: 100, WidthMM: 100, HeightMM: 100})

	groups, err := svc.Sequence(ctx, "tenant-a", plan.ID)
	require.NoError(t, err)
	require.Len(t, groups, 2)
	assert.Equal(t, 2, groups[0].StopSequence, "booking unloads at first drop")
	assert.Equal(t, 3, groups[1].StopSequence, "manual unloads at final stop")
	for _, g := range groups {
		for _, it := range g.Items {
			assert.Equal(t, g.StopSequence, it.UnloadSequence/1000)
		}
	}

	preview, err := svc.PreviewSequence(ctx, "tenant-a", plan.ID)
	require.NoError(t, err)
	assert.Equal(t, groups, preview, "persisted sequence must round-trip")
}

func TestTenantIsolationAndLifecycle(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-b", "b", false)
	svc := loadplan.NewService(db)
	plan, err := svc.CreateFromTrip(ctx, "tenant-b", s.tripID, "user-b")
	require.NoError(t, err)

	_, err = svc.GetPlan(ctx, "tenant-a", plan.ID)
	assert.ErrorIs(t, err, loadplan.ErrNotFound)
	_, err = svc.AddItem(ctx, "tenant-a", plan.ID, loadplan.ItemInput{LengthMM: 10})
	assert.ErrorIs(t, err, loadplan.ErrNotFound)
	_, err = svc.PlaceItem(ctx, "tenant-a", plan.ID, "nope", loadplan.Placement{})
	assert.ErrorIs(t, err, loadplan.ErrNotFound)
	assert.ErrorIs(t, svc.RemoveItem(ctx, "tenant-a", plan.ID, "nope"), loadplan.ErrNotFound)
	_, err = svc.Transition(ctx, "tenant-a", plan.ID, loadplan.StatusPlanning)
	assert.ErrorIs(t, err, loadplan.ErrNotFound)

	// Foreign plan is untouched and still visible to its owner.
	got, err := svc.GetPlan(ctx, "tenant-b", plan.ID)
	require.NoError(t, err)
	assert.Equal(t, loadplan.StatusDraft, got.Status)

	_, err = svc.Transition(ctx, "tenant-b", plan.ID, loadplan.StatusInTransit)
	assert.ErrorIs(t, err, loadplan.ErrInvalidTransition)

	for _, st := range []loadplan.Status{loadplan.StatusPlanning, loadplan.StatusPlanned, loadplan.StatusDispatched, loadplan.StatusInTransit, loadplan.StatusCompleted} {
		_, err = svc.Transition(ctx, "tenant-b", plan.ID, st)
		require.NoError(t, err, st)
	}
	done, err := svc.GetPlan(ctx, "tenant-b", plan.ID)
	require.NoError(t, err)
	assert.Equal(t, loadplan.StatusCompleted, done.Status)
}

// Terminal plans are frozen: no add, remove or resequence.
func TestTerminalPlanRejectsItemMutations(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "term", false)
	seedStops(t, db, "tenant-a", s.tripID)
	svc := loadplan.NewService(db)
	plan, err := svc.CreatePlan(ctx, "tenant-a", loadplan.CreatePlanInput{
		TripID: s.tripID, BayLengthMM: ptr(3000), BayWidthMM: ptr(3000), BayHeightMM: ptr(2000), MaxPayloadKG: ptr(1000),
	})
	require.NoError(t, err)
	it := addItem(t, svc, "tenant-a", plan.ID, loadplan.ItemInput{
		HandlingUnitCode: "HU-1", LengthMM: 1000, WidthMM: 1000, HeightMM: 500,
	})
	for _, st := range []loadplan.Status{
		loadplan.StatusPlanning, loadplan.StatusPlanned, loadplan.StatusDispatched,
		loadplan.StatusInTransit, loadplan.StatusCompleted,
	} {
		_, err = svc.Transition(ctx, "tenant-a", plan.ID, st)
		require.NoError(t, err)
	}
	assert.ErrorIs(t, svc.RemoveItem(ctx, "tenant-a", plan.ID, it.ID), loadplan.ErrInvalidTransition)
	_, err = svc.Sequence(ctx, "tenant-a", plan.ID)
	assert.ErrorIs(t, err, loadplan.ErrInvalidTransition)
}

// Cross-tenant vehicle/facility ids must be rejected at plan creation.
func TestCreatePlanRejectsForeignVehicleAndFacility(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	own := seedFleet(t, db, "tenant-a", "own", false)
	other := seedFleet(t, db, "tenant-b", "other", false)
	_, err := db.Exec(`INSERT INTO facilities (id, tenant_id, facility_code, name)
		VALUES ('fac-b','tenant-b','FB','Branch B')`)
	require.NoError(t, err)
	svc := loadplan.NewService(db)

	_, err = svc.CreatePlan(ctx, "tenant-a", loadplan.CreatePlanInput{VehicleID: other.vehicleID})
	assert.ErrorIs(t, err, loadplan.ErrNotFound)

	_, err = svc.CreatePlan(ctx, "tenant-a", loadplan.CreatePlanInput{FacilityID: "fac-b"})
	assert.ErrorIs(t, err, loadplan.ErrNotFound)

	plan, err := svc.CreatePlan(ctx, "tenant-a", loadplan.CreatePlanInput{VehicleID: own.vehicleID})
	require.NoError(t, err)
	assert.Equal(t, own.vehicleID, plan.VehicleID)
}

func TestSTOItemResolvesMaterial(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "a", false)
	svc := loadplan.NewService(db)
	plan, err := svc.CreatePlan(ctx, "tenant-a", loadplan.CreatePlanInput{
		TripID: s.tripID, BayLengthMM: ptr(5000), BayWidthMM: ptr(3000), BayHeightMM: ptr(3000),
	})
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO facilities (id, tenant_id, facility_code, name) VALUES ('fac-a','tenant-a','F1','Depot A'), ('fac-b','tenant-a','F2','Depot B')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO stock_transfer_orders
		(id, tenant_id, sto_number, origin_facility_id, destination_facility_id, material_code, material_description, quantity, uom, required_delivery_date, created_by)
		VALUES ('sto-a','tenant-a','STO-1','fac-a','fac-b','MAT-9','Steel coils',3,'pcs','2026-12-31','user-a')`)
	require.NoError(t, err)

	it, err := svc.AddItem(ctx, "tenant-a", plan.ID, loadplan.ItemInput{
		SourceType: loadplan.SourceSTO, SourceSTOID: "sto-a", LengthMM: 1200, WidthMM: 800, HeightMM: 600, WeightKG: 400,
	})
	require.NoError(t, err)
	assert.Equal(t, "MAT-9", it.MaterialCode)
	assert.Equal(t, "Steel coils", it.Description)

	_, err = svc.AddItem(ctx, "tenant-a", plan.ID, loadplan.ItemInput{SourceType: loadplan.SourceSTO, SourceSTOID: "missing"})
	assert.True(t, errors.Is(err, loadplan.ErrNotFound))
}

func ptr(v float64) *float64 { return &v }
