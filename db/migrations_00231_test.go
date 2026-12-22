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

// TestMigration00231PTTMessagesRetryWindow proves the three columns are added
// with their defaults, legacy rows are backfilled and the migration rolls back
// without losing rows.
func TestMigration00231PTTMessagesRetryWindow(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	database, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 230)
	require.NoError(t, err)

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-a', 'A', 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO vehicles
		(id, registration_number, vehicle_number, vehicle_type, capacity, status, tenant_id)
		VALUES ('veh-a', 'MH12A', 'MH12A', 'truck', 1000, 'available', 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO ptt_messages
		(id, tenant_id, vehicle_id, direction, status, sent_at, created_at)
		VALUES ('ptt-old', 'tenant-a', 'veh-a', 'DISPATCH_TO_DRIVER', 'QUEUED',
		        '2026-01-02 03:04:05', '2026-01-01 00:00:00')`)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 231)
	require.NoError(t, err)

	for _, col := range []string{"attempts", "eligible_after", "expires_at"} {
		var n int
		require.NoError(t, database.QueryRow(
			`SELECT COUNT(*) FROM pragma_table_info('ptt_messages') WHERE name = ?`, col).Scan(&n), col)
		require.Equal(t, 1, n, "ptt_messages missing column "+col)
	}

	var attempts int
	var eligible string
	var expires sql.NullString
	require.NoError(t, database.QueryRow(
		`SELECT attempts, strftime('%Y-%m-%d %H:%M:%S', eligible_after), expires_at FROM ptt_messages WHERE id = 'ptt-old'`).
		Scan(&attempts, &eligible, &expires))
	require.Zero(t, attempts, "existing rows default to zero attempts")
	require.Equal(t, "2026-01-02 03:04:05", eligible, "legacy rows are backfilled from sent_at")
	require.False(t, expires.Valid)

	_, err = database.Exec(`INSERT INTO ptt_messages
		(id, tenant_id, vehicle_id, direction, attempts, eligible_after, expires_at)
		VALUES ('ptt-new', 'tenant-a', 'veh-a', 'DISPATCH_TO_DRIVER', 2,
		        '2026-02-01 00:00:00', '2026-02-01 01:00:00')`)
	require.NoError(t, err)

	_, err = provider.DownTo(ctx, 230)
	require.NoError(t, err)
	for _, col := range []string{"attempts", "eligible_after", "expires_at"} {
		var n int
		require.NoError(t, database.QueryRow(
			`SELECT COUNT(*) FROM pragma_table_info('ptt_messages') WHERE name = ?`, col).Scan(&n), col)
		require.Zero(t, n, "down drops "+col)
	}
	var rows int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM ptt_messages`).Scan(&rows))
	require.Equal(t, 2, rows, "down keeps every message")
}
