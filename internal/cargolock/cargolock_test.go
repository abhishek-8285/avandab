package cargolock_test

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

	"transport-app/internal/cargolock"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_cargolock_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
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
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return db
}

func seedGeofence(t *testing.T, db *sql.DB, id, tenant string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO geofences (id, tenant_id, name, kind, shape, center_lat, center_lng, radius_m, is_active)
		VALUES ($1, $2, $1, 'depot', 'circle', 0, 0, 1000, 1)`, id, tenant)
	require.NoError(t, err)
}

func ptr[T any](v T) *T { return &v }

func newService(t *testing.T, db *sql.DB, sink cargolock.AlertSink) *cargolock.Service {
	t.Helper()
	return cargolock.NewService(db, cargolock.Options{Alerts: sink})
}

func TestEvaluateUnlock_Precedence(t *testing.T) {
	speedMax := 40.0
	base := []cargolock.UnlockRule{
		{ID: "r-allow", GeofenceID: "gf-1", Action: cargolock.RuleAllow, Enabled: true, MaxSpeedKMH: &speedMax},
	}
	inside := map[string]bool{"gf-1": true}

	// ALLOW inside the fence.
	d := cargolock.EvaluateUnlock(base, inside, ptr(float64(20)))
	assert.True(t, d.Allowed)
	assert.Equal(t, cargolock.ReasonAllowed, d.Reason)

	// DENY wins even when an ALLOW also matches.
	withDeny := append(append([]cargolock.UnlockRule{}, base...),
		cargolock.UnlockRule{ID: "r-deny", GeofenceID: "gf-1", Action: cargolock.RuleDeny, Enabled: true})
	d = cargolock.EvaluateUnlock(withDeny, inside, ptr(float64(20)))
	assert.False(t, d.Allowed)
	assert.Equal(t, cargolock.ReasonDenyRule, d.Reason)

	// Speed ceiling blocks the allow.
	d = cargolock.EvaluateUnlock(base, inside, ptr(float64(41)))
	assert.False(t, d.Allowed)
	assert.Equal(t, cargolock.ReasonMaxSpeed, d.Reason)

	// Unknown speed with a speed rule fails closed (missing must not mean 0).
	d = cargolock.EvaluateUnlock(base, inside, nil)
	assert.False(t, d.Allowed)
	assert.Equal(t, cargolock.ReasonMaxSpeed, d.Reason)

	// PIN gate wins over ALLOW.
	withPIN := append(append([]cargolock.UnlockRule{}, base...),
		cargolock.UnlockRule{ID: "r-pin", GeofenceID: "gf-1", Action: cargolock.RuleRequirePIN, Enabled: true})
	d = cargolock.EvaluateUnlock(withPIN, inside, ptr(float64(20)))
	assert.False(t, d.Allowed)
	assert.True(t, d.RequirePIN)
	assert.Equal(t, cargolock.ReasonPINRequired, d.Reason)

	// Disabled rules are ignored; outside the fence fails closed.
	disabled := []cargolock.UnlockRule{{ID: "r-off", GeofenceID: "gf-1", Action: cargolock.RuleAllow, Enabled: false}}
	d = cargolock.EvaluateUnlock(disabled, inside, ptr(float64(0)))
	assert.False(t, d.Allowed)
	assert.Equal(t, cargolock.ReasonNoMatchingRule, d.Reason)

	d = cargolock.EvaluateUnlock(base, map[string]bool{"gf-1": false}, ptr(float64(0)))
	assert.False(t, d.Allowed)
	assert.Equal(t, cargolock.ReasonNoMatchingRule, d.Reason)
}

func TestPINVerificationAndRuleEvaluation(t *testing.T) {
	db := openTestDB(t)
	svc := newService(t, db, nil)
	ctx := context.Background()
	seedGeofence(t, db, "gf-depot", "tenant-a")

	dev, err := svc.RegisterDevice(ctx, cargolock.RegisterInput{
		TenantID: "tenant-a", SerialNumber: "SN-1", PIN: "1234",
	})
	require.NoError(t, err)
	assert.True(t, dev.HasPIN)
	var stored string
	require.NoError(t, db.QueryRow(`SELECT pin_hash FROM cargo_lock_devices WHERE id = $1`, dev.ID).Scan(&stored))
	assert.NotEqual(t, "1234", stored, "plaintext pin must never be stored")
	assert.Contains(t, stored, "$2", "bcrypt hash expected")

	_, err = svc.AddRule(ctx, cargolock.RuleInput{
		TenantID: "tenant-a", LockID: dev.ID, GeofenceID: "gf-depot",
		Action: cargolock.RuleRequirePIN,
	})
	require.NoError(t, err)
	pos := cargolock.UnlockInput{TenantID: "tenant-a", LockID: dev.ID, Latitude: ptr(0.0), Longitude: ptr(0.0)}

	// Missing PIN is refused without writing an event.
	_, ev, err := svc.EvaluateUnlock(ctx, pos)
	assert.ErrorIs(t, err, cargolock.ErrPINRequired)
	assert.Nil(t, ev)

	// Wrong PIN writes PIN_FAILED and is refused.
	pos.PIN = "9999"
	_, ev, err = svc.EvaluateUnlock(ctx, pos)
	assert.ErrorIs(t, err, cargolock.ErrPINInvalid)
	require.NotNil(t, ev)
	assert.Equal(t, cargolock.EventPINFailed, ev.EventType)

	// Correct PIN unlocks.
	pos.PIN = "1234"
	dec, ev, err := svc.EvaluateUnlock(ctx, pos)
	require.NoError(t, err)
	assert.True(t, dec.Allowed)
	require.NotNil(t, ev)
	assert.Equal(t, cargolock.EventUnlocked, ev.EventType)
	assert.True(t, ev.PINVerified)

	// Wrong PIN on a device without a hash is still refused.
	devNoPIN, err := svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SN-2"})
	require.NoError(t, err)
	_, err = svc.AddRule(ctx, cargolock.RuleInput{
		TenantID: "tenant-a", LockID: devNoPIN.ID, GeofenceID: "gf-depot", Action: cargolock.RuleRequirePIN,
	})
	require.NoError(t, err)
	_, _, err = svc.EvaluateUnlock(ctx, cargolock.UnlockInput{
		TenantID: "tenant-a", LockID: devNoPIN.ID, Latitude: ptr(0.0), Longitude: ptr(0.0), PIN: "1234",
	})
	assert.ErrorIs(t, err, cargolock.ErrPINInvalid)
}

func TestUnlockOutsideGeofenceDenied(t *testing.T) {
	db := openTestDB(t)
	svc := newService(t, db, nil)
	ctx := context.Background()
	seedGeofence(t, db, "gf-depot", "tenant-a")
	dev, err := svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SN-3"})
	require.NoError(t, err)
	_, err = svc.AddRule(ctx, cargolock.RuleInput{
		TenantID: "tenant-a", LockID: dev.ID, GeofenceID: "gf-depot", Action: cargolock.RuleAllow,
	})
	require.NoError(t, err)

	// Far away from the depot circle (5000, 5000 is thousands of km off).
	_, ev, err := svc.EvaluateUnlock(ctx, cargolock.UnlockInput{
		TenantID: "tenant-a", LockID: dev.ID, Latitude: ptr(50.0), Longitude: ptr(50.0),
	})
	assert.ErrorIs(t, err, cargolock.ErrUnlockDenied)
	require.NotNil(t, ev)
	assert.Equal(t, cargolock.EventUnlockDenied, ev.EventType)

	// Inside the fence the ALLOW rule permits it.
	_, _, err = svc.EvaluateUnlock(ctx, cargolock.UnlockInput{
		TenantID: "tenant-a", LockID: dev.ID, Latitude: ptr(0.0), Longitude: ptr(0.0),
	})
	assert.NoError(t, err)
}

func TestIngestEvent_IdempotentAndTamperAlert(t *testing.T) {
	db := openTestDB(t)
	var tamper []cargolock.TamperAlert
	svc := newService(t, db, func(_ context.Context, a cargolock.TamperAlert) error {
		tamper = append(tamper, a)
		return nil
	})
	ctx := context.Background()
	dev, err := svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SN-4"})
	require.NoError(t, err)

	in := cargolock.EventInput{
		TenantID: "tenant-a", LockID: dev.ID, EventType: cargolock.EventTamperDetected,
		DeviceEventID: "dev-evt-1", Details: map[string]any{"door": "forced"},
	}
	ev1, inserted, err := svc.IngestEvent(ctx, in)
	require.NoError(t, err)
	assert.True(t, inserted)
	require.NotNil(t, ev1)
	assert.Len(t, tamper, 1)

	// Replay of the same device event id is a no-op: same row, no new alert.
	ev2, inserted, err := svc.IngestEvent(ctx, in)
	require.NoError(t, err)
	assert.False(t, inserted)
	assert.Equal(t, ev1.ID, ev2.ID)
	assert.Len(t, tamper, 1)

	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM cargo_lock_events WHERE lock_id = $1`, dev.ID).Scan(&count))
	assert.Equal(t, 1, count)

	// The tamper event flipped the projected device status.
	got, err := svc.GetDevice(ctx, "tenant-a", dev.ID)
	require.NoError(t, err)
	assert.Equal(t, cargolock.StatusTampered, got.Status)

	timeline, err := svc.Timeline(ctx, "tenant-a", dev.ID, 10)
	require.NoError(t, err)
	require.Len(t, timeline, 1)
	assert.Contains(t, timeline[0].Details, "dev-evt-1")
}

func TestTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	svc := newService(t, db, nil)
	ctx := context.Background()

	devA, err := svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SAME"})
	require.NoError(t, err)

	// Same serial is legal in another tenant.
	devB, err := svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-b", SerialNumber: "SAME"})
	require.NoError(t, err)
	assert.NotEqual(t, devA.ID, devB.ID)

	// Duplicate inside one tenant is refused.
	_, err = svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SAME"})
	assert.ErrorIs(t, err, cargolock.ErrDuplicateSerial)

	// Cross-tenant reads look like missing rows.
	_, err = svc.GetDevice(ctx, "tenant-b", devA.ID)
	assert.ErrorIs(t, err, cargolock.ErrNotFound)
	_, _, err = svc.IngestEvent(ctx, cargolock.EventInput{
		TenantID: "tenant-b", LockID: devA.ID, EventType: cargolock.EventLocked,
	})
	assert.ErrorIs(t, err, cargolock.ErrNotFound)
	listB, err := svc.ListDevices(ctx, "tenant-b", 50)
	require.NoError(t, err)
	assert.Len(t, listB, 1)

	// A rule cannot point at another tenant's geofence.
	seedGeofence(t, db, "gf-a", "tenant-a")
	_, err = svc.AddRule(ctx, cargolock.RuleInput{
		TenantID: "tenant-b", LockID: devB.ID, GeofenceID: "gf-a", Action: cargolock.RuleAllow,
	})
	assert.ErrorIs(t, err, cargolock.ErrRuleNotFound)
}

// The 500-row pre-check can miss an old serial; the DB unique error must still
// surface as ErrDuplicateSerial instead of a raw constraint error.
func TestRegisterDeviceDuplicateSerialBeyondPreCheckWindow(t *testing.T) {
	db := openTestDB(t)
	svc := newService(t, db, nil)
	ctx := context.Background()

	_, err := svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SN-OLD"})
	require.NoError(t, err)

	stmt, err := db.Prepare(`INSERT INTO cargo_lock_devices (id, tenant_id, serial_number, created_at)
		VALUES (?, 'tenant-a', ?, datetime('now', '+' || ? || ' seconds'))`)
	require.NoError(t, err)
	defer func() { _ = stmt.Close() }()
	for i := 0; i < 500; i++ {
		_, err := stmt.Exec(fmt.Sprintf("clk_filler_%d", i), fmt.Sprintf("SN-FILL-%d", i), i)
		require.NoError(t, err)
	}

	_, err = svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SN-OLD"})
	assert.ErrorIs(t, err, cargolock.ErrDuplicateSerial)
}
