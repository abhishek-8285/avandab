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

// TestMigration00235TPMSAndAlertIVR proves 00235 applies and rolls back, that
// TPMS ingest is idempotent per tenant+sensor+time, that a sensor is unique per
// tenant spec, and that only one live alert IVR call exists per alert+number.
func TestMigration00235TPMSAndAlertIVR(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	database, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('t-235', 'TPMS', 't-235'), ('t-236', 'Other', 't-236')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO tyres (id, tenant_id, serial_number, brand, size)
		VALUES ('ty-235', 't-235', 'SN-235', 'MRF', '295/80R22.5'),
		       ('ty-236', 't-235', 'SN-236', 'MRF', '295/80R22.5')`)
	require.NoError(t, err)

	insertReading := func(id, tenant, sensor, at string) error {
		_, err := database.Exec(`INSERT INTO tpms_readings
			(id, tenant_id, sensor_id, tyre_id, pressure_kpa, temp_c, observed_at)
			VALUES (?, ?, ?, 'ty-235', 690, 40, ?)`, id, tenant, sensor, at)
		return err
	}
	require.NoError(t, insertReading("r1", "t-235", "S-1", "2026-12-21 10:00:00"))
	require.Error(t, insertReading("r2", "t-235", "S-1", "2026-12-21 10:00:00"),
		"same sensor+observed_at is a replay")
	require.NoError(t, insertReading("r3", "t-235", "S-1", "2026-12-21 10:05:00"))
	require.NoError(t, insertReading("r4", "t-236", "S-1", "2026-12-21 10:00:00"),
		"another tenant owns its own sensor namespace")

	_, err = database.Exec(`INSERT INTO tyre_pressure_specs (tyre_id, tenant_id, sensor_id)
		VALUES ('ty-235', 't-235', 'S-1')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO tyre_pressure_specs (tyre_id, tenant_id, sensor_id)
		VALUES ('ty-236', 't-235', 'S-1')`)
	require.Error(t, err, "one tyre per sensor inside a tenant")

	_, err = database.Exec(`INSERT INTO alerts (id, source, alert_type, severity, status,
		dedup_key, title, message, tenant_id, ack_status, created_at, updated_at,
		first_seen_at, last_seen_at)
		VALUES ('al-235', 'telemetry', 'cargo_lock_tamper', 'critical', 'open', 'dk-235',
		'Tamper', 'Tamper', 't-235', 'open', datetime('now'), datetime('now'),
		datetime('now'), datetime('now'))`)
	require.NoError(t, err)

	insertCall := func(id, phone, status string) error {
		_, err := database.Exec(`INSERT INTO call_jobs
			(id, tenant_id, purpose, alert_id, recipient_type, recipient_phone, status,
			 created_at, updated_at)
			VALUES (?, 't-235', 'alert_ivr', 'al-235', 'dispatcher', ?, ?,
			 datetime('now'), datetime('now'))`, id, phone, status)
		return err
	}
	require.NoError(t, insertCall("cj1", "+919800000001", "queued"))
	require.Error(t, insertCall("cj2", "+919800000001", "dialing"),
		"one live call per alert+number")
	require.NoError(t, insertCall("cj3", "+919800000002", "queued"),
		"another number is independent")
	_, err = database.Exec(`UPDATE call_jobs SET status = 'completed' WHERE id = 'cj1'`)
	require.NoError(t, err)
	require.NoError(t, insertCall("cj4", "+919800000001", "queued"),
		"terminal status releases the number")

	_, err = provider.DownTo(ctx, 234)
	require.NoError(t, err)
}
