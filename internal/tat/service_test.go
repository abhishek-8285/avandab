package tat

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	alertpipeline "transport-app/internal/alerts/pipeline"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
)

func newTATTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_tat_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func mustExecTAT(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	require.NoError(t, err)
}

func seedTATBase(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExecTAT(t, db, `INSERT INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Alpha', 'alpha'), ('tenant-b', 'Beta', 'beta')`)
	mustExecTAT(t, db, `INSERT INTO facilities (id, tenant_id, facility_code, name, facility_type) VALUES
		('fac-a', 'tenant-a', 'FAC-A', 'Alpha Yard', 'depot'),
		('fac-b', 'tenant-b', 'FAC-B', 'Beta Yard', 'depot')`)
	mustExecTAT(t, db, `INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity) VALUES
		('veh-a', 'tenant-a', 'MH12AA0001', 'V1', 'truck', 1000),
		('veh-b', 'tenant-b', 'KA01BB0001', 'VB', 'truck', 1000)`)
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func seedClosedVisit(t *testing.T, db *sql.DB, id, tenantID, facilityID, vehicleID, purpose string, entered time.Time, minutes int) {
	t.Helper()
	mustExecTAT(t, db, `INSERT INTO yard_visits
		(id, tenant_id, facility_id, vehicle_id, purpose, status, entered_at, exited_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, 'CLOSED', ?, ?, ?, ?)`,
		id, tenantID, facilityID, vehicleID, purpose, ts(entered), ts(entered.Add(time.Duration(minutes)*time.Minute)),
		ts(entered), ts(entered))
}

func newTATService(t *testing.T, db *sql.DB) *Service {
	t.Helper()
	return NewService(db)
}

func TestPredictVisit_TenantIsolation(t *testing.T) {
	db := newTATTestDB(t)
	seedTATBase(t, db)
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		seedClosedVisit(t, db, fmt.Sprintf("yv-a-%d", i), "tenant-a", "fac-a", "veh-a", "LOADING", base, 60)
	}
	svc := newTATService(t, db)
	ctx := context.Background()

	p, err := svc.PredictVisit(ctx, "tenant-a", VisitContext{FacilityID: "fac-a", Purpose: "LOADING", VehicleType: "truck", At: base})
	require.NoError(t, err)
	assert.Equal(t, BasisBucket, p.Basis)
	assert.Equal(t, 3, p.SampleCount)

	p, err = svc.PredictVisit(ctx, "tenant-b", VisitContext{FacilityID: "fac-a", Purpose: "LOADING", VehicleType: "truck", At: base})
	require.NoError(t, err)
	assert.Equal(t, BasisNone, p.Basis, "another tenant's history must never leak")
	assert.Zero(t, p.SampleCount)
}

func TestPredictVisit_DockComponentsFromAssignments(t *testing.T) {
	db := newTATTestDB(t)
	seedTATBase(t, db)
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	mustExecTAT(t, db, `INSERT INTO yard_slots (id, tenant_id, facility_id, slot_code) VALUES ('ys-a', 'tenant-a', 'fac-a', 'L1')`)
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("yv-%d", i)
		seedClosedVisit(t, db, id, "tenant-a", "fac-a", "veh-a", "LOADING", base, 60)
		mustExecTAT(t, db, `INSERT INTO yard_slot_assignments
			(id, tenant_id, slot_id, visit_id, vehicle_id, assigned_at, released_at, created_at)
			VALUES (?, 'tenant-a', 'ys-a', ?, 'veh-a', ?, ?, ?)`,
			fmt.Sprintf("ysa-%d", i), id, ts(base.Add(10*time.Minute)), ts(base.Add(40*time.Minute)), ts(base))
	}
	svc := newTATService(t, db)
	p, err := svc.PredictVisit(context.Background(), "tenant-a", VisitContext{FacilityID: "fac-a", Purpose: "LOADING", VehicleType: "truck", At: base})
	require.NoError(t, err)
	assert.Equal(t, BasisBucket, p.Basis)
	assert.Equal(t, 60, p.ExpectedMinutes)
	assert.Equal(t, 10, p.WaitingMinutes, "dock wait = assignment - gate-in")
	assert.Equal(t, 30, p.ServiceMinutes, "service = release - assignment")
	assert.Equal(t, 20, p.GateMinutes, "gate = TAT - wait - service")
}

func TestPredictTrip_FromStopDurationsAndTenantScope(t *testing.T) {
	db := newTATTestDB(t)
	seedTATBase(t, db)
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	mustExecTAT(t, db, `INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id)
		VALUES ('r-a', 'Mumbai', 'Pune', 150, 3, 5000, 'tenant-a')`)
	mustExecTAT(t, db, `INSERT INTO trips
		(id, trip_number, route_id, vehicle_id, departure_time, status, tenant_id, gate_facility_id)
		VALUES ('trip-a', 'TRIP-A', 'r-a', 'veh-a', ?, 'started', 'tenant-a', 'fac-a')`, ts(base))

	for i, mins := range []int{60, 90, 120} {
		arrived := base.Add(time.Duration(i) * time.Hour)
		mustExecTAT(t, db, `INSERT INTO trip_stops
			(id, tenant_id, trip_id, stop_sequence, stop_type, location_name, address, status, actual_arrival, actual_departure)
			VALUES (?, 'tenant-a', 'trip-a', ?, 'pickup', 'Dock', 'Addr', 'completed', ?, ?)`,
			fmt.Sprintf("stop-done-%d", i), i+1, ts(arrived), ts(arrived.Add(time.Duration(mins)*time.Minute)))
	}
	mustExecTAT(t, db, `INSERT INTO trip_stops
		(id, tenant_id, trip_id, stop_sequence, stop_type, location_name, address, status, planned_arrival)
		VALUES ('stop-next', 'tenant-a', 'trip-a', 9, 'pickup', 'Dock', 'Addr', 'pending', ?)`, ts(base))

	svc := newTATService(t, db)
	tp, err := svc.PredictTrip(context.Background(), "tenant-a", "trip-a")
	require.NoError(t, err)
	require.NotNil(t, tp.NextStop)
	require.Len(t, tp.Stops, 1, "completed stops are history, not forecast")
	assert.Equal(t, "stop-next", tp.Stops[0].StopID)
	assert.Equal(t, BasisBucket, tp.Stops[0].Prediction.Basis)
	assert.Equal(t, 110, tp.Stops[0].Prediction.ExpectedMinutes, "mean(60,90,120) + 20 default overhead")
	assert.Equal(t, 110, tp.TotalMinutes)

	_, err = svc.PredictTrip(context.Background(), "tenant-b", "trip-a")
	assert.ErrorIs(t, err, ErrNotFound, "cross-tenant trip is a miss, not a leak")
}

func TestCheckDeviation_AlertDedupedPerVisit(t *testing.T) {
	db := newTATTestDB(t)
	seedTATBase(t, db)
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		seedClosedVisit(t, db, fmt.Sprintf("yv-h-%d", i), "tenant-a", "fac-a", "veh-a", "LOADING", base, 60)
	}
	engine := alertpipeline.NewEngine(alertsqlite.NewAlertRepository(db), nil, nil)
	svc := NewService(db).WithAlertSink(engine)
	closed := ClosedVisit{
		VisitID:    "yv-late",
		FacilityID: "fac-a",
		VehicleID:  "veh-a",
		Purpose:    "LOADING",
		EnteredAt:  base,
		ExitedAt:   base.Add(180 * time.Minute),
	}

	dev, err := svc.CheckDeviation(context.Background(), "tenant-a", closed)
	require.NoError(t, err)
	require.NotNil(t, dev)
	assert.True(t, dev.AlertRaised)
	assert.Equal(t, 60, dev.PredictedMinutes)
	assert.Equal(t, 180, dev.ActualMinutes)
	assert.Equal(t, 120, dev.OverMinutes)

	dev, err = svc.CheckDeviation(context.Background(), "tenant-a", closed)
	require.NoError(t, err)
	require.NotNil(t, dev)
	assert.False(t, dev.AlertRaised, "second check for the same visit must be deduped")

	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM alerts WHERE tenant_id = 'tenant-a' AND dedup_key = ?`,
		DedupKey("yv-late")).Scan(&n))
	assert.Equal(t, 1, n)
}

func TestCheckDeviation_WithinThresholdRaisesNothing(t *testing.T) {
	db := newTATTestDB(t)
	seedTATBase(t, db)
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		seedClosedVisit(t, db, fmt.Sprintf("yv-ok-%d", i), "tenant-a", "fac-a", "veh-a", "LOADING", base, 60)
	}
	svc := NewService(db)
	dev, err := svc.CheckDeviation(context.Background(), "tenant-a", ClosedVisit{
		VisitID: "yv-fine", FacilityID: "fac-a", Purpose: "LOADING",
		EnteredAt: base, ExitedAt: base.Add(70 * time.Minute),
	})
	require.NoError(t, err)
	assert.Nil(t, dev, "10 min over is inside both the ratio and absolute margin")
}
