package application

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/shared"
	"transport-app/internal/shared/clock"
	"transport-app/internal/shared/id"
	"transport-app/internal/shared/uow"
)

func legTestCtx(tenant string) context.Context {
	return shared.ContextWithTenantID(context.Background(), shared.TenantID(tenant))
}

func seedLegRoute(t *testing.T, db *sql.DB, id, tenant, source, destination string, distance float64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO routes (id, tenant_id, source, destination, distance, estimated_hours, standard_fare, source_normalized, dest_normalized)
		VALUES (?, ?, ?, ?, ?, 2, 1000, ?, ?)`, id, tenant, source, destination, distance,
		strings.ToLower(strings.TrimSpace(source)), strings.ToLower(strings.TrimSpace(destination)))
	require.NoError(t, err)
}

func createLegTestPrimary(t *testing.T, db *sql.DB, ctx context.Context, routeID string) string {
	t.Helper()
	uc := NewCreateTripUseCase(uow.NewSQLUnitOfWork(db), id.NewUUIDGenerator(), clock.NewRealClock())
	tripID, err := uc.Execute(ctx, CreateTripCommand{
		TenantID:      shared.TenantIDFromContext(ctx),
		RouteID:       routeID,
		DepartureTime: time.Date(2026, 9, 15, 8, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	return string(tripID)
}

func legCount(t *testing.T, db *sql.DB, parentID string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM trips WHERE parent_trip_id = ?`, parentID).Scan(&n))
	return n
}

func TestCreateLeg_CreatesSequenceAndPersistsLinkage(t *testing.T) {
	db := newTripTestDB(t)
	ctx := legTestCtx("tenant-1")
	seedLegRoute(t, db, "r-leg", "tenant-1", "Hub", "Spoke", 40)
	parentID := createLegTestPrimary(t, db, ctx, "r-leg")

	uc := NewCreateTripUseCase(uow.NewSQLUnitOfWork(db), id.NewUUIDGenerator(), clock.NewRealClock())
	first, err := uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-leg",
		DepartureTime: time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC),
		ParentTripID:  &parentID, LegType: "feeder",
	})
	require.NoError(t, err)
	second, err := uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-leg",
		DepartureTime: time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC),
		ParentTripID:  &parentID, LegType: "return",
	})
	require.NoError(t, err)

	var legType string
	var seq int
	var parent sql.NullString
	require.NoError(t, db.QueryRow(`SELECT parent_trip_id, leg_type, leg_sequence FROM trips WHERE id = ?`, string(first)).Scan(&parent, &legType, &seq))
	assert.Equal(t, parentID, parent.String)
	assert.Equal(t, "feeder", legType)
	assert.Equal(t, 1, seq, "first leg gets sequence 1")

	require.NoError(t, db.QueryRow(`SELECT leg_sequence FROM trips WHERE id = ?`, string(second)).Scan(&seq))
	assert.Equal(t, 2, seq, "next auto sequence")
	assert.Equal(t, 2, legCount(t, db, parentID))
}

// A leg created through CreateTrip must inherit the parent's booking so
// complete_trip's booking rollup sees it. Regression: trip was built before
// the leg branch, so only cmd.BookingID was set and the leg persisted NULL.
func TestCreateLeg_InheritsParentBooking(t *testing.T) {
	db := newTripTestDB(t)
	ctx := legTestCtx("tenant-1")
	seedLegRoute(t, db, "r-bk", "tenant-1", "Hub", "Spoke", 40)
	_, err := db.Exec(`INSERT INTO customers (id, tenant_id, name, phone) VALUES ('c-bk','tenant-1','Acme','999')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO bookings (id, tenant_id, booking_number, customer_id, route_id, vehicle_type, price, status, pickup_date)
		VALUES ('bk-leg','tenant-1','BK-LEG','c-bk','r-bk','truck',1000,'confirmed','2026-09-15 08:00:00')`)
	require.NoError(t, err)

	uc := NewCreateTripUseCase(uow.NewSQLUnitOfWork(db), id.NewUUIDGenerator(), clock.NewRealClock())
	bookingID := "bk-leg"
	parentID, err := uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-bk", BookingID: &bookingID,
		DepartureTime: time.Date(2026, 9, 15, 8, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)

	legID, err := uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-bk",
		DepartureTime: time.Date(2026, 9, 15, 10, 0, 0, 0, time.UTC),
		ParentTripID:  strPtr(string(parentID)), LegType: "feeder",
	})
	require.NoError(t, err)

	var legBooking sql.NullString
	require.NoError(t, db.QueryRow(`SELECT booking_id FROM trips WHERE id = ?`, string(legID)).Scan(&legBooking))
	require.True(t, legBooking.Valid, "leg must persist the parent's booking, not NULL")
	assert.Equal(t, "bk-leg", legBooking.String)
}

func TestCreateLeg_RejectsNonPrimaryParentAndDuplicateSequence(t *testing.T) {
	db := newTripTestDB(t)
	ctx := legTestCtx("tenant-1")
	seedLegRoute(t, db, "r-leg", "tenant-1", "Hub", "Spoke", 40)
	parentID := createLegTestPrimary(t, db, ctx, "r-leg")

	uc := NewCreateTripUseCase(uow.NewSQLUnitOfWork(db), id.NewUUIDGenerator(), clock.NewRealClock())
	legID, err := uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-leg",
		DepartureTime: time.Now(), ParentTripID: &parentID, LegType: "feeder",
	})
	require.NoError(t, err)

	// A leg cannot host another leg.
	_, err = uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-leg",
		DepartureTime: time.Now(), ParentTripID: strPtr(string(legID)), LegType: "onward",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "primary")

	// Sequence is unique per parent.
	_, err = uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-leg",
		DepartureTime: time.Now(), ParentTripID: &parentID, LegType: "shuttle", LegSequence: 1,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")
}

func TestCreateLeg_TenantIsolation(t *testing.T) {
	db := newTripTestDB(t)
	ctx := legTestCtx("tenant-1")
	seedLegRoute(t, db, "r-leg", "tenant-1", "Hub", "Spoke", 40)
	parentID := createLegTestPrimary(t, db, ctx, "r-leg")

	// tenant-2 must not see or extend tenant-1's parent.
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ('tenant-2','Tenant 2','tenant-2-legtest')`)
	require.NoError(t, err)
	otherCtx := legTestCtx("tenant-2")
	uc := NewCreateTripUseCase(uow.NewSQLUnitOfWork(db), id.NewUUIDGenerator(), clock.NewRealClock())
	_, err = uc.Execute(otherCtx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(otherCtx), RouteID: "r-leg",
		DepartureTime: time.Now(), ParentTripID: &parentID, LegType: "feeder",
	})
	require.Error(t, err)
	assert.Contains(t, strings.ToLower(err.Error()), "not found")
	assert.Equal(t, 0, legCount(t, db, parentID))
}

func TestCreateLeg_RejectsCycleInCorruptChain(t *testing.T) {
	db := newTripTestDB(t)
	ctx := legTestCtx("tenant-1")
	seedLegRoute(t, db, "r-leg", "tenant-1", "Hub", "Spoke", 40)
	a := createLegTestPrimary(t, db, ctx, "r-leg")
	b := createLegTestPrimary(t, db, ctx, "r-leg")

	// Corrupt the chain: a -> b -> a. The FK trigger only checks existence.
	_, err := db.Exec(`UPDATE trips SET parent_trip_id = ? WHERE id = ?`, b, a)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE trips SET parent_trip_id = ? WHERE id = ?`, a, b)
	require.NoError(t, err)

	uc := NewCreateTripUseCase(uow.NewSQLUnitOfWork(db), id.NewUUIDGenerator(), clock.NewRealClock())
	_, err = uc.Execute(ctx, CreateTripCommand{
		TenantID: shared.TenantIDFromContext(ctx), RouteID: "r-leg",
		DepartureTime: time.Now(), ParentTripID: &a, LegType: "feeder",
	})
	require.Error(t, err)
	assert.Contains(t, strings.ToLower(err.Error()), "cycle")
}

func TestCompleteTrip_BookingWaitsForPrimaryAndLegs(t *testing.T) {
	db := newTripTestDB(t)
	ctx := legTestCtx("tenant-1")
	seedLegRoute(t, db, "r-agg", "tenant-1", "A", "B", 10)
	_, err := db.Exec(`INSERT INTO customers (id, tenant_id, name, phone) VALUES ('c-agg','tenant-1','Acme','999')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO bookings (id, tenant_id, booking_number, customer_id, route_id, vehicle_type, price, status, pickup_date)
		VALUES ('bk-agg','tenant-1','BK-AGG','c-agg','r-agg','truck',1000,'confirmed','2026-09-15 08:00:00')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO trips (id, trip_number, booking_id, route_id, departure_time, status, tenant_id, leg_type, leg_sequence)
		VALUES ('trg-primary','TRG-P','bk-agg','r-agg','2026-09-15 08:00:00','delivered','tenant-1','primary',1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO trips (id, trip_number, booking_id, route_id, departure_time, status, tenant_id, leg_type, leg_sequence, parent_trip_id)
		VALUES ('trg-leg','TRG-L','bk-agg','r-agg','2026-09-15 09:00:00','delivered','tenant-1','feeder',1,'trg-primary')`)
	require.NoError(t, err)

	uc := NewCompleteTripUseCase(uow.NewSQLUnitOfWork(db), clock.NewRealClock())
	require.NoError(t, uc.Execute(ctx, CompleteTripCommand{TripID: "trg-leg", TenantID: "tenant-1"}))

	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM bookings WHERE id = 'bk-agg'`).Scan(&status))
	assert.Equal(t, "confirmed", status, "primary trip still open: booking must stay confirmed")

	require.NoError(t, uc.Execute(ctx, CompleteTripCommand{TripID: "trg-primary", TenantID: "tenant-1"}))
	require.NoError(t, db.QueryRow(`SELECT status FROM bookings WHERE id = 'bk-agg'`).Scan(&status))
	assert.Equal(t, "completed", status, "all legs terminal: booking completes")
}

func TestRollup_RefreshMathAndTenantIsolation(t *testing.T) {
	db := newTripTestDB(t)
	ctx := legTestCtx("tenant-1")
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ('tenant-2','Tenant 2','tenant-2-legtest')`)
	require.NoError(t, err)
	var tenantRows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM tenants WHERE id = 'tenant-2'`).Scan(&tenantRows))
	require.Equal(t, 1, tenantRows, "tenant-2 fixture must exist for the routes tenant FK trigger")
	seedLegRoute(t, db, "r-roll", "tenant-1", "Hub", "Spoke", 100)
	seedLegRoute(t, db, "r-roll2", "tenant-1", "Spoke", "Hub", 20)
	seedLegRoute(t, db, "r-roll3", "tenant-2", "Other", "Other", 1000)

	_, err = db.Exec(`INSERT INTO drivers (id, driver_id, first_name, last_name, phone, license_number, license_expiry, status, tenant_id)
		VALUES ('d-roll','DRV-ROLL','R','K','9','DL-1',date('now','+1 year'),'available','tenant-1')`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, status, tenant_id, estimated_margin,
			start_odometer, close_odometer, leg_type, leg_sequence)
		VALUES ('p-roll','TR-P','r-roll','2026-09-15 08:00:00','completed','tenant-1',500,100,180,'primary',1),
		       ('l-roll','TR-L','r-roll2','2026-09-15 09:00:00','assigned','tenant-1',100,NULL,NULL,'feeder',1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, status, tenant_id, estimated_margin, leg_type, leg_sequence)
		VALUES ('x-roll','TR-X','r-roll3','2026-09-15 10:00:00','completed','tenant-2',9999,'primary',1)`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO driver_expenses (id, trip_id, driver_id, expense_type, amount, status, category, approved, tenant_id)
		VALUES ('e-toll','p-roll','d-roll','toll',50,'approved','toll',1,'tenant-1'),
		       ('e-fuel','l-roll','d-roll','fuel',200,'approved','fuel',1,'tenant-1'),
		       ('e-rej','l-roll','d-roll','fuel',999,'rejected','fuel',0,'tenant-1')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO driver_settlements (id, trip_id, driver_id, net_payout, status, tenant_id)
		VALUES ('s-paid','p-roll','d-roll',300,'paid','tenant-1'),
		       ('s-disp','l-roll','d-roll',40,'disputed','tenant-1')`)
	require.NoError(t, err)

	refresh := NewRefreshRollupUseCase(uow.NewSQLUnitOfWork(db))
	require.NoError(t, refresh.Execute(ctx, RefreshRollupQuery{TenantID: "tenant-1", From: "2026-09-15", To: "2026-09-15"}))

	list := NewListRollupsUseCase(uow.NewSQLUnitOfWork(db))
	res, err := list.Execute(ctx, ListRollupsQuery{TenantID: "tenant-1", From: "2026-09-15", To: "2026-09-15"})
	require.NoError(t, err)
	require.Len(t, res.Rollups, 2)

	type rollupAgg struct {
		jobs, completed               int64
		distance                      float64
		expense, toll, settle, margin int64
	}
	byType := map[string]rollupAgg{}
	for _, row := range res.Rollups {
		byType[row.LegType] = rollupAgg{
			jobs: row.JobCount, completed: row.CompletedCount, distance: row.DistanceKM,
			expense: row.ExpenseMinor, toll: row.TollMinor, settle: row.SettlementMinor, margin: row.MarginMinor,
		}
	}

	primary := byType["primary"]
	assert.EqualValues(t, 1, primary.jobs, "primary count excludes the feeder leg")
	assert.EqualValues(t, 1, primary.completed)
	assert.InDelta(t, 80, primary.distance, 0.001, "odometer delta wins over route distance")
	assert.EqualValues(t, 0, primary.expense)
	assert.EqualValues(t, 5000, primary.toll)
	assert.EqualValues(t, 30000, primary.settle)
	assert.EqualValues(t, 50000, primary.margin)

	feeder := byType["feeder"]
	assert.EqualValues(t, 1, feeder.jobs)
	assert.EqualValues(t, 0, feeder.completed)
	assert.InDelta(t, 20, feeder.distance, 0.001)
	assert.EqualValues(t, 20000, feeder.expense, "rejected expense excluded")
	assert.EqualValues(t, 0, feeder.toll)
	assert.EqualValues(t, 0, feeder.settle, "disputed settlement excluded")
	assert.EqualValues(t, 10000, feeder.margin)

	// tenant-2 rows are not touched by tenant-1's refresh.
	other, err := list.Execute(legTestCtx("tenant-2"), ListRollupsQuery{TenantID: "tenant-2", From: "2026-09-15", To: "2026-09-15"})
	require.NoError(t, err)
	assert.Empty(t, other.Rollups)

	assert.EqualValues(t, 2, res.Totals.JobCount)
}

func TestRollupDays_Validation(t *testing.T) {
	_, err := rollupDays("", "2026-01-01")
	require.Error(t, err)
	_, err = rollupDays("2026-01-02", "2026-01-01")
	require.Error(t, err)
	_, err = rollupDays("2026-01-01", "2026-12-31")
	require.Error(t, err, "range cap")
	days, err := rollupDays("2026-01-01", "2026-01-03")
	require.NoError(t, err)
	assert.Equal(t, []string{"2026-01-01", "2026-01-02", "2026-01-03"}, days)
}

func strPtr(s string) *string { return &s }
