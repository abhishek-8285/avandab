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

func TestMigration00248TransportDocumentChain(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig_00248.db")
	database, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 248)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "after 00248 up")

	for _, table := range []string{"lrs", "lr_trip_links", "hire_slips", "loading_challans", "lorry_arrivals"} {
		var n int
		require.NoError(t, database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n))
		require.Equal(t, 1, n, table+" must exist")
	}

	// Tenant guard: an unknown tenant is rejected by the 00103 trigger.
	_, err = database.ExecContext(ctx,
		`INSERT INTO lrs (id, tenant_id, lr_number) VALUES ('lr-x', 'no-such-tenant', 'LR/X/1')`)
	require.Error(t, err, "tenant FK trigger must reject unknown tenant")

	// A real tenant row inserts cleanly.
	_, err = database.ExecContext(ctx,
		`INSERT INTO lrs (id, tenant_id, lr_number) VALUES ('lr-x', '1', 'LR/X/1')`)
	require.NoError(t, err)

	// Down rollback removes the whole chain.
	_, err = provider.DownTo(ctx, 247)
	require.NoError(t, err)
	for _, table := range []string{"lrs", "lr_trip_links", "hire_slips", "loading_challans", "lorry_arrivals"} {
		var n int
		require.NoError(t, database.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n))
		require.Equal(t, 0, n, table+" must drop on down")
	}
	assertForeignKeyCheckClean(t, database, "after 00248 down")
}
