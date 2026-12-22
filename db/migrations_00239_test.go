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

// TestMigration00239EPODExceptionAgent proves 00239 applies and rolls back,
// that the live-dedupe partial index allows history but not two live rows with
// the same key, and that the action audit is append-only.
func TestMigration00239EPODExceptionAgent(t *testing.T) {
	database, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "mig.db"))
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-238', 'ePOD', 't-238')`)
	require.NoError(t, err)

	insert := func(id, status, dedupe string) error {
		_, err := database.Exec(`INSERT INTO epod_exceptions
			(id, tenant_id, trip_id, stop_id, exception_type, severity, status, assigned_to, dedupe_key)
			VALUES (?, 't-238', 'trip-1', 'stop-1', 'missing_signature', 'medium', ?, 'consignee', ?)`,
			id, status, dedupe)
		return err
	}
	require.NoError(t, insert("ex-1", "open", "stop-1:missing_signature"))
	require.Error(t, insert("ex-2", "acknowledged", "stop-1:missing_signature"),
		"two live exceptions for the same key are forbidden")

	_, err = database.Exec(`UPDATE epod_exceptions SET status = 'resolved' WHERE id = 'ex-1'`)
	require.NoError(t, err)
	require.NoError(t, insert("ex-3", "open", "stop-1:missing_signature"),
		"history must not block a new occurrence")

	_, err = database.Exec(`INSERT INTO epod_exception_actions
		(id, tenant_id, exception_id, action, reason, actor)
		VALUES ('act-1', 't-238', 'ex-1', 'accept', 'ok', 'u-1')`)
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE epod_exception_actions SET reason = 'rewritten' WHERE id = 'act-1'`)
	require.Error(t, err, "audit rows are append-only")
	_, err = database.Exec(`DELETE FROM epod_exception_actions WHERE id = 'act-1'`)
	require.Error(t, err, "audit rows are append-only")

	var rules int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM alert_rules WHERE source = 'epod'`).Scan(&rules))
	require.Equal(t, 2, rules)

	_, err = provider.DownTo(ctx, 238)
	require.NoError(t, err)
	for _, table := range []string{"epod_exceptions", "epod_exception_actions"} {
		var n int
		require.NoError(t, database.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n))
		require.Zero(t, n, table+" must be dropped")
	}
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM alert_rules WHERE source = 'epod'`).Scan(&rules))
	require.Zero(t, rules)
}
