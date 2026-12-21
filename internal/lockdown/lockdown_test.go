package lockdown_test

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

	"transport-app/internal/lockdown"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_lockdown_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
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

func seedVehicle(t *testing.T, db *sql.DB, id, tenant string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity, status, tenant_id)
		VALUES ($1, $2, $2, 'truck', 1000, 'available', $3)`, id, "MH12"+id, tenant)
	require.NoError(t, err)
}

func seedAlert(t *testing.T, db *sql.DB, id, tenant string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO alerts (id, source, alert_type, severity, status, dedup_key,
		title, message, tenant_id, ack_status, created_at, updated_at, first_seen_at, last_seen_at)
		VALUES ($1, 'telemetry', 'cargo_lock_tamper', 'critical', 'open', 'dk-'||$1,
		'Cargo lock tamper', 'Tamper detected', $2, 'open',
		datetime('now'), datetime('now'), datetime('now'), datetime('now'))`, id, tenant)
	require.NoError(t, err)
}

func newService(t *testing.T, db *sql.DB, now *time.Time) *lockdown.Service {
	t.Helper()
	opts := lockdown.Options{}
	if now != nil {
		opts.Now = func() time.Time { return *now }
	}
	return lockdown.NewService(db, opts)
}

func eventTypes(events []lockdown.Event) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.EventType)
	}
	return out
}

func TestApprovalGateOneInFlightAndOverride(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-a", "tenant-a")
	seedAlert(t, db, "al-tamper", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	lock, err := svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-a", SourceAlertID: "al-tamper",
		Reason: "cargo tamper", ReasonCode: lockdown.ReasonCargoTamper, IssuedBy: "automation",
	})
	require.NoError(t, err)
	assert.Equal(t, lockdown.ApprovalPending, lock.ApprovalStatus)
	assert.Equal(t, lockdown.StatusPending, lock.Status)
	assert.Equal(t, lockdown.ModeLockdown, lock.RequestMode)
	assert.Equal(t, lockdown.CommandTypeLockdown, lock.CommandType)
	assert.Contains(t, lock.ParametersJSON, `"safe_stop":true`)
	assert.NotNil(t, lock.ExpiresAt)
	assert.Equal(t, "al-tamper", lock.SourceAlertID)

	// Approval is required before dispatch.
	_, err = svc.Dispatch(ctx, "tenant-a", lock.ID, "ops")
	assert.ErrorIs(t, err, lockdown.ErrApprovalRequired)

	// One in-flight LOCKDOWN per vehicle.
	_, err = svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-a"})
	assert.ErrorIs(t, err, lockdown.ErrAlreadyInFlight)

	approved, err := svc.Approve(ctx, "tenant-a", lock.ID, "admin", "verified")
	require.NoError(t, err)
	assert.Equal(t, lockdown.ApprovalApproved, approved.ApprovalStatus)
	_, err = svc.Dispatch(ctx, "tenant-a", lock.ID, "ops")
	require.NoError(t, err)

	// Still one in flight after dispatch.
	_, err = svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-a"})
	assert.ErrorIs(t, err, lockdown.ErrAlreadyInFlight)

	acked, err := svc.Ack(ctx, "tenant-a", lock.ID, "dev-cmd-1", "OK", "device")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StatusAcknowledged, acked.Status)
	state, err := svc.State(ctx, "tenant-a", "veh-a")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StateLocked, state.Status)
	assert.Equal(t, lock.ID, state.ActiveCommandID)
	assert.NotNil(t, state.LockedAt)

	_, err = svc.Complete(ctx, "tenant-a", lock.ID, "device")
	require.NoError(t, err)

	// Unlock override is linked to the lockdown it releases.
	unlock, err := svc.RequestUnlock(ctx, lockdown.UnlockInput{TenantID: "tenant-a", VehicleID: "veh-a", IssuedBy: "ops"})
	require.NoError(t, err)
	assert.Equal(t, lockdown.ModeUnlock, unlock.RequestMode)
	assert.Equal(t, lockdown.CommandTypeUnlock, unlock.CommandType)
	assert.Equal(t, lock.ID, unlock.OverrideOfCommandID)

	_, err = svc.RequestUnlock(ctx, lockdown.UnlockInput{TenantID: "tenant-a", VehicleID: "veh-a"})
	assert.ErrorIs(t, err, lockdown.ErrAlreadyInFlight)

	_, err = svc.Approve(ctx, "tenant-a", unlock.ID, "admin", "release")
	require.NoError(t, err)
	_, err = svc.Dispatch(ctx, "tenant-a", unlock.ID, "ops")
	require.NoError(t, err)
	_, err = svc.Ack(ctx, "tenant-a", unlock.ID, "dev-cmd-2", "OK", "device")
	require.NoError(t, err)

	state, err = svc.State(ctx, "tenant-a", "veh-a")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StateReleased, state.Status)
	assert.Empty(t, state.ActiveCommandID)

	origDetail, err := svc.Detail(ctx, "tenant-a", lock.ID)
	require.NoError(t, err)
	assert.Contains(t, eventTypes(origDetail.Events), lockdown.EventOverridden)
}

func TestAckStateMachineGuardsAndTimeline(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-s", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	cmd, err := svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-s",
	})
	require.NoError(t, err)
	assert.Equal(t, lockdown.ApprovalPending, cmd.ApprovalStatus)
	_, err = svc.Approve(ctx, "tenant-a", cmd.ID, "admin", "")
	require.NoError(t, err)

	// Cannot ack before dispatch.
	_, err = svc.Ack(ctx, "tenant-a", cmd.ID, "dev-1", "OK", "device")
	assert.ErrorIs(t, err, lockdown.ErrInvalidTransition)

	_, err = svc.Dispatch(ctx, "tenant-a", cmd.ID, "ops")
	require.NoError(t, err)
	_, err = svc.Ack(ctx, "tenant-a", cmd.ID, "dev-1", "OK", "device")
	require.NoError(t, err)
	// Second ack is an invalid transition, not a duplicate event.
	_, err = svc.Ack(ctx, "tenant-a", cmd.ID, "dev-1", "OK", "device")
	assert.ErrorIs(t, err, lockdown.ErrInvalidTransition)

	failed, err := svc.Fail(ctx, "tenant-a", cmd.ID, "DEVICE_ERROR", "motor jam", "device")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StatusFailed, failed.Status)

	detail, err := svc.Detail(ctx, "tenant-a", cmd.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{
		lockdown.EventRequested, lockdown.EventApproved, lockdown.EventDispatched,
		lockdown.EventAcknowledged, lockdown.EventFailed,
	}, eventTypes(detail.Events))

	// Failure released the projection slot.
	state, err := svc.State(ctx, "tenant-a", "veh-s")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StateClear, state.Status)
	assert.Empty(t, state.ActiveCommandID)
}

func TestRejectCancelsAndAllowsNewRequest(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-r", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	cmd, err := svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-r"})
	require.NoError(t, err)
	rejected, err := svc.Reject(ctx, "tenant-a", cmd.ID, "admin", "false tamper")
	require.NoError(t, err)
	assert.Equal(t, lockdown.ApprovalRejected, rejected.ApprovalStatus)
	assert.Equal(t, lockdown.StatusCancelled, rejected.Status)

	state, err := svc.State(ctx, "tenant-a", "veh-r")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StateClear, state.Status)

	// The slot is free again.
	_, err = svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-r"})
	require.NoError(t, err)
}

func TestExpiryReleasesProjection(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-e", "tenant-a")
	now := time.Now().UTC()
	svc := newService(t, db, &now)
	ctx := context.Background()

	cmd, err := svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-e", TTL: 10 * time.Minute,
	})
	require.NoError(t, err)
	_, err = svc.Approve(ctx, "tenant-a", cmd.ID, "admin", "")
	require.NoError(t, err)
	_, err = svc.Dispatch(ctx, "tenant-a", cmd.ID, "ops")
	require.NoError(t, err)

	// Not yet expired.
	n, err := svc.ExpireStale(ctx, "tenant-a")
	require.NoError(t, err)
	assert.Zero(t, n)

	now = now.Add(11 * time.Minute)
	n, err = svc.ExpireStale(ctx, "tenant-a")
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	expired, err := svc.Get(ctx, "tenant-a", cmd.ID)
	require.NoError(t, err)
	assert.Equal(t, lockdown.StatusCancelled, expired.Status)
	assert.Equal(t, "expired", expired.ResultCode)

	state, err := svc.State(ctx, "tenant-a", "veh-e")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StateClear, state.Status)

	detail, err := svc.Detail(ctx, "tenant-a", cmd.ID)
	require.NoError(t, err)
	assert.Contains(t, eventTypes(detail.Events), lockdown.EventExpired)
}

func TestTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-t", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	cmd, err := svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-t"})
	require.NoError(t, err)

	// Cross-tenant reads and writes behave as if the row does not exist.
	_, err = svc.Get(ctx, "tenant-b", cmd.ID)
	assert.ErrorIs(t, err, lockdown.ErrNotFound)
	_, err = svc.Approve(ctx, "tenant-b", cmd.ID, "admin", "")
	assert.ErrorIs(t, err, lockdown.ErrNotFound)
	_, err = svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-b", VehicleID: "veh-t"})
	assert.ErrorIs(t, err, lockdown.ErrNotFound)
	listB, err := svc.List(ctx, "tenant-b", 50)
	require.NoError(t, err)
	assert.Empty(t, listB)
	_, err = svc.State(ctx, "tenant-b", "veh-t")
	assert.ErrorIs(t, err, lockdown.ErrNotFound)
}

func boolPtr(b bool) *bool { return &b }

func seedSpeed(t *testing.T, db *sql.DB, vehicleID, tenant string, speed float64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vehicle_latest_position
		(vehicle_id, tenant_id, device_time, latitude, longitude, speed)
		VALUES ($1, $2, datetime('now'), 19.0, 72.0, $3)`, vehicleID, tenant, speed)
	require.NoError(t, err)
}

// A non-safe-stop lockdown must be refused while the truck moves, and Dispatch
// re-checks the frozen payload instead of trusting request-time state.
func TestSafeStopEnforcedAtRequestAndDispatch(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-m", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	// No telemetry at all: cannot prove stationary, so fail closed.
	_, err := svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-m", SafeStop: boolPtr(false),
	})
	assert.ErrorIs(t, err, lockdown.ErrUnsafeMotion)

	seedSpeed(t, db, "veh-m", "tenant-a", 40)
	_, err = svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-m", SafeStop: boolPtr(false),
	})
	assert.ErrorIs(t, err, lockdown.ErrUnsafeMotion)

	// Stationary is accepted; the vehicle then starts moving before dispatch.
	_, err = db.Exec(`UPDATE vehicle_latest_position SET speed = 0 WHERE vehicle_id = 'veh-m'`)
	require.NoError(t, err)
	cmd, err := svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-m", SafeStop: boolPtr(false),
	})
	require.NoError(t, err)
	_, err = svc.Approve(ctx, "tenant-a", cmd.ID, "admin", "")
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE vehicle_latest_position SET speed = 55 WHERE vehicle_id = 'veh-m'`)
	require.NoError(t, err)
	_, err = svc.Dispatch(ctx, "tenant-a", cmd.ID, "ops")
	assert.ErrorIs(t, err, lockdown.ErrUnsafeMotion)
}

// Maker-checker: the requester cannot approve their own command.
func TestApproveRejectsSelfApproval(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-a2", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	cmd, err := svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-a2", IssuedBy: "admin",
	})
	require.NoError(t, err)
	_, err = svc.Approve(ctx, "tenant-a", cmd.ID, "admin", "self")
	assert.ErrorIs(t, err, lockdown.ErrSelfApproval)

	approved, err := svc.Approve(ctx, "tenant-a", cmd.ID, "supervisor", "verified")
	require.NoError(t, err)
	assert.Equal(t, lockdown.ApprovalApproved, approved.ApprovalStatus)
}

// An expired command can neither be approved nor dispatched.
func TestExpiredCommandCannotBeApprovedOrDispatched(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-x", "tenant-a")
	now := time.Now().UTC()
	svc := newService(t, db, &now)
	ctx := context.Background()

	cmd, err := svc.RequestLockdown(ctx, lockdown.RequestInput{
		TenantID: "tenant-a", VehicleID: "veh-x", TTL: time.Minute,
	})
	require.NoError(t, err)
	now = now.Add(2 * time.Minute)
	_, err = svc.Approve(ctx, "tenant-a", cmd.ID, "admin", "")
	assert.ErrorIs(t, err, lockdown.ErrExpired)

	// Approved in time, expired before dispatch.
	now = now.Add(-2 * time.Minute)
	_, err = svc.Approve(ctx, "tenant-a", cmd.ID, "admin", "")
	require.NoError(t, err)
	now = now.Add(2 * time.Minute)
	_, err = svc.Dispatch(ctx, "tenant-a", cmd.ID, "ops")
	assert.ErrorIs(t, err, lockdown.ErrExpired)
}

// A pending UNLOCK blocks a new LOCKDOWN (one physical command per vehicle),
// even though the acknowledged lockdown it releases is excluded.
func TestSingleInFlightAcrossModes(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-o", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	lock, err := svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-o"})
	require.NoError(t, err)
	_, err = svc.Approve(ctx, "tenant-a", lock.ID, "admin", "")
	require.NoError(t, err)
	_, err = svc.Dispatch(ctx, "tenant-a", lock.ID, "ops")
	require.NoError(t, err)
	_, err = svc.Ack(ctx, "tenant-a", lock.ID, "dev-1", "OK", "device")
	require.NoError(t, err)
	_, err = svc.Complete(ctx, "tenant-a", lock.ID, "device")
	require.NoError(t, err)

	_, err = svc.RequestUnlock(ctx, lockdown.UnlockInput{TenantID: "tenant-a", VehicleID: "veh-o"})
	require.NoError(t, err)

	_, err = svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-o"})
	assert.ErrorIs(t, err, lockdown.ErrAlreadyInFlight)
}

// A late ack must not project over a newer active command.
func TestLateAckDoesNotReleaseRelockedVehicle(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-l", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	lock, err := svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-l"})
	require.NoError(t, err)
	_, err = svc.Approve(ctx, "tenant-a", lock.ID, "admin", "")
	require.NoError(t, err)
	_, err = svc.Dispatch(ctx, "tenant-a", lock.ID, "ops")
	require.NoError(t, err)
	_, err = svc.Ack(ctx, "tenant-a", lock.ID, "dev-1", "OK", "device")
	require.NoError(t, err)

	unlock, err := svc.RequestUnlock(ctx, lockdown.UnlockInput{TenantID: "tenant-a", VehicleID: "veh-l"})
	require.NoError(t, err)
	_, err = svc.Approve(ctx, "tenant-a", unlock.ID, "admin", "")
	require.NoError(t, err)
	_, err = svc.Dispatch(ctx, "tenant-a", unlock.ID, "ops")
	require.NoError(t, err)

	// Simulate the vehicle being re-locked under a newer command while the
	// unlock ack was still in transit.
	_, err = db.Exec(`UPDATE vehicle_lockdown_states SET status = 'locked', active_command_id = $1
		WHERE vehicle_id = 'veh-l'`, lock.ID)
	require.NoError(t, err)

	_, err = svc.Ack(ctx, "tenant-a", unlock.ID, "dev-2", "OK", "device")
	require.NoError(t, err)
	state, err := svc.State(ctx, "tenant-a", "veh-l")
	require.NoError(t, err)
	assert.Equal(t, lockdown.StateLocked, state.Status, "late unlock ack must not release the re-locked vehicle")
	assert.Equal(t, lock.ID, state.ActiveCommandID)
}

// 00230: the real intent is persisted in command_type and the partial unique
// index enforces one in-flight command per vehicle and type at the DB level.
func TestLockdownCommandTypePersistedAndInflightIndex(t *testing.T) {
	db := openTestDB(t)
	seedVehicle(t, db, "veh-idx", "tenant-a")
	svc := newService(t, db, nil)
	ctx := context.Background()

	lock, err := svc.RequestLockdown(ctx, lockdown.RequestInput{TenantID: "tenant-a", VehicleID: "veh-idx"})
	require.NoError(t, err)
	var stored string
	require.NoError(t, db.QueryRow(`SELECT command_type FROM vehicle_commands WHERE id = ?`, lock.ID).Scan(&stored))
	assert.Equal(t, "LOCKDOWN", stored, "no E_STOP mapping: the row carries the real type")

	_, err = db.Exec(`INSERT INTO vehicle_commands
		(id, tenant_id, vehicle_id, command_type, status, issued_by, request_mode)
		VALUES ('vc-dup', 'tenant-a', 'veh-idx', 'LOCKDOWN', 'pending', 'ops', 'LOCKDOWN')`)
	assert.Error(t, err, "the partial unique index must reject a second in-flight lockdown")
}
