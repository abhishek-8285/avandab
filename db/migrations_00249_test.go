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

func TestMigration00249PaymentRequests(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig_00249.db")
	database, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 249)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "after 00249 up")

	var n int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='payment_requests'`).Scan(&n))
	require.Equal(t, 1, n)

	_, err = database.ExecContext(ctx,
		`INSERT INTO tenants (id, name, slug) VALUES ('t-pr', 'Pay Req', 't-pr')`)
	require.NoError(t, err)
	_, err = database.ExecContext(ctx,
		`INSERT INTO customers (id, name, phone, tenant_id) VALUES ('cust-pr', 'C', '+919000000030', 't-pr')`)
	require.NoError(t, err)
	_, err = database.ExecContext(ctx,
		`INSERT INTO invoices (id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total, payment_status, tenant_id, status)
		 VALUES ('inv-pr', 'INV-PR', 'bk-pr', 'cust-pr', 100, 0, 0, 100, 'pending', 't-pr', 'outstanding')`)
	require.NoError(t, err)

	// Tenant guard: unknown tenant is rejected by the 00103 trigger.
	_, err = database.ExecContext(ctx,
		`INSERT INTO payment_requests (id, tenant_id, invoice_id, channel, recipient, dedupe_key)
		 VALUES ('pr-x', 'no-such-tenant', 'inv-pr', 'email', 'a@b.c', 'k-x')`)
	require.Error(t, err)

	_, err = database.ExecContext(ctx,
		`INSERT INTO payment_requests (id, tenant_id, invoice_id, channel, recipient, dedupe_key)
		 VALUES ('pr-1', 't-pr', 'inv-pr', 'email', 'a@b.c', 'k-1')`)
	require.NoError(t, err)
	// Idempotency ledger: one row per tenant+dedupe key.
	_, err = database.ExecContext(ctx,
		`INSERT INTO payment_requests (id, tenant_id, invoice_id, channel, recipient, dedupe_key)
		 VALUES ('pr-dup', 't-pr', 'inv-pr', 'email', 'a@b.c', 'k-1')`)
	require.Error(t, err)

	_, err = provider.DownTo(ctx, 248)
	require.NoError(t, err)
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='payment_requests'`).Scan(&n))
	require.Equal(t, 0, n, "down drops the table")
}
