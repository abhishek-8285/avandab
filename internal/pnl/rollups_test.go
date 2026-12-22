package pnl

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// newRollupTestDB builds the minimal schema the rollup + AI report services
// touch, including the 00241 tables.
func newRollupTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("rollup_%d_%s", time.Now().UnixNano(), strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared")
	require.NoError(t, err)
	_, err = db.Exec(`
	CREATE TABLE trips (
		id TEXT PRIMARY KEY, tenant_id TEXT, booking_id TEXT, vehicle_id TEXT, route_id TEXT,
		departure_time DATETIME, arrival_time DATETIME, created_at DATETIME, leg_type TEXT
	);
	CREATE TABLE routes (id TEXT PRIMARY KEY, source TEXT, destination TEXT);
	CREATE TABLE vehicles (id TEXT PRIMARY KEY, registration_number TEXT);
	CREATE TABLE invoices (id TEXT PRIMARY KEY, tenant_id TEXT, trip_id TEXT, total REAL);
	CREATE TABLE driver_expenses (
		id TEXT PRIMARY KEY, tenant_id TEXT, trip_id TEXT, amount REAL, status TEXT,
		approved INTEGER DEFAULT 0, expense_type TEXT, category TEXT
	);
	CREATE TABLE driver_settlements (id TEXT PRIMARY KEY, trip_id TEXT, net_payout REAL);
	CREATE TABLE settlement_lines (id TEXT PRIMARY KEY, settlement_id TEXT, trip_id TEXT, line_type TEXT, ref_id TEXT);
	CREATE TABLE fastag_transactions (
		id TEXT PRIMARY KEY, tenant_id TEXT, vehicle_id TEXT, trip_id TEXT, amount REAL,
		txn_timestamp DATETIME, status TEXT, kharcha_id TEXT
	);
	CREATE TABLE maintenance_records (
		id TEXT PRIMARY KEY, tenant_id TEXT, vehicle_id TEXT, performed_at DATETIME, cost REAL
	);
	CREATE TABLE pnl_dimension_daily (
		id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, snapshot_date DATE NOT NULL,
		dimension TEXT NOT NULL, dimension_id TEXT NOT NULL, dimension_label TEXT NOT NULL DEFAULT '',
		revenue REAL NOT NULL DEFAULT 0, fuel_cost REAL NOT NULL DEFAULT 0,
		kharcha_cost REAL NOT NULL DEFAULT 0, settlement_cost REAL NOT NULL DEFAULT 0,
		toll_cost REAL NOT NULL DEFAULT 0, maintenance_cost REAL NOT NULL DEFAULT 0,
		direct_cost REAL NOT NULL DEFAULT 0, margin REAL NOT NULL DEFAULT 0,
		trip_count INTEGER NOT NULL DEFAULT 0,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		UNIQUE (tenant_id, snapshot_date, dimension, dimension_id)
	);
	CREATE TABLE pnl_ai_reports (
		id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
		dimension TEXT NOT NULL DEFAULT 'all', from_date DATE NOT NULL, to_date DATE NOT NULL,
		filters_json TEXT NOT NULL DEFAULT '{}', snapshot_json TEXT NOT NULL DEFAULT '{}',
		snapshot_hash TEXT NOT NULL, model TEXT NOT NULL DEFAULT '',
		ai_available INTEGER NOT NULL DEFAULT 0, narrative TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'pending_approval',
		requested_by TEXT NOT NULL DEFAULT '', approved_by TEXT NOT NULL DEFAULT '',
		approved_at DATETIME, rejected_reason TEXT NOT NULL DEFAULT '',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func execAll(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, q := range statements {
		_, err := db.Exec(q)
		require.NoError(t, err, q)
	}
}

// seedRollupFleet seeds two tenants with trips, invoices, expenses, a
// settlement-absorbed claim, FASTag (trip-matched and untripped) and
// maintenance.
func seedRollupFleet(t *testing.T, db *sql.DB) {
	t.Helper()
	execAll(t, db,
		`INSERT INTO routes VALUES ('r1','Delhi','Jaipur'), ('r2','Mumbai','Pune'), ('r9','X','Y')`,
		`INSERT INTO vehicles VALUES ('v1','MH-01-AA-1111'), ('v2','MH-02-BB-2222'), ('v9','MH-09-ZZ-9999')`,
		`INSERT INTO trips (id,tenant_id,vehicle_id,route_id,departure_time,leg_type) VALUES
			('trip1','t1','v1','r1','2026-01-05 08:00:00','primary'),
			('trip2','t1','v1','r1','2026-01-05 09:00:00','primary'),
			('trip3','t1','v2','r2','2026-01-06 08:00:00','primary'),
			('trip4','t1','v1','r1','2026-02-10 08:00:00','primary'),
			('trip9','t2','v9','r9','2026-01-05 08:00:00','primary')`,
		`INSERT INTO invoices (id,tenant_id,trip_id,total) VALUES
			('i1','t1','trip1',10000),('i2','t1','trip2',5000),('i3','t1','trip3',8000),
			('i4','t1','trip4',99999),('i9','t2','trip9',77777)`,
		`INSERT INTO driver_expenses (id,tenant_id,trip_id,amount,status,approved,expense_type,category) VALUES
			('e1','t1','trip1',1000,'approved',1,'fuel','fuel'),
			('e2','t1','trip1',200,'approved',1,'toll','toll'),
			('e3','t1','trip1',300,'approved',1,'parking','parking'),
			('e4','t1','trip2',500,'approved',1,'fuel','fuel'),
			('e9','t2','trip9',9000,'approved',1,'fuel','fuel')`,
		`INSERT INTO driver_settlements VALUES ('s1','trip1',400), ('s2','trip2',800), ('s9','trip9',1000)`,
		// e4 was advanced and is already inside s2's net payout: exclude it.
		`INSERT INTO settlement_lines VALUES ('sl1','s2','trip2','advances','e4')`,
		`INSERT INTO fastag_transactions VALUES
			('f1','t1','v1','trip1',150,'2026-01-05 10:00:00','SUCCESS',''),
			('f2','t1','v1','trip1',50,'2026-01-05 11:00:00','SUCCESS','e2'),
			('f3','t1','v2','',75,'2026-01-06 12:00:00','SUCCESS','')`,
		`INSERT INTO maintenance_records VALUES
			('m1','t1','v1','2026-01-05 15:00:00',100),
			('m2','t1','v2','2026-01-06 15:00:00',40),
			('m9','t2','v9','2026-01-05 15:00:00',10)`)
}

func janRange() (time.Time, time.Time) {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
}

func findDim(t *testing.T, rows []DimensionPnL, id string) DimensionPnL {
	t.Helper()
	for _, r := range rows {
		if r.DimensionID == id {
			return r
		}
	}
	t.Fatalf("dimension %s not found in %+v", id, rows)
	return DimensionPnL{}
}

func TestRollupRefresh_AllocationAndMath(t *testing.T) {
	db := newRollupTestDB(t)
	seedRollupFleet(t, db)
	ctx := context.Background()
	from, to := janRange()
	svc := NewRollupService(db)

	res, err := svc.Refresh(ctx, "t1", from, to)
	require.NoError(t, err)
	assert.Equal(t, 2, res.RouteRows)
	assert.Equal(t, 2, res.VehicleRows)

	routes, err := svc.Totals(ctx, "t1", DimensionRoute, from, to)
	require.NoError(t, err)
	require.Len(t, routes, 2)

	r1 := findDim(t, routes, "r1")
	assert.Equal(t, "Delhi → Jaipur", r1.Label)
	assert.InDelta(t, 15000, r1.Revenue, 0.001)
	assert.InDelta(t, 1000, r1.FuelCost, 0.001, "settlement-absorbed fuel claim is excluded")
	assert.InDelta(t, 300, r1.KharchaCost, 0.001)
	assert.InDelta(t, 1200, r1.SettlementCost, 0.001)
	assert.InDelta(t, 200, r1.TollCost, 0.001, "FASTag toll wins over the reconciled claim")
	assert.InDelta(t, 100, r1.MaintenanceCost, 0.001, "maintenance split across the vehicle's two trips")
	assert.InDelta(t, 2800, r1.DirectCost, 0.001)
	assert.InDelta(t, 12200, r1.Margin, 0.001)
	assert.Equal(t, 2, r1.TripCount)

	r2 := findDim(t, routes, "r2")
	assert.InDelta(t, 8000, r2.Revenue, 0.001)
	assert.InDelta(t, 40, r2.MaintenanceCost, 0.001)
	assert.InDelta(t, 7960, r2.Margin, 0.001)

	vehicles, err := svc.Totals(ctx, "t1", DimensionVehicle, from, to)
	require.NoError(t, err)
	v1 := findDim(t, vehicles, "v1")
	assert.InDelta(t, 12200, v1.Margin, 0.001, "single-route vehicle matches its route")
	v2 := findDim(t, vehicles, "v2")
	assert.InDelta(t, 75, v2.TollCost, 0.001, "untripped FASTag lands on the vehicle")
	assert.InDelta(t, 40, v2.MaintenanceCost, 0.001)
	assert.InDelta(t, 7885, v2.Margin, 0.001)

	summary, err := svc.Summary(ctx, "t1", from, to)
	require.NoError(t, err)
	assert.InDelta(t, 23000, summary.Revenue, 0.001)
	assert.InDelta(t, 2915, summary.DirectCost, 0.001)
	assert.InDelta(t, 20085, summary.Margin, 0.001)
	assert.Equal(t, 3, summary.TripCount)

	// Idempotent: a second refresh replaces, never doubles.
	_, err = svc.Refresh(ctx, "t1", from, to)
	require.NoError(t, err)
	again, err := svc.Totals(ctx, "t1", DimensionRoute, from, to)
	require.NoError(t, err)
	assert.Equal(t, len(routes), len(again))
	assert.InDelta(t, 12200, findDim(t, again, "r1").Margin, 0.001)
}

func TestRollupRefresh_DateFiltering(t *testing.T) {
	db := newRollupTestDB(t)
	seedRollupFleet(t, db)
	ctx := context.Background()
	from, to := janRange()
	svc := NewRollupService(db)
	_, err := svc.Refresh(ctx, "t1", from, to)
	require.NoError(t, err)

	febFrom := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	febTo := time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC)
	_, err = svc.Refresh(ctx, "t1", febFrom, febTo)
	require.NoError(t, err)

	feb, err := svc.Totals(ctx, "t1", DimensionRoute, febFrom, febTo)
	require.NoError(t, err)
	require.Len(t, feb, 1)
	assert.InDelta(t, 99999, feb[0].Revenue, 0.001, "only the February trip")
	assert.Equal(t, 1, feb[0].TripCount)

	// Refreshing February must not disturb January.
	jan, err := svc.Totals(ctx, "t1", DimensionRoute, from, to)
	require.NoError(t, err)
	assert.InDelta(t, 15000, findDim(t, jan, "r1").Revenue, 0.001)

	_, err = svc.Totals(ctx, "t1", Dimension("driver"), from, to)
	require.Error(t, err, "unknown dimension is rejected")
}

func TestRollupRefresh_TenantIsolation(t *testing.T) {
	db := newRollupTestDB(t)
	seedRollupFleet(t, db)
	ctx := context.Background()
	from, to := janRange()
	svc := NewRollupService(db)
	_, err := svc.Refresh(ctx, "t1", from, to)
	require.NoError(t, err)

	t1Rows, err := svc.Totals(ctx, "t1", DimensionRoute, from, to)
	require.NoError(t, err)
	assert.Len(t, t1Rows, 2)

	// Tenant 2 has nothing materialized until its own refresh runs.
	t2Rows, err := svc.Totals(ctx, "t2", DimensionRoute, from, to)
	require.NoError(t, err)
	assert.Empty(t, t2Rows)

	_, err = svc.Refresh(ctx, "t2", from, to)
	require.NoError(t, err)

	t2Rows, err = svc.Totals(ctx, "t2", DimensionRoute, from, to)
	require.NoError(t, err)
	require.Len(t, t2Rows, 1)
	assert.InDelta(t, 77777, t2Rows[0].Revenue, 0.001)
	assert.InDelta(t, 9000, t2Rows[0].FuelCost, 0.001)
	assert.InDelta(t, 10, t2Rows[0].MaintenanceCost, 0.001)

	// Tenant 1's rows were neither deleted nor polluted by tenant 2's refresh.
	t1Again, err := svc.Totals(ctx, "t1", DimensionRoute, from, to)
	require.NoError(t, err)
	require.Len(t, t1Again, 2)
	for _, row := range t1Again {
		assert.NotEqual(t, "r9", row.DimensionID)
		assert.InDelta(t, 15000, findDim(t, t1Again, "r1").Revenue, 0.001)
	}

	_, err = svc.Refresh(ctx, "", from, to)
	require.Error(t, err, "empty tenant fails closed")
}
