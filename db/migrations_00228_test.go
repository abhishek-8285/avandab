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

// TestMigration00228JournalVoucherSourceUnique proves the partial unique index
// allows exactly one live voucher per source document, ignores voided ones and
// scopes by tenant, and that the migration rolls back.
func TestMigration00228JournalVoucherSourceUnique(t *testing.T) {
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
		('t-228', 'Books', 't-228'), ('t-229', 'Other', 't-229')`)
	require.NoError(t, err)

	insert := func(id, tenant, no, sourceTable, sourceID, status string) error {
		_, err := database.Exec(`INSERT INTO journal_vouchers
			(id, tenant_id, voucher_no, source_table, source_id, entry_date, status)
			VALUES (?, ?, ?, ?, ?, '2026-01-10', ?)`,
			id, tenant, no, sourceTable, sourceID, status)
		return err
	}

	require.NoError(t, insert("v1", "t-228", "JV/1", "invoices", "inv-1", "posted"))
	require.Error(t, insert("v2", "t-228", "JV/2", "invoices", "inv-1", "posted"),
		"a live voucher already exists for this source")
	require.Error(t, insert("v3", "t-228", "JV/3", "invoices", "inv-1", "draft"),
		"any non-void status competes for the source")
	require.NoError(t, insert("v4", "t-229", "JV/1", "invoices", "inv-1", "posted"),
		"the same source id in another tenant is a different document")

	// Voiding releases the source for a corrected re-post.
	_, err = database.Exec(`UPDATE journal_vouchers SET status = 'void' WHERE id = 'v1'`)
	require.NoError(t, err)
	require.NoError(t, insert("v5", "t-228", "JV/2", "invoices", "inv-1", "posted"))

	// Vouchers without a source document are not constrained.
	require.NoError(t, insert("v6", "t-228", "JV/3", "", "", "posted"))
	require.NoError(t, insert("v7", "t-228", "JV/4", "", "", "posted"))

	_, err = provider.DownTo(ctx, 227)
	require.NoError(t, err)
}
