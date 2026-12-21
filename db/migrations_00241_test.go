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

// TestMigration00241HOSCorneringUpDown proves 00241 applies AND rolls back:
// HOS tables exist, the behaviour CHECK accepts harsh_cornering, DownTo(240)
// drops the tables and narrows the CHECK, and a re-up restores both.
func TestMigration00241HOSCorneringUpDown(t *testing.T) {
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

	_, err = database.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ('t241', 'T241 Fleet', 't241-fleet')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO drivers
		(id, driver_id, tenant_id, first_name, last_name, phone, license_number, license_expiry, status)
		VALUES ('d241', 'd241', 't241', 'HOS', 'Driver', '9990000241', 'DL-241', '2030-01-01', 'available')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO driver_behaviour_events
		(id, driver_id, event_type, severity, weight, metadata, occurred_at)
		VALUES ('be241', 'd241', 'harsh_cornering', 'medium', 5.0, '{}', CURRENT_TIMESTAMP)`)
	require.NoError(t, err, "widened CHECK accepts harsh_cornering")

	_, err = database.Exec(`INSERT INTO driver_duty_records
		(id, tenant_id, driver_id, status, source, started_at)
		VALUES ('ddr241', 't241', 'd241', 'driving', 'manual', CURRENT_TIMESTAMP)`)
	require.NoError(t, err)

	_, err = provider.DownTo(ctx, 240)
	require.NoError(t, err)

	var n int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('driver_duty_records','hos_violations')`).Scan(&n))
	require.Equal(t, 0, n, "HOS tables dropped on down")
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM driver_behaviour_events WHERE event_type = 'harsh_cornering'`).Scan(&n))
	require.Equal(t, 0, n, "cornering rows removed before narrowing CHECK")
	_, err = database.Exec(`INSERT INTO driver_behaviour_events
		(id, driver_id, event_type, severity, weight, metadata, occurred_at)
		VALUES ('be242', 'd241', 'harsh_cornering', 'medium', 5.0, '{}', CURRENT_TIMESTAMP)`)
	require.Error(t, err, "old CHECK rejects harsh_cornering after down")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO driver_behaviour_events
		(id, driver_id, event_type, severity, weight, metadata, occurred_at)
		VALUES ('be243', 'd241', 'harsh_cornering', 'medium', 5.0, '{}', CURRENT_TIMESTAMP)`)
	require.NoError(t, err, "re-up restores the widened CHECK")
	assertForeignKeyCheckClean(t, database, "00241 re-up")
}
