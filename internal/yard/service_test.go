package yard

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/shared/id"
)

func newYardTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_yard_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)

	migrationsDir := "../../db/migrations"
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, migrationsDir))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type fixture struct {
	db   *sql.DB
	repo *Repository
	svc  *Service
}

// newFixture seeds two tenants, one facility per tenant and two vehicles in
// tenant-a so cross-tenant checks have a real row to leak.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := newYardTestDB(t)
	mustExec(t, db, `INSERT INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Alpha', 'alpha'), ('tenant-b', 'Beta', 'beta')`)
	mustExec(t, db, `INSERT INTO facilities (id, tenant_id, facility_code, name, facility_type) VALUES
		('fac-a', 'tenant-a', 'FAC-A', 'Alpha Yard', 'depot'),
		('fac-b', 'tenant-b', 'FAC-B', 'Beta Yard', 'depot')`)
	mustExec(t, db, `INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity) VALUES
		('veh-1', 'tenant-a', 'MH12AA0001', 'V1', 'truck', 1000),
		('veh-2', 'tenant-a', 'MH12AA0002', 'V2', 'truck', 1000),
		('veh-b', 'tenant-b', 'KA01BB0001', 'VB', 'truck', 1000)`)
	mustExec(t, db, `INSERT INTO drivers (id, tenant_id, driver_id, first_name, last_name, phone) VALUES
		('drv-1', 'tenant-a', 'D1', 'Ravi', 'Kumar', '9000000001')`)

	repo := NewRepository(db)
	return &fixture{db: db, repo: repo, svc: NewService(repo, id.NewUUIDGenerator())}
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	require.NoError(t, err)
}

func fixedClock(t time.Time) func() time.Time { return func() time.Time { return t } }

func gateIn(t *testing.T, f *fixture, vehicleID string) *Visit {
	t.Helper()
	v, err := f.svc.GateIn(context.Background(), "tenant-a", "user-1", GateInInput{
		FacilityID: "fac-a", VehicleID: vehicleID, Purpose: VisitPurposeLoading, GateCode: "G1",
	})
	require.NoError(t, err)
	return v
}

func TestGateIn_OneOpenVisitPerVehicle(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.now = fixedClock(time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC))

	visit := gateIn(t, f, "veh-1")
	assert.Equal(t, VisitStatusOpen, visit.Status)

	_, err := f.svc.GateIn(ctx, "tenant-a", "user-1", GateInInput{FacilityID: "fac-a", VehicleID: "veh-1"})
	require.ErrorIs(t, err, ErrVehicleAlreadyInYard, "second gate-in must be rejected while the visit is open")

	closed, err := f.svc.GateOut(ctx, "tenant-a", "user-1", visit.ID, "G1", "done")
	require.NoError(t, err)
	assert.Equal(t, VisitStatusClosed, closed.Status)
	require.NotNil(t, closed.ExitedAt)
	require.NotNil(t, closed.TurnaroundMinutes)
	assert.EqualValues(t, 0, *closed.TurnaroundMinutes)

	again, err := f.svc.GateIn(ctx, "tenant-a", "user-1", GateInInput{FacilityID: "fac-a", VehicleID: "veh-1"})
	require.NoError(t, err, "after gate-out the vehicle may re-enter")
	assert.NotEqual(t, visit.ID, again.ID)

	_, err = f.svc.GateOut(ctx, "tenant-a", "user-1", visit.ID, "G1", "")
	require.ErrorIs(t, err, ErrVisitNotOpen, "a closed visit cannot be gated out twice")
}

func TestGateOut_TurnaroundAndAppendOnlyLedger(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	entered := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	f.svc.now = fixedClock(entered)
	visit := gateIn(t, f, "veh-1")

	f.svc.now = fixedClock(entered.Add(95 * time.Minute))
	closed, err := f.svc.GateOut(ctx, "tenant-a", "user-1", visit.ID, "G1", "loaded")
	require.NoError(t, err)
	require.NotNil(t, closed.TurnaroundMinutes)
	assert.EqualValues(t, 95, *closed.TurnaroundMinutes, "turnaround is exited-entered in whole minutes")

	events, err := f.repo.ListGateEventRows(ctx, "tenant-a", "fac-a", 10)
	require.NoError(t, err)
	require.Len(t, events, 2, "gate-in and gate-out each append one event")
	assert.Equal(t, GateEventExit, events[0].EventType, "newest first")
	assert.Equal(t, GateEventEntry, events[1].EventType)
	assert.Equal(t, "MH12AA0001", events[0].VehicleNumber)
}

func TestSlotAssignment_UniquenessAndRelease(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.now = fixedClock(time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC))

	slot, err := f.svc.CreateSlot(ctx, "tenant-a", SlotInput{FacilityID: "fac-a", SlotCode: "P-01", SlotType: SlotTypeParking})
	require.NoError(t, err)
	_, err = f.svc.CreateSlot(ctx, "tenant-a", SlotInput{FacilityID: "fac-a", SlotCode: "P-01"})
	require.ErrorIs(t, err, ErrConflict, "slot_code is unique per facility")

	v1 := gateIn(t, f, "veh-1")
	v2 := gateIn(t, f, "veh-2")

	a1, err := f.svc.AssignSlot(ctx, "tenant-a", "user-1", slot.ID, v1.ID)
	require.NoError(t, err)

	_, err = f.svc.AssignSlot(ctx, "tenant-a", "user-1", slot.ID, v2.ID)
	require.ErrorIs(t, err, ErrSlotOccupied, "one occupant per slot")

	slot2, err := f.svc.CreateSlot(ctx, "tenant-a", SlotInput{FacilityID: "fac-a", SlotCode: "P-02"})
	require.NoError(t, err)
	_, err = f.svc.AssignSlot(ctx, "tenant-a", "user-1", slot2.ID, v1.ID)
	require.ErrorIs(t, err, ErrVehicleHasSlot, "one slot per vehicle")

	released, err := f.svc.ReleaseSlot(ctx, "tenant-a", a1.ID)
	require.NoError(t, err)
	require.NotNil(t, released.ReleasedAt)
	// Releasing twice is a no-op, not an error.
	_, err = f.svc.ReleaseSlot(ctx, "tenant-a", a1.ID)
	require.NoError(t, err)

	_, err = f.svc.AssignSlot(ctx, "tenant-a", "user-1", slot.ID, v2.ID)
	require.NoError(t, err, "freed slot can take another vehicle")

	// A closed visit cannot take a slot.
	_, err = f.svc.GateOut(ctx, "tenant-a", "user-1", v1.ID, "G1", "")
	require.NoError(t, err)
	slot3, err := f.svc.CreateSlot(ctx, "tenant-a", SlotInput{FacilityID: "fac-a", SlotCode: "P-03"})
	require.NoError(t, err)
	_, err = f.svc.AssignSlot(ctx, "tenant-a", "user-1", slot3.ID, v1.ID)
	require.ErrorIs(t, err, ErrVisitNotOpen)

	// A blocked slot cannot be assigned.
	_, err = f.svc.SetSlotStatus(ctx, "tenant-a", slot3.ID, SlotStatusBlocked)
	require.NoError(t, err)
	v3 := gateIn(t, f, "veh-1") // re-enter after the gate-out above
	_, err = f.svc.AssignSlot(ctx, "tenant-a", "user-1", slot3.ID, v3.ID)
	require.ErrorIs(t, err, ErrSlotNotAvailable)
}

func TestGateOut_ReleasesSlot(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.now = fixedClock(time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC))
	slot, err := f.svc.CreateSlot(ctx, "tenant-a", SlotInput{FacilityID: "fac-a", SlotCode: "L-01", SlotType: SlotTypeLoading})
	require.NoError(t, err)
	v := gateIn(t, f, "veh-1")
	a, err := f.svc.AssignSlot(ctx, "tenant-a", "user-1", slot.ID, v.ID)
	require.NoError(t, err)

	_, err = f.svc.GateOut(ctx, "tenant-a", "user-1", v.ID, "G1", "")
	require.NoError(t, err)

	live, err := f.repo.GetLiveAssignmentBySlot(ctx, "tenant-a", slot.ID)
	require.NoError(t, err)
	assert.Nil(t, live, "gate-out must free the slot")

	stored, err := f.repo.GetAssignment(ctx, "tenant-a", a.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.ReleasedAt)

	// History blocks deletion of the slot.
	err = f.svc.DeleteSlot(ctx, "tenant-a", slot.ID)
	require.ErrorIs(t, err, ErrSlotInUse)

	free, err := f.svc.CreateSlot(ctx, "tenant-a", SlotInput{FacilityID: "fac-a", SlotCode: "L-02"})
	require.NoError(t, err)
	require.NoError(t, f.svc.DeleteSlot(ctx, "tenant-a", free.ID))
	_, err = f.svc.GetSlot(ctx, "tenant-a", free.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestWeighTicket_ToleranceRejectedByServiceAndDB(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	base := WeighTicketInput{FacilityID: "fac-a", VehicleID: "veh-1", ExternalRef: "EXT-1", TicketNumber: "WT-1"}

	gross, tare, net, tol := 1000.0, 200.0, 850.0, 10.0
	bad := base
	bad.GrossWeightKg, bad.TareWeightKg, bad.NetWeightKg, bad.ToleranceKg = &gross, &tare, &net, &tol
	_, err := f.svc.CreateWeighTicket(ctx, "tenant-a", "user-1", bad)
	require.ErrorIs(t, err, ErrWeighTolerance, "50kg mismatch exceeds the 10kg tolerance")

	// The DB CHECK is the last line of defence: even a direct repo write
	// with a mismatched net is rejected.
	direct := &WeighTicket{
		ID: "ywt-direct", TenantID: "tenant-a", TicketNumber: "WT-DIRECT",
		GrossWeightKg: gross, TareWeightKg: tare, NetWeightKg: 850, ToleranceKg: tol,
		UOM: UOMKG, WeighedAt: time.Now().UTC(), CreatedAt: time.Now().UTC(),
	}
	err = f.repo.CreateWeighTicket(ctx, direct)
	require.Error(t, err, "weigh_tickets tolerance CHECK must reject the row")
	assert.Contains(t, strings.ToLower(err.Error()), "constraint")

	// Exactly at tolerance passes.
	ok := base
	okNet := 810.0
	ok.GrossWeightKg, ok.TareWeightKg, ok.NetWeightKg, ok.ToleranceKg = &gross, &tare, &okNet, &tol
	ticket, err := f.svc.CreateWeighTicket(ctx, "tenant-a", "user-1", ok)
	require.NoError(t, err)
	assert.InDelta(t, 810.0, ticket.NetWeightKg, 0.0001)

	// Complete requires all three weights.
	_, err = f.svc.CompleteWeighTicket(ctx, "tenant-a", ticket.ID, CompleteWeighInput{GrossWeightKg: &gross})
	require.ErrorIs(t, err, ErrWeighIncomplete)

	completeNet := 790.0
	done, err := f.svc.CompleteWeighTicket(ctx, "tenant-a", ticket.ID, CompleteWeighInput{
		GrossWeightKg: &gross, TareWeightKg: &tare, NetWeightKg: &completeNet, ToleranceKg: &tol,
	})
	require.NoError(t, err)
	assert.InDelta(t, 790.0, done.NetWeightKg, 0.0001)

	// Complete itself re-applies the tolerance check.
	badNet := 700.0
	_, err = f.svc.CompleteWeighTicket(ctx, "tenant-a", ticket.ID, CompleteWeighInput{
		GrossWeightKg: &gross, TareWeightKg: &tare, NetWeightKg: &badNet, ToleranceKg: &tol,
	})
	require.ErrorIs(t, err, ErrWeighTolerance)
}

func TestWeighTicket_ImportIdempotent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	gross, tare := 1200.0, 300.0
	in := WeighTicketInput{
		FacilityID: "fac-a", VehicleID: "veh-1", ExternalRef: "WB-REF-9",
		GrossWeightKg: &gross, TareWeightKg: &tare,
	}
	first, created, err := f.svc.ImportWeighTicket(ctx, "tenant-a", "user-1", in)
	require.NoError(t, err)
	require.True(t, created)

	// Same external ref, different weights: the original ticket wins.
	gross2 := 999.0
	in.GrossWeightKg = &gross2
	second, created, err := f.svc.ImportWeighTicket(ctx, "tenant-a", "user-1", in)
	require.NoError(t, err)
	assert.False(t, created, "re-import must not create a duplicate")
	assert.Equal(t, first.ID, second.ID)
	assert.InDelta(t, 1200.0, second.GrossWeightKg, 0.0001, "idempotent import keeps the original measurement")

	list, err := f.svc.ListWeighTickets(ctx, "tenant-a", WeighFilter{})
	require.NoError(t, err)
	assert.Len(t, list, 1)

	// A plain create with an already imported ref conflicts.
	_, err = f.svc.CreateWeighTicket(ctx, "tenant-a", "user-1", in)
	require.ErrorIs(t, err, ErrConflict)

	// Import without a ref is rejected.
	_, _, err = f.svc.ImportWeighTicket(ctx, "tenant-a", "user-1", WeighTicketInput{GrossWeightKg: &gross})
	require.ErrorIs(t, err, ErrInvalid)
}

func TestTenantIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.now = fixedClock(time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC))

	visit := gateIn(t, f, "veh-1")
	slot, err := f.svc.CreateSlot(ctx, "tenant-a", SlotInput{FacilityID: "fac-a", SlotCode: "P-01"})
	require.NoError(t, err)
	gross := 1000.0
	ticket, err := f.svc.CreateWeighTicket(ctx, "tenant-a", "user-1", WeighTicketInput{
		FacilityID: "fac-a", VehicleID: "veh-1", GrossWeightKg: &gross, ExternalRef: "SHARED-REF",
	})
	require.NoError(t, err)

	// tenant-b sees none of tenant-a's rows, even by exact id.
	_, err = f.svc.GetVisit(ctx, "tenant-b", visit.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = f.svc.GateOut(ctx, "tenant-b", "user-b", visit.ID, "G", "")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = f.svc.GetSlot(ctx, "tenant-b", slot.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = f.svc.GetWeighTicket(ctx, "tenant-b", ticket.ID)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = f.svc.ReleaseSlot(ctx, "tenant-b", "ysa-other")
	require.ErrorIs(t, err, ErrNotFound)

	// Cross-tenant FK: tenant-b cannot gate a vehicle into tenant-a's facility.
	_, err = f.svc.GateIn(ctx, "tenant-b", "user-b", GateInInput{FacilityID: "fac-a", VehicleID: "veh-b"})
	require.ErrorIs(t, err, ErrNotFound, "facility must belong to the acting tenant")

	// external_ref is unique per tenant, so tenant-b may import the same ref.
	tb, created, err := f.svc.ImportWeighTicket(ctx, "tenant-b", "user-b", WeighTicketInput{
		FacilityID: "fac-b", VehicleID: "veh-b", ExternalRef: "SHARED-REF", GrossWeightKg: &gross,
	})
	require.NoError(t, err)
	require.True(t, created)
	assert.NotEqual(t, ticket.ID, tb.ID)
}
