package hos

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_hos_%d_%s", time.Now().UnixNano(), strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	dir := "../../db/migrations"
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		dir = "db/migrations"
	}
	goose.SetLogger(goose.NopLogger())
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, dir))
	return db
}

type fakeAlerts struct{ saved []any }

func (f *fakeAlerts) SaveEvents(_ context.Context, _, _ string, events []any) error {
	f.saved = append(f.saved, events...)
	return nil
}

func seedTenantDriver(t *testing.T, db *sql.DB, tenant, driverID string) {
	t.Helper()
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES (?, ?, ?)`, tenant, tenant, tenant)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT OR IGNORE INTO drivers
		(id, driver_id, tenant_id, first_name, last_name, phone, license_number, license_expiry, status)
		VALUES (?, ?, ?, 'Test', 'Driver', '9990000001', 'DL-1', '2030-01-01', 'available')`,
		driverID, driverID, tenant)
	require.NoError(t, err)
}

func newSvc(t *testing.T) (*Service, *sql.DB, *fakeAlerts) {
	t.Helper()
	db := newTestDB(t)
	alerts := &fakeAlerts{}
	svc := NewService(db, nil).WithAlertSaver(alerts)
	return svc, db, alerts
}

func TestHOSServiceDutyStatusTransitions(t *testing.T) {
	svc, db, _ := newSvc(t)
	seedTenantDriver(t, db, "1", "drv-1")
	ctx := context.Background()
	t0 := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)

	rec, created, err := svc.SetDutyStatus(ctx, "1", "drv-1", StatusDriving, SourceApp, t0, "user-1", "")
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, StatusDriving, rec.Status)

	_, created, err = svc.SetDutyStatus(ctx, "1", "drv-1", StatusDriving, SourceApp, t0.Add(time.Minute), "user-1", "")
	require.NoError(t, err)
	assert.False(t, created, "same status is idempotent")

	_, _, err = svc.SetDutyStatus(ctx, "1", "drv-1", StatusOffDuty, SourceApp, t0.Add(-time.Minute), "user-1", "")
	assert.ErrorIs(t, err, ErrBackdated)

	rec, created, err = svc.SetDutyStatus(ctx, "1", "drv-1", StatusSleeper, SourceManual, t0.Add(2*time.Hour), "user-1", "night rest")
	require.NoError(t, err)
	assert.True(t, created)
	latest, err := svc.repo.LatestDutyRecord(ctx, "1", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, rec.ID, latest.ID)
	assert.Equal(t, StatusSleeper, latest.Status)
	assert.Equal(t, SourceManual, latest.Source)
}

func TestHOSServiceDeriveDrivingFromTelemetry(t *testing.T) {
	svc, db, _ := newSvc(t)
	seedTenantDriver(t, db, "1", "drv-1")
	_, err := db.Exec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, status, blocked)
		VALUES ('veh-1','1','MH-01','MH01','truck',1000,'available',0)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id)
		VALUES ('route-1','A','B',100,2,1000,'1')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO trips (id, trip_number, driver_id, vehicle_id, route_id, departure_time, status, tenant_id)
		VALUES ('trip-1','TR-1','drv-1','veh-1','route-1','2026-12-21 08:00:00','in_transit','1')`)
	require.NoError(t, err)

	t0 := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	_, err = db.Exec(`INSERT INTO telemetry_snapshots (id, trip_id, vehicle_id, timestamp, latitude, longitude, speed)
		VALUES ('snap-1','trip-1','veh-1',?,12.9,77.5,40)`, t0.Format("2006-01-02 15:04:05"))
	require.NoError(t, err)

	ctx := context.Background()
	n, err := svc.DeriveFromTelemetry(ctx, "1", t0.Add(20*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	latest, err := svc.repo.LatestDutyRecord(ctx, "1", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, StatusDriving, latest.Status)
	assert.Equal(t, SourceTelematics, latest.Source)

	// A stopped frame closes driving only after the stop window.
	t1 := t0.Add(10 * time.Minute)
	_, err = db.Exec(`UPDATE trips SET status = 'completed' WHERE id = 'trip-1'`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO telemetry_snapshots (id, trip_id, vehicle_id, timestamp, latitude, longitude, speed)
		VALUES ('snap-2','trip-1','veh-1',?,12.9,77.5,0)`, t1.Format("2006-01-02 15:04:05"))
	require.NoError(t, err)

	n, err = svc.DeriveFromTelemetry(ctx, "1", t0.Add(26*time.Minute)) // 16m stopped
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	latest, err = svc.repo.LatestDutyRecord(ctx, "1", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, StatusOnDutyNotDriving, latest.Status)
	assert.Equal(t, t1.Add(DefaultStopMinutes*time.Minute), latest.StartedAt)
}

func TestHOSServiceTenantIsolation(t *testing.T) {
	svc, db, _ := newSvc(t)
	seedTenantDriver(t, db, "tenant-a", "drv-a")
	seedTenantDriver(t, db, "tenant-b", "drv-b")
	ctx := context.Background()
	t0 := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)

	_, _, err := svc.SetDutyStatus(ctx, "tenant-a", "drv-a", StatusDriving, SourceManual, t0, "u", "")
	require.NoError(t, err)

	_, err = svc.repo.LatestDutyRecord(ctx, "tenant-b", "drv-a")
	assert.ErrorIs(t, err, ErrNotFound, "another tenant's driver looks missing")

	_, _, err = svc.SetDutyStatus(ctx, "tenant-b", "drv-a", StatusDriving, SourceManual, t0.Add(time.Hour), "u", "")
	assert.ErrorIs(t, err, ErrDriverNotFound)

	board, err := svc.Board(ctx, "tenant-b", t0.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, board.Drivers, 1)
	assert.Equal(t, "drv-b", board.Drivers[0].DriverID)
	assert.Empty(t, board.Violations)
}

func TestHOSServiceViolationPersistedOncePerEpisode(t *testing.T) {
	svc, db, alerts := newSvc(t)
	seedTenantDriver(t, db, "1", "drv-1")
	ctx := context.Background()
	t0 := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	now := t0
	svc.WithClock(func() time.Time { return now })

	_, _, err := svc.SetDutyStatus(ctx, "1", "drv-1", StatusDriving, SourceManual, t0, "u", "")
	require.NoError(t, err)

	now = t0.Add(5 * time.Hour)
	_, _, err = svc.SetDutyStatus(ctx, "1", "drv-1", StatusOffDuty, SourceManual, now, "u", "")
	require.NoError(t, err)

	violations, err := svc.ListViolations(ctx, "1", "", 10)
	require.NoError(t, err)
	require.Len(t, violations, 1)
	assert.Equal(t, RuleDriveBreak, violations[0].Rule)
	assert.Len(t, alerts.saved, 1)

	// Same episode, one minute later: the anchor is stable, so no duplicate.
	now = now.Add(time.Minute)
	_, err = svc.EvaluateTenant(ctx, "1", now)
	require.NoError(t, err)
	violations, err = svc.ListViolations(ctx, "1", "", 10)
	require.NoError(t, err)
	assert.Len(t, violations, 1)
	assert.Len(t, alerts.saved, 1, "an open episode must alert once, not once per sweep")
}
