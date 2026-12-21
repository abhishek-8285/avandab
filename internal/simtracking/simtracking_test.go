package simtracking_test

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

	"transport-app/internal/simtracking"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_sim_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, "../../db/migrations"))

	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('t-sim-a', 'SIM A', 't-sim-a'),
		('t-sim-b', 'SIM B', 't-sim-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity,
		 insurance_expiry, fitness_expiry, permit_expiry, current_mileage)
		VALUES
		('veh-sim-a', 't-sim-a', 'KA-01-SIM-A', 'SIM-A', 'truck', 15,
		 date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), 1000),
		('veh-sim-b', 't-sim-b', 'KA-01-SIM-B', 'SIM-B', 'truck', 15,
		 date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), 1000)`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newTestService(t *testing.T, db *sql.DB, opts ...simtracking.Option) *simtracking.Service {
	t.Helper()
	return simtracking.NewService(simtracking.NewSQLRepository(db), opts...)
}

func mustDevice(t *testing.T, svc *simtracking.Service, tenant, msisdn, vehicleID string) *simtracking.Device {
	t.Helper()
	d, err := svc.CreateDevice(context.Background(), tenant, simtracking.DeviceInput{
		Kind: simtracking.KindSIM, MSISDN: msisdn, Carrier: "Airtel",
		VehicleID: vehicleID, Status: simtracking.StatusActive,
	})
	require.NoError(t, err)
	return d
}

func fix(msisdn string, lat, lng float64, at time.Time, accuracy float64, msg string) simtracking.IngestInput {
	return simtracking.IngestInput{
		MSISDN: msisdn, Source: simtracking.SourceCellTower,
		Latitude: lat, Longitude: lng, AccuracyM: &accuracy,
		ObservedAt: at, ProviderMsgID: msg,
		MCC: "404", MNC: "45", LAC: "1234", CellID: "5678",
	}
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// TestIngest_Idempotent: the same (device, provider_msg_id) stores once and
// reports the replay instead of duplicating history or moving the latest fix.
func TestIngest_Idempotent(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db)
	mustDevice(t, svc, "t-sim-a", "+919800000001", "veh-sim-a")
	at := time.Now().UTC().Add(-time.Minute)

	first, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000001", 12.97, 77.59, at, 800, "msg-1"))
	require.NoError(t, err)
	assert.False(t, first.Duplicate)
	assert.True(t, first.LatestUpdated)
	assert.True(t, first.LowAccuracy)

	second, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000001", 12.97, 77.59, at, 800, "msg-1"))
	require.NoError(t, err)
	assert.True(t, second.Duplicate)
	assert.Equal(t, 1, countRows(t, db, "sim_positions"))
	assert.Equal(t, 1, countRows(t, db, "vehicle_sim_latest_positions"))
}

// TestIngest_AccuracyRejected: a radius over the limit is refused before it
// can reach the map.
func TestIngest_AccuracyRejected(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db, simtracking.WithMaxAccuracyM(1000))
	mustDevice(t, svc, "t-sim-a", "+919800000002", "veh-sim-a")

	_, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000002", 12.97, 77.59, time.Now().UTC(), 1500, "msg-bad"))
	require.ErrorIs(t, err, simtracking.ErrAccuracyExceeded)
	assert.Equal(t, 0, countRows(t, db, "sim_positions"))
	assert.Equal(t, 0, countRows(t, db, "vehicle_sim_latest_positions"))

	_, err = svc.Ingest(context.Background(), "t-sim-a", fix("+919800000002", 12.97, 77.59, time.Now().UTC(), 900, "msg-ok"))
	require.NoError(t, err)
}

// TestLatest_UpsertIgnoresOlder: a delayed older fix must not overwrite a
// newer latest position.
func TestLatest_UpsertIgnoresOlder(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db)
	mustDevice(t, svc, "t-sim-a", "+919800000003", "veh-sim-a")
	now := time.Now().UTC()

	_, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000003", 12.10, 77.10, now, 600, "newer"))
	require.NoError(t, err)
	res, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000003", 11.00, 76.00, now.Add(-time.Hour), 600, "older"))
	require.NoError(t, err)
	assert.False(t, res.LatestUpdated)

	var lat, lng float64
	require.NoError(t, db.QueryRow(`SELECT latitude, longitude FROM vehicle_sim_latest_positions WHERE vehicle_id = 'veh-sim-a'`).Scan(&lat, &lng))
	assert.InDelta(t, 12.10, lat, 1e-9)
	assert.InDelta(t, 77.10, lng, 1e-9)
	assert.Equal(t, 2, countRows(t, db, "sim_positions"), "history keeps both fixes")
}

// TestLatestForMap_OnlyWhenGPSStale: fresh GPS suppresses the SIM marker;
// stale GPS surfaces it with the accuracy radius always populated.
func TestLatestForMap_OnlyWhenGPSStale(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db)
	mustDevice(t, svc, "t-sim-a", "+919800000004", "veh-sim-a")
	now := time.Now().UTC()
	_, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000004", 12.5, 77.5, now.Add(-time.Minute), 750, "msg-gps-stale"))
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO vehicle_latest_position (vehicle_id, tenant_id, device_time, latitude, longitude, speed)
		VALUES ('veh-sim-a', 't-sim-a', ?, 12.4, 77.4, 30)`, now)
	require.NoError(t, err)

	q := simtracking.MapQuery{TenantID: "t-sim-a", GPSStaleAfter: 15 * time.Minute, SIMStaleAfter: 30 * time.Minute, Now: now}
	got, err := svc.LatestForMap(context.Background(), q)
	require.NoError(t, err)
	assert.Empty(t, got, "fresh GPS must win over the SIM fallback")

	_, err = db.Exec(`UPDATE vehicle_latest_position SET device_time = ? WHERE vehicle_id = 'veh-sim-a'`, now.Add(-time.Hour))
	require.NoError(t, err)
	got, err = svc.LatestForMap(context.Background(), q)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "veh-sim-a", got[0].VehicleID)
	assert.Equal(t, "SIM-A", got[0].VehicleNumber)
	assert.True(t, got[0].LowAccuracy)
	assert.InDelta(t, 750, got[0].AccuracyM, 1e-9, "accuracy radius must always be included")
}

// TestTenantIsolation: a device in tenant B is invisible to tenant A.
func TestTenantIsolation(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db)
	bDev := mustDevice(t, svc, "t-sim-b", "+919800000005", "veh-sim-b")

	_, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000005", 12.97, 77.59, time.Now().UTC(), 500, "cross"))
	require.ErrorIs(t, err, simtracking.ErrDeviceNotFound)
	assert.Equal(t, 0, countRows(t, db, "sim_positions"))

	_, err = svc.GetDevice(context.Background(), "t-sim-a", bDev.ID)
	require.ErrorIs(t, err, simtracking.ErrNotFound)

	// Binding a foreign vehicle is refused too.
	_, err = svc.CreateDevice(context.Background(), "t-sim-a", simtracking.DeviceInput{
		MSISDN: "+919800000006", VehicleID: "veh-sim-b",
	})
	require.ErrorIs(t, err, simtracking.ErrNotFound)

	_, err = svc.Ingest(context.Background(), "t-sim-b", fix("+919800000005", 12.97, 77.59, time.Now().UTC(), 500, "own"))
	require.NoError(t, err)
	rows, err := svc.LatestForMap(context.Background(), simtracking.MapQuery{TenantID: "t-sim-a", Now: time.Now().UTC()})
	require.NoError(t, err)
	assert.Empty(t, rows, "tenant A must not see tenant B's latest position")
}

// TestStale: an old latest fix is listed with its age.
func TestStale(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db)
	mustDevice(t, svc, "t-sim-a", "+919800000007", "veh-sim-a")
	now := time.Now().UTC()
	_, err := svc.Ingest(context.Background(), "t-sim-a", fix("+919800000007", 12.97, 77.59, now.Add(-2*time.Hour), 500, "old"))
	require.NoError(t, err)

	stale, err := svc.Stale(context.Background(), "t-sim-a", now, 30*time.Minute)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	assert.True(t, stale[0].Stale)
	assert.GreaterOrEqual(t, stale[0].AgeSeconds, int64(2*3600-1))

	fresh, err := svc.Stale(context.Background(), "t-sim-a", now, 3*time.Hour)
	require.NoError(t, err)
	assert.Empty(t, fresh)
}

// TestDevice_ICCIDConflict: a SIM serial identifies one physical card, so it
// is rejected across tenants too (00216 has no unique index; the app checks).
func TestDevice_ICCIDConflict(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db)
	ctx := context.Background()
	_, err := svc.CreateDevice(ctx, "t-sim-a", simtracking.DeviceInput{ICCID: "8991002100000000001"})
	require.NoError(t, err)

	_, err = svc.CreateDevice(ctx, "t-sim-a", simtracking.DeviceInput{ICCID: "8991002100000000001"})
	require.ErrorIs(t, err, simtracking.ErrConflict)
	_, err = svc.CreateDevice(ctx, "t-sim-b", simtracking.DeviceInput{ICCID: "8991002100000000001"})
	require.ErrorIs(t, err, simtracking.ErrConflict)
}

// TestDevice_MSISDNUniquePerTenant: 00216 indexes (tenant_id, msisdn), so the
// same number is a conflict inside one org but legal in another.
func TestDevice_MSISDNUniquePerTenant(t *testing.T) {
	db := newTestDB(t)
	svc := newTestService(t, db)
	ctx := context.Background()
	const num = "+919800000009"
	_, err := svc.CreateDevice(ctx, "t-sim-a", simtracking.DeviceInput{MSISDN: num})
	require.NoError(t, err)
	_, err = svc.CreateDevice(ctx, "t-sim-a", simtracking.DeviceInput{MSISDN: num})
	require.ErrorIs(t, err, simtracking.ErrConflict)
	_, err = svc.CreateDevice(ctx, "t-sim-b", simtracking.DeviceInput{MSISDN: num})
	require.NoError(t, err)
}

// TestDevice_ICCIDUniqueIndex: 00233 indexes (tenant_id, iccid). A direct
// repository insert (bypassing the app check) maps the violation to
// ErrConflict inside one tenant, while another tenant and NULL serials stay
// legal.
func TestDevice_ICCIDUniqueIndex(t *testing.T) {
	db := newTestDB(t)
	repo := simtracking.NewSQLRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()
	iccid := "8991002330000000001"
	device := func(id, tenant string, serial *string) *simtracking.Device {
		return &simtracking.Device{ID: id, TenantID: tenant, Kind: simtracking.KindSIM,
			ICCID: serial, Status: simtracking.StatusInventory, CreatedAt: now, UpdatedAt: now}
	}
	require.NoError(t, repo.InsertDevice(ctx, device("idx-1", "t-sim-a", &iccid)))
	require.ErrorIs(t, repo.InsertDevice(ctx, device("idx-2", "t-sim-a", &iccid)), simtracking.ErrConflict)
	require.NoError(t, repo.InsertDevice(ctx, device("idx-3", "t-sim-b", &iccid)))
	require.NoError(t, repo.InsertDevice(ctx, device("idx-4", "t-sim-a", nil)))
	require.NoError(t, repo.InsertDevice(ctx, device("idx-5", "t-sim-a", nil)))
}
