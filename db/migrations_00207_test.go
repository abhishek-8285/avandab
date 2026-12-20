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

// TestMigration00207CollectionsAgent proves the collections tables apply,
// enforce their partial uniques, and roll back cleanly.
func TestMigration00207CollectionsAgent(t *testing.T) {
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

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-207', 'Collections', 't-207')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO collection_runs (id, tenant_id, run_type) VALUES ('run-1', 't-207', 'sweep')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO collection_cases (id, tenant_id, invoice_id, run_id)
		 VALUES ('case-1', 't-207', 'inv-207', 'run-1')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO collection_cases (id, tenant_id, invoice_id)
		 VALUES ('case-2', 't-207', 'inv-207')`)
	require.Error(t, err, "second active case for one invoice must be rejected")

	_, err = database.Exec(
		`INSERT INTO collection_messages (id, tenant_id, case_id, direction, channel, provider, provider_message_id)
		 VALUES ('msg-1', 't-207', 'case-1', 'outbound', 'whatsapp', 'twilio', 'SM-1')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO collection_messages (id, tenant_id, case_id, direction, channel, provider, provider_message_id)
		 VALUES ('msg-2', 't-207', 'case-1', 'outbound', 'whatsapp', 'twilio', 'SM-1')`)
	require.Error(t, err, "provider message id must be deduped")
	_, err = database.Exec(
		`INSERT INTO collection_messages (id, tenant_id, case_id, direction, channel)
		 VALUES ('msg-3', 't-207', 'case-1', 'inbound', 'call'), ('msg-4', 't-207', 'case-1', 'inbound', 'call')`)
	require.NoError(t, err, "NULL provider message ids are not deduped")

	_, err = database.Exec(
		`INSERT INTO collection_outcomes (id, tenant_id, case_id, outcome)
		 VALUES ('out-1', 't-207', 'case-1', 'paid')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO collection_outcomes (id, tenant_id, case_id, outcome)
		 VALUES ('out-2', 't-207', 'case-1', 'written_off')`)
	require.Error(t, err, "a case may only have one terminal outcome")
	_, err = database.Exec(
		`INSERT INTO collection_outcomes (id, tenant_id, case_id, outcome)
		 VALUES ('out-3', 't-207', 'case-1', 'partial_payment'), ('out-4', 't-207', 'case-1', 'promise_to_pay')`)
	require.NoError(t, err, "non-terminal outcomes are not limited")

	_, err = database.Exec(
		`INSERT INTO collection_runs (id, tenant_id) VALUES ('run-x', 'missing-tenant')`)
	require.Error(t, err, "tenant FK trigger must reject an unknown tenant")

	_, err = provider.DownTo(ctx, 206)
	require.NoError(t, err)

	var tables int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name LIKE 'collection_%'`).Scan(&tables))
	require.Zero(t, tables, "collections tables must be dropped on down")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00207 re-up")
}
