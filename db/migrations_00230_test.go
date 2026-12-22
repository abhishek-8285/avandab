package db

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// TestMigration00230VehicleCommandsLockdownTypes proves the vehicle_commands
// rebuild preserves rows, indexes, tenant triggers and the child tables that
// reference it (events, lockdown projection), accepts LOCKDOWN/UNLOCK, makes
// the one-in-flight unique index effective, and rolls back with the legacy
// type mapping.
func TestMigration00230VehicleCommandsLockdownTypes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	database, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(1)")
	require.NoError(t, err)
	defer database.Close()

	var fkOn int
	require.NoError(t, database.QueryRow(`PRAGMA foreign_keys`).Scan(&fkOn))
	require.Equal(t, 1, fkOn, "test must run with production FK enforcement")

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 229)
	require.NoError(t, err)

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-a', 'A', 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO vehicles
		(id, registration_number, vehicle_number, vehicle_type, capacity, status, tenant_id)
		VALUES ('veh-a', 'MH12A', 'MH12A', 'truck', 1000, 'available', 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO vehicle_commands
		(id, tenant_id, vehicle_id, command_type, status, issued_by)
		VALUES ('vc-legacy', 'tenant-a', 'veh-a', 'E_STOP', 'pending', 'ops')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO vehicle_command_events
		(id, tenant_id, command_id, vehicle_id, event_type, actor)
		VALUES ('ev-1', 'tenant-a', 'vc-legacy', 'veh-a', 'requested', 'ops')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO vehicle_lockdown_states
		(vehicle_id, tenant_id, status, active_command_id)
		VALUES ('veh-a', 'tenant-a', 'lock_requested', 'vc-legacy')`)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 230)
	require.NoError(t, err)

	for _, q := range []struct {
		name string
		sql  string
		want int
	}{
		{"commands", `SELECT COUNT(*) FROM vehicle_commands`, 1},
		{"events", `SELECT COUNT(*) FROM vehicle_command_events`, 1},
		{"lockdown states", `SELECT COUNT(*) FROM vehicle_lockdown_states`, 1},
		{"tenant triggers", `SELECT COUNT(*) FROM sqlite_master WHERE type='trigger' AND name IN ('trg_vehicle_commands_tenant_fk_insert','trg_vehicle_commands_tenant_fk_update')`, 2},
		{"indexes", `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name IN ('idx_vehicle_commands_tenant_veh','idx_vehicle_commands_status','uq_vehicle_commands_inflight_lockdown')`, 3},
	} {
		var n int
		require.NoError(t, database.QueryRow(q.sql).Scan(&n), q.name)
		require.Equal(t, q.want, n, q.name)
	}
	assertForeignKeyCheckClean(t, database, "00230 up with child rows")

	insertCommand := func(id, commandType, status string) error {
		_, err := database.Exec(`INSERT INTO vehicle_commands
			(id, tenant_id, vehicle_id, command_type, status, issued_by, request_mode)
			VALUES (?, 'tenant-a', 'veh-a', ?, ?, 'ops', ?)`, id, commandType, status, commandType)
		return err
	}
	require.NoError(t, insertCommand("vc-lock", "LOCKDOWN", "pending"))
	require.Error(t, insertCommand("vc-lock-dup", "LOCKDOWN", "pending"),
		"one in-flight lockdown command per vehicle")
	require.NoError(t, insertCommand("vc-unlock", "UNLOCK", "pending"),
		"the unlock override must coexist with the acknowledged lockdown it releases")
	require.Error(t, insertCommand("vc-unlock-dup", "UNLOCK", "pending"),
		"one in-flight unlock command per vehicle")
	require.Error(t, insertCommand("vc-bad", "SELF_DESTRUCT", "pending"),
		"unknown command types stay rejected")

	// Terminal state releases the slot.
	_, err = database.Exec(`UPDATE vehicle_commands SET status = 'executed' WHERE id = 'vc-lock'`)
	require.NoError(t, err)
	require.NoError(t, insertCommand("vc-lock-2", "LOCKDOWN", "pending"))

	_, err = provider.DownTo(ctx, 229)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00230 down")

	var mapped, mode string
	require.NoError(t, database.QueryRow(`SELECT command_type, request_mode FROM vehicle_commands WHERE id = 'vc-lock'`).
		Scan(&mapped, &mode))
	require.Equal(t, "E_STOP", mapped, "down maps LOCKDOWN back to the legacy type")
	require.Equal(t, "LOCKDOWN", mode, "request_mode preserves the real intent")
	require.NoError(t, database.QueryRow(`SELECT command_type FROM vehicle_commands WHERE id = 'vc-unlock'`).
		Scan(&mapped))
	require.Equal(t, "RESUME_MISSION", mapped)
	require.Error(t, insertCommand("vc-lock-3", "LOCKDOWN", "pending"),
		"down restores the 00137 CHECK")

	_, err = provider.UpTo(ctx, 230)
	require.NoError(t, err)
	require.NoError(t, insertCommand("vc-lock-4", "LOCKDOWN", "pending"))
}
