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

// TestMigration00208ReconciliationAgent proves the reconciliation tables
// apply, enforce source-ref and one-accepted-proposal uniques, and roll back.
func TestMigration00208ReconciliationAgent(t *testing.T) {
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

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-208', 'Recon', 't-208')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO reconciliation_items (id, tenant_id, source, source_ref, amount_minor, occurred_at)
		 VALUES ('item-1', 't-208', 'bank_statement', 'stmt-1', 125000, datetime('now'))`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO reconciliation_items (id, tenant_id, source, source_ref, amount_minor, occurred_at)
		 VALUES ('item-2', 't-208', 'bank_statement', 'stmt-1', 125000, datetime('now'))`)
	require.Error(t, err, "tenant+source+source_ref must be unique")

	_, err = database.Exec(
		`INSERT INTO reconciliation_proposals (id, tenant_id, item_id, confidence, match_type, status)
		 VALUES ('prop-1', 't-208', 'item-1', 0.9, 'exact', 'accepted')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO reconciliation_proposals (id, tenant_id, item_id, confidence, match_type, status)
		 VALUES ('prop-2', 't-208', 'item-1', 0.8, 'fuzzy', 'accepted')`)
	require.Error(t, err, "only one accepted proposal per item")
	_, err = database.Exec(
		`INSERT INTO reconciliation_proposals (id, tenant_id, item_id, confidence, match_type, status)
		 VALUES ('prop-3', 't-208', 'item-1', 0.5, 'fuzzy', 'rejected'), ('prop-4', 't-208', 'item-1', 0.4, 'rule', 'superseded')`)
	require.NoError(t, err, "non-accepted proposals are not limited")

	_, err = database.Exec(
		`INSERT INTO reconciliation_items (id, tenant_id, source, source_ref, amount_minor, occurred_at)
		 VALUES ('item-x', 'missing-tenant', 'manual', 'x', 1, datetime('now'))`)
	require.Error(t, err, "tenant FK trigger must reject an unknown tenant")

	_, err = provider.DownTo(ctx, 207)
	require.NoError(t, err)

	var tables int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name LIKE 'reconciliation_%'`).Scan(&tables))
	require.Zero(t, tables, "reconciliation tables must be dropped on down")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00208 re-up")
}
