package lrdoc_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/lrdoc"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_lrdoc_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	require.NoError(t, err)
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type fixture struct {
	db  *sql.DB
	svc *lrdoc.Service
}

func testNow() time.Time { return time.Date(2026, 11, 10, 9, 0, 0, 0, time.Local) }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := newTestDB(t)
	svc := lrdoc.NewService(lrdoc.NewSQLRepository(db)).WithClock(func() time.Time { return testNow() })
	mustExec(t, db, `INSERT INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Alpha', 'alpha-lrdoc'), ('tenant-b', 'Beta', 'beta-lrdoc')`)
	mustExec(t, db, `INSERT INTO facilities (id, tenant_id, facility_code, name, facility_type) VALUES
		('fac-a', 'tenant-a', 'FAC-A', 'Alpha Depot', 'depot'),
		('fac-a2', 'tenant-a', 'FAC-A2', 'Alpha Hub', 'hub'),
		('fac-b', 'tenant-b', 'FAC-B', 'Beta Depot', 'depot')`)
	mustExec(t, db, `INSERT INTO customers (id, tenant_id, name, phone, gst, address) VALUES
		('cust-a', 'tenant-a', 'Shipper Pvt Ltd', '9000000001', '27AAAAA0000A1Z5', 'Mumbai, MH'),
		('cust-b', 'tenant-b', 'Other Shipper', '9000000002', '29BBBBB0000B1Z5', 'Bengaluru, KA')`)
	mustExec(t, db, `INSERT INTO routes (id, tenant_id, source, destination, distance, estimated_hours, standard_fare) VALUES
		('route-a', 'tenant-a', 'Mumbai', 'Pune', 150, 4, 12000),
		('route-b', 'tenant-b', 'Bengaluru', 'Chennai', 350, 8, 20000)`)
	mustExec(t, db, `INSERT INTO bookings (id, booking_number, customer_id, pickup_date, route_id, vehicle_type, passengers, price, status, tenant_id, version, cargo_weight, notes, pickup_facility_id, drop_facility_id)
		VALUES ('bkg-a', 'BK-A-1', 'cust-a', datetime('now'), 'route-a', 'truck', 1, 15000, 'confirmed', 'tenant-a', 1, 750, 'Machinery spares', 'fac-a', 'fac-a2')`)
	mustExec(t, db, `INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity) VALUES
		('veh-a', 'tenant-a', 'MH12AA0001', 'V-A', 'truck', 20000),
		('veh-b', 'tenant-b', 'KA01BB0001', 'V-B', 'truck', 20000)`)
	mustExec(t, db, `INSERT INTO drivers (id, tenant_id, driver_id, first_name, last_name, phone) VALUES
		('drv-a', 'tenant-a', 'D-A', 'Ravi', 'Kumar', '9000000003')`)
	mustExec(t, db, `INSERT INTO trips (id, trip_number, booking_id, route_id, departure_time, status, tenant_id, version, vehicle_id, driver_id) VALUES
		('trip-a', 'TRIP-A-1', 'bkg-a', 'route-a', datetime('now'), 'assigned', 'tenant-a', 1, 'veh-a', 'drv-a'),
		('trip-a2', 'TRIP-A-2', 'bkg-a', 'route-a', datetime('now'), 'assigned', 'tenant-a', 1, 'veh-a', 'drv-a')`)
	return &fixture{db: db, svc: svc}
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	require.NoError(t, err, q)
}

func createLR(t *testing.T, f *fixture, tenant string, in lrdoc.CreateLRInput) *lrdoc.LR {
	t.Helper()
	lr, err := f.svc.CreateLR(context.Background(), tenant, in, "user-1")
	require.NoError(t, err)
	return lr
}

func baseLRInput() lrdoc.CreateLRInput {
	return lrdoc.CreateLRInput{
		ConsignorName: "Shipper", ConsigneeName: "Receiver",
		MaterialDescription: "Steel coils", Packages: 3, WeightKg: 1200,
		FreightAmount: 5000,
	}
}

func TestNumberingIsPerTypeAndTenant(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	lr1 := createLR(t, f, "tenant-a", baseLRInput())
	lr2 := createLR(t, f, "tenant-a", baseLRInput())
	assert.Equal(t, "LR/2026-27/0001", lr1.LRNumber)
	assert.Equal(t, "LR/2026-27/0002", lr2.LRNumber)

	// A different document type has its own series.
	hs, err := f.svc.CreateHireSlip(ctx, "tenant-a", lrdoc.CreateHireSlipInput{BrokerName: "Broker", HireRate: 10000}, "user-1")
	require.NoError(t, err)
	assert.Equal(t, "HS/2026-27/0001", hs.HireSlipNumber)

	// Another tenant restarts at 1: no cross-tenant number leak.
	lrb := createLR(t, f, "tenant-b", baseLRInput())
	assert.Equal(t, "LR/2026-27/0001", lrb.LRNumber)
}

func TestLRInheritsFromBooking(t *testing.T) {
	f := newFixture(t)
	lr := createLR(t, f, "tenant-a", lrdoc.CreateLRInput{BookingID: "bkg-a"})
	require.NotNil(t, lr.BookingID)
	assert.Equal(t, "bkg-a", *lr.BookingID)
	assert.Equal(t, "Alpha Depot", lr.ConsignorName) // pickup facility wins
	assert.Equal(t, "27AAAAA0000A1Z5", lr.ConsignorGSTIN)
	assert.Equal(t, "Alpha Hub", lr.ConsigneeName) // drop facility
	assert.Equal(t, "Pune", lr.ConsigneeAddress)
	assert.Equal(t, "Machinery spares", lr.MaterialDescription)
	assert.Equal(t, 1, lr.Packages)
	assert.Equal(t, 750.0, lr.WeightKg)
	assert.Equal(t, 15000.0, lr.FreightAmount)

	// Explicit input overrides inheritance.
	over := createLR(t, f, "tenant-a", lrdoc.CreateLRInput{BookingID: "bkg-a", ConsigneeName: "Named Receiver", MaterialDescription: "Custom"})
	assert.Equal(t, "Named Receiver", over.ConsigneeName)
	assert.Equal(t, "Custom", over.MaterialDescription)
}

func TestMultiLRTripBothDirections(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	lr1 := createLR(t, f, "tenant-a", baseLRInput())
	lr2 := createLR(t, f, "tenant-a", baseLRInput())

	require.NoError(t, f.svc.LinkLRTrip(ctx, "tenant-a", lr1.ID, "trip-a", "user-1"))
	require.NoError(t, f.svc.LinkLRTrip(ctx, "tenant-a", lr2.ID, "trip-a", "user-1"))
	require.NoError(t, f.svc.LinkLRTrip(ctx, "tenant-a", lr1.ID, "trip-a2", "user-1"))
	// Idempotent re-link.
	require.NoError(t, f.svc.LinkLRTrip(ctx, "tenant-a", lr1.ID, "trip-a", "user-1"))

	got, err := f.svc.GetLR(ctx, "tenant-a", lr1.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"trip-a", "trip-a2"}, got.TripIDs)

	// One trip -> many LRs.
	list, total, err := f.svc.ListLRs(ctx, "tenant-a", lrdoc.Filter{TripID: "trip-a"})
	require.NoError(t, err)
	assert.Equal(t, 2, total)
	assert.Len(t, list, 2)
}

func TestHireSlipBalanceMath(t *testing.T) {
	tds, bal := lrdoc.HireBalance(10000, 3000, 2)
	assert.Equal(t, 200.0, tds)
	assert.Equal(t, 6800.0, bal)

	// Rounding to paise.
	tds, bal = lrdoc.HireBalance(1234.56, 100, 1.5)
	assert.Equal(t, 18.52, tds)
	assert.Equal(t, 1116.04, bal)

	f := newFixture(t)
	ctx := context.Background()
	hs, err := f.svc.CreateHireSlip(ctx, "tenant-a", lrdoc.CreateHireSlipInput{
		TripID: "trip-a", VehicleID: "veh-a", BrokerName: "Market Broker",
		HireRate: 10000, AdvanceAmount: 3000, TDSRate: 2,
	}, "user-1")
	require.NoError(t, err)
	assert.Equal(t, 200.0, hs.TDSAmount)
	assert.Equal(t, 6800.0, hs.BalanceAmount)

	// Advance plus TDS above the hire rate is rejected.
	_, err = f.svc.CreateHireSlip(ctx, "tenant-a", lrdoc.CreateHireSlipInput{
		BrokerName: "B", HireRate: 1000, AdvanceAmount: 1200,
	}, "user-1")
	assert.ErrorIs(t, err, lrdoc.ErrInvalid)
}

func TestChallanAggregatesLRs(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	lr1 := createLR(t, f, "tenant-a", lrdoc.CreateLRInput{ConsignorName: "S", ConsigneeName: "R", MaterialDescription: "A", Packages: 2, WeightKg: 100})
	lr2 := createLR(t, f, "tenant-a", lrdoc.CreateLRInput{ConsignorName: "S", ConsigneeName: "R", MaterialDescription: "B", Packages: 4, WeightKg: 250})

	// Only ISSUED LRs can be loaded.
	_, err := f.svc.CreateLoadingChallan(ctx, "tenant-a", lrdoc.CreateLoadingChallanInput{VehicleID: "veh-a", LRIDs: []string{lr1.ID}}, "user-1")
	assert.ErrorIs(t, err, lrdoc.ErrLifecycle)

	for _, lr := range []*lrdoc.LR{lr1, lr2} {
		_, err := f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.LRStatusIssued)
		require.NoError(t, err)
	}

	c, err := f.svc.CreateLoadingChallan(ctx, "tenant-a", lrdoc.CreateLoadingChallanInput{
		TripID: "trip-a", VehicleID: "veh-a", LRIDs: []string{lr1.ID, lr2.ID}, HandedOverTo: "Driver",
	}, "user-1")
	require.NoError(t, err)
	assert.Equal(t, 6, c.TotalPackages)
	assert.Equal(t, 350.0, c.TotalWeightKg)
	assert.Len(t, c.LRs, 2)

	// An LR can only be on one challan.
	_, err = f.svc.CreateLoadingChallan(ctx, "tenant-a", lrdoc.CreateLoadingChallanInput{VehicleID: "veh-a", LRIDs: []string{lr1.ID}}, "user-1")
	assert.ErrorIs(t, err, lrdoc.ErrConflict)

	// Handover lifecycle: LOADED -> HANDED_OVER, then guarded.
	c, err = f.svc.HandoverChallan(ctx, "tenant-a", c.ID, "Receiver", "Warehouse")
	require.NoError(t, err)
	assert.Equal(t, lrdoc.ChallanStatusHandedOver, c.Status)
	_, err = f.svc.HandoverChallan(ctx, "tenant-a", c.ID, "X", "Y")
	assert.ErrorIs(t, err, lrdoc.ErrLifecycle)
}

func TestChallanCancelReleasesLRs(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	lr := createLR(t, f, "tenant-a", baseLRInput())
	_, err := f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.LRStatusIssued)
	require.NoError(t, err)
	c, err := f.svc.CreateLoadingChallan(ctx, "tenant-a", lrdoc.CreateLoadingChallanInput{VehicleID: "veh-a", LRIDs: []string{lr.ID}}, "user-1")
	require.NoError(t, err)

	// The loaded LR cannot be cancelled underneath the challan.
	_, err = f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.LRStatusCancelled)
	assert.ErrorIs(t, err, lrdoc.ErrLifecycle)

	// Cancelling the challan returns the LR to the ISSUED pool.
	_, err = f.svc.Transition(ctx, "tenant-a", lrdoc.KindLoadingChallan, c.ID, lrdoc.ChallanStatusCancelled)
	require.NoError(t, err)
	got, err := f.svc.GetLR(ctx, "tenant-a", lr.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LoadingChallanID)
	assert.Equal(t, lrdoc.LRStatusIssued, got.Status)
}

func TestArrivalShortageDamageAndGatePassInheritance(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	mustExec(t, f.db, `INSERT INTO yard_visits (id, tenant_id, facility_id, vehicle_id, trip_id, purpose, status, gate_pass_number)
		VALUES ('visit-a', 'tenant-a', 'fac-a', 'veh-a', 'trip-a', 'LOADING', 'OPEN', 'GP-77')`)

	a, err := f.svc.CreateArrival(ctx, "tenant-a", lrdoc.CreateArrivalInput{
		TripID: "trip-a", VehicleID: "veh-a", ExpectedPackages: 10, ReceivedPackages: 8, DamagedPackages: 1,
	}, "user-1")
	require.NoError(t, err)
	assert.Equal(t, 2, a.ShortagePackages)
	assert.True(t, a.HasShortage())
	assert.True(t, a.HasDamage())
	assert.Equal(t, "GP-77", a.GatePassNumber, "gate pass inherited from the open yard visit")
	require.NotNil(t, a.YardVisitID)
	assert.Equal(t, "visit-a", *a.YardVisitID)
	assert.Equal(t, "LAR/2026-27/0001", a.ArrivalNumber)
	require.NotNil(t, a.DetentionStartAt, "detention starts at reporting by default")

	// Received more than expected is rejected.
	_, err = f.svc.CreateArrival(ctx, "tenant-a", lrdoc.CreateArrivalInput{VehicleID: "veh-a", ExpectedPackages: 2, ReceivedPackages: 3}, "user-1")
	assert.ErrorIs(t, err, lrdoc.ErrInvalid)
}

func TestLifecycleGuards(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	lr := createLR(t, f, "tenant-a", baseLRInput())

	// DRAFT -> DELIVERED skips ISSUED/IN_TRANSIT.
	_, err := f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.LRStatusDelivered)
	assert.ErrorIs(t, err, lrdoc.ErrLifecycle)

	status, err := f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.LRStatusIssued)
	require.NoError(t, err)
	assert.Equal(t, lrdoc.LRStatusIssued, status)

	// A hire slip status is not valid on an LR.
	_, err = f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.HireStatusSettled)
	assert.ErrorIs(t, err, lrdoc.ErrInvalid)

	// Cancelled is terminal.
	_, err = f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.LRStatusCancelled)
	require.NoError(t, err)
	_, err = f.svc.Transition(ctx, "tenant-a", lrdoc.KindLR, lr.ID, lrdoc.LRStatusInTransit)
	assert.ErrorIs(t, err, lrdoc.ErrLifecycle)
}

func TestTenantIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	lr := createLR(t, f, "tenant-a", baseLRInput())

	_, err := f.svc.GetLR(ctx, "tenant-b", lr.ID)
	assert.ErrorIs(t, err, lrdoc.ErrNotFound)

	// Cannot link a foreign LR to a trip.
	err = f.svc.LinkLRTrip(ctx, "tenant-b", lr.ID, "trip-a", "user-1")
	assert.ErrorIs(t, err, lrdoc.ErrNotFound)

	// Cancelled list filters never cross tenants.
	list, total, err := f.svc.ListLRs(ctx, "tenant-b", lrdoc.Filter{})
	require.NoError(t, err)
	assert.Zero(t, total)
	assert.Empty(t, list)
}

func TestValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_, err := f.svc.CreateLR(ctx, "tenant-a", lrdoc.CreateLRInput{ConsignorName: "S"}, "u")
	assert.ErrorIs(t, err, lrdoc.ErrInvalid)

	_, err = f.svc.CreateLR(ctx, "", baseLRInput(), "u")
	assert.ErrorIs(t, err, lrdoc.ErrInvalid)

	// Unknown booking is a tenant-scoped not-found, never a cross-tenant read.
	_, err = f.svc.CreateLR(ctx, "tenant-b", lrdoc.CreateLRInput{BookingID: "bkg-a"}, "u")
	assert.True(t, errors.Is(err, lrdoc.ErrNotFound))
}

func TestParseKind_PluralSlugs(t *testing.T) {
	cases := map[string]lrdoc.Kind{
		"lr":               lrdoc.KindLR,
		"lrs":              lrdoc.KindLR,
		"hire-slip":        lrdoc.KindHireSlip,
		"hire-slips":       lrdoc.KindHireSlip,
		"hireslips":        lrdoc.KindHireSlip,
		"challan":          lrdoc.KindLoadingChallan,
		"challans":         lrdoc.KindLoadingChallan,
		"loading-challans": lrdoc.KindLoadingChallan,
		"arrival":          lrdoc.KindArrival,
		"arrivals":         lrdoc.KindArrival,
		"lorry-arrivals":   lrdoc.KindArrival,
	}
	for slug, want := range cases {
		got, err := lrdoc.ParseKind(slug)
		require.NoError(t, err, "slug %q should parse", slug)
		assert.Equal(t, want, got, "slug %q", slug)
	}
}

