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

// TestMigration00241PnLRollupsAIReports proves 00241 applies and rolls back,
// that dimension rows are unique per day, that the status/dimension CHECKs
// hold, and that the tenant FK triggers fail closed on both tables.
func TestMigration00241PnLRollupsAIReports(t *testing.T) {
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

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('t-241', 'PnL 241', 't-241'), ('t-241b', 'PnL 241 B', 't-241b')`)
	require.NoError(t, err)

	insertRollup := func(id, tenant, day, dimension, dimID string) error {
		_, err := database.Exec(`INSERT INTO pnl_dimension_daily
			(id, tenant_id, snapshot_date, dimension, dimension_id, revenue, margin)
			VALUES (?, ?, ?, ?, ?, 100, 40)`, id, tenant, day, dimension, dimID)
		return err
	}
	require.NoError(t, insertRollup("r1", "t-241", "2026-01-05", "route", "route-1"))
	require.Error(t, insertRollup("r2", "t-241", "2026-01-05", "route", "route-1"),
		"one row per tenant/day/dimension/id")
	require.NoError(t, insertRollup("r3", "t-241b", "2026-01-05", "route", "route-1"),
		"another tenant has its own namespace")
	require.Error(t, insertRollup("r4", "t-241", "2026-01-05", "driver", "d1"),
		"unknown dimension must be rejected")
	_, err = database.Exec(`INSERT INTO pnl_dimension_daily
		(id, tenant_id, snapshot_date, dimension, dimension_id)
		VALUES ('r5', 'does-not-exist', '2026-01-05', 'vehicle', 'v1')`)
	require.Error(t, err, "tenant trigger must reject an unknown tenant")

	insertReport := func(id, tenant, status string) error {
		_, err := database.Exec(`INSERT INTO pnl_ai_reports
			(id, tenant_id, from_date, to_date, snapshot_hash, status)
			VALUES (?, ?, '2026-01-01', '2026-01-31', 'hash-1', ?)`, id, tenant, status)
		return err
	}
	require.NoError(t, insertReport("a1", "t-241", "pending_approval"))
	require.Error(t, insertReport("a2", "t-241", "published"),
		"only the approval lifecycle statuses exist")
	require.Error(t, insertReport("a3", "does-not-exist", "pending_approval"),
		"tenant trigger must reject an unknown tenant")

	// Approval is a state transition, not an insert-time final state.
	_, err = database.Exec(`UPDATE pnl_ai_reports SET status = 'approved', approved_by = 'admin'
		WHERE id = 'a1' AND status = 'pending_approval'`)
	require.NoError(t, err)

	_, err = provider.DownTo(ctx, 240)
	require.NoError(t, err)
	for _, table := range []string{"pnl_dimension_daily", "pnl_ai_reports"} {
		var n int
		require.NoError(t, database.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n))
		require.Equal(t, 0, n, table+" must be dropped on down")
	}
	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00241 re-up")
}
