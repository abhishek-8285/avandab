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

// TestMigration00210SAPIntegrationSync proves the sync-state table, the
// accounting sync retry columns and the accounting mapping metadata apply
// and roll back cleanly.
func TestMigration00210SAPIntegrationSync(t *testing.T) {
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

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-210', 'SAP', 't-210')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO integration_sync_states (id, tenant_id, adapter, entity, direction, cursor)
		 VALUES ('sync-1', 't-210', 'sap', 'invoice', 'out', 'cursor-1')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO integration_sync_states (id, tenant_id, adapter, entity, direction)
		 VALUES ('sync-2', 't-210', 'sap', 'invoice', 'out')`)
	require.Error(t, err, "tenant+adapter+entity+direction must be unique")
	_, err = database.Exec(
		`INSERT INTO integration_sync_states (id, tenant_id, adapter, entity, direction)
		 VALUES ('sync-3', 't-210', 'sap', 'invoice', 'in')`)
	require.NoError(t, err, "the opposite direction is a separate state row")

	_, err = database.Exec(
		`INSERT INTO accounting_sync_log (id, idempotency_key, direction, entity_type, entity_id, adapter, payload_json, tenant_id)
		 VALUES ('log-1', 'idem-210', 'out', 'invoice', 'inv-210', 'sap', '{}', 't-210')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`UPDATE accounting_sync_log
		 SET next_attempt_at = datetime('now', '+5 minutes'), last_attempt_at = datetime('now'), error_code = 'SAP-503'
		 WHERE id = 'log-1'`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO accounting_mapping (id, entity_type, entity_id, adapter, external_id, tenant_id, external_type, status)
		 VALUES ('map-1', 'invoice', 'inv-210', 'sap', 'SAP-INV-1', 't-210', 'billing_document', 'synced')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO accounting_mapping (id, entity_type, entity_id, adapter, external_id, tenant_id)
		 VALUES ('map-x', 'invoice', 'inv-x', 'sap', 'SAP-X', 'missing-tenant')`)
	require.Error(t, err, "tenant FK trigger must reject an unknown tenant")

	_, err = provider.DownTo(ctx, 209)
	require.NoError(t, err)

	var n int
	for table, cols := range map[string][]string{
		"accounting_sync_log": {"next_attempt_at", "last_attempt_at", "error_code"},
		"accounting_mapping":  {"tenant_id", "external_type", "synced_at", "status"},
	} {
		for _, col := range cols {
			require.NoError(t, database.QueryRow(
				`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, col).Scan(&n))
			require.Zero(t, n, table+"."+col+" must be dropped on down")
		}
	}
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name = 'integration_sync_states'`).Scan(&n))
	require.Zero(t, n, "integration_sync_states must be dropped on down")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00210 re-up")
}
