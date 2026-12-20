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

// TestMigration00209SettlementBatches proves the settlement batch tables,
// signed line amounts, per-batch source-ref unique and the payout_instructions
// batch link apply and roll back cleanly.
func TestMigration00209SettlementBatches(t *testing.T) {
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

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-209', 'Settlement', 't-209')`)
	require.NoError(t, err)
	_, err = database.Exec(`
		INSERT INTO drivers (id, driver_id, first_name, last_name, phone, status, tenant_id, updated_at)
		VALUES ('drv-209', 'D-209', 'A', 'B', '9000000209', 'available', 't-209', datetime('now')),
		       ('drv-210', 'D-210', 'C', 'D', '9000000210', 'available', 't-209', datetime('now'))`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO settlement_batches (id, tenant_id, batch_number) VALUES ('batch-1', 't-209', 'B-1'), ('batch-2', 't-209', 'B-2')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO settlement_batch_lines (id, tenant_id, batch_id, source_ref, amount_minor)
		 VALUES ('line-1', 't-209', 'batch-1', 'payout-1', -500), ('line-2', 't-209', 'batch-1', 'payout-2', 1000)`)
	require.NoError(t, err, "signed paise must accept negative debits")
	_, err = database.Exec(
		`INSERT INTO settlement_batch_lines (id, tenant_id, batch_id, source_ref, amount_minor)
		 VALUES ('line-3', 't-209', 'batch-1', 'payout-1', 100)`)
	require.Error(t, err, "source ref must be unique per batch")
	_, err = database.Exec(
		`INSERT INTO settlement_batch_lines (id, tenant_id, batch_id, source_ref, amount_minor)
		 VALUES ('line-4', 't-209', 'batch-2', 'payout-1', 100)`)
	require.NoError(t, err, "same source ref in another batch is allowed")

	_, err = database.Exec(
		`INSERT INTO payout_instructions (id, tenant_id, driver_id, amount, idempotency_key, settlement_batch_id)
		 VALUES ('pi-1', 't-209', 'drv-209', 100, 'idem-1', 'batch-1')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO payout_instructions (id, tenant_id, driver_id, amount, idempotency_key, settlement_batch_id)
		 VALUES ('pi-2', 't-209', 'drv-209', 200, 'idem-2', 'batch-1')`)
	require.Error(t, err, "one payout instruction per driver per batch")
	_, err = database.Exec(
		`INSERT INTO payout_instructions (id, tenant_id, driver_id, amount, idempotency_key, settlement_batch_id)
		 VALUES ('pi-3', 't-209', 'drv-209', 200, 'idem-3', 'batch-2'), ('pi-4', 't-209', 'drv-210', 200, 'idem-4', 'batch-1')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO settlement_batches (id, tenant_id, batch_number) VALUES ('batch-x', 'missing-tenant', 'B-X')`)
	require.Error(t, err, "tenant FK trigger must reject an unknown tenant")

	_, err = provider.DownTo(ctx, 208)
	require.NoError(t, err)

	var n int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('payout_instructions') WHERE name = 'settlement_batch_id'`).Scan(&n))
	require.Zero(t, n, "settlement_batch_id must be dropped on down")
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name LIKE 'settlement_batch%'`).Scan(&n))
	require.Zero(t, n, "settlement batch tables must be dropped on down")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00209 re-up")
}
