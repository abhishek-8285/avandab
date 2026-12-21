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

// TestMigration00234LedgerPostingOutbox proves the live-row partial unique
// index allows one pending/processing posting per source document, releases it
// on done/failed, scopes by tenant, and that the migration rolls back.
func TestMigration00234LedgerPostingOutbox(t *testing.T) {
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
		('t-234', 'Posting', 't-234'), ('t-235', 'Other', 't-235')`)
	require.NoError(t, err)

	insert := func(id, tenant, sourceTable, sourceID, status string) error {
		_, err := database.Exec(`INSERT INTO ledger_posting_outbox
			(id, tenant_id, source_table, source_id, status) VALUES (?, ?, ?, ?, ?)`,
			id, tenant, sourceTable, sourceID, status)
		return err
	}

	require.NoError(t, insert("o1", "t-234", "payments", "pay-1", "pending"))
	require.Error(t, insert("o2", "t-234", "payments", "pay-1", "pending"),
		"a live posting already exists for this source")
	require.Error(t, insert("o3", "t-234", "payments", "pay-1", "processing"),
		"processing also competes for the source")
	require.NoError(t, insert("o4", "t-235", "payments", "pay-1", "pending"),
		"the same source id in another tenant is a different document")

	// done releases the source for a later retry.
	_, err = database.Exec(`UPDATE ledger_posting_outbox SET status = 'done' WHERE id = 'o1'`)
	require.NoError(t, err)
	require.NoError(t, insert("o5", "t-234", "payments", "pay-1", "pending"))

	// failed releases it too (manual repair can re-enqueue).
	_, err = database.Exec(`UPDATE ledger_posting_outbox SET status = 'failed' WHERE id = 'o5'`)
	require.NoError(t, err)
	require.NoError(t, insert("o6", "t-234", "payments", "pay-1", "pending"))

	// A different source document is independent, and defaults apply.
	_, err = database.Exec(`INSERT INTO ledger_posting_outbox
		(id, tenant_id, source_table, source_id) VALUES ('o7', 't-234', 'invoices', 'inv-1')`)
	require.NoError(t, err)
	var status string
	var attempts int
	require.NoError(t, database.QueryRow(
		`SELECT status, attempts FROM ledger_posting_outbox WHERE id = 'o7'`).Scan(&status, &attempts))
	require.Equal(t, "pending", status)
	require.Equal(t, 0, attempts)

	// Bad status is rejected by the CHECK.
	require.Error(t, insert("o8", "t-234", "payments", "pay-2", "bogus"))

	_, err = provider.DownTo(ctx, 233)
	require.NoError(t, err)
}
