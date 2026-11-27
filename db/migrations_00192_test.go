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

// 00192 makes invoice numbers unique per tenant instead of globally by
// rebuilding the invoices table. Production SQLite runs with foreign_keys=ON
// on every pooled connection, and invoices is a referenced parent (payments is
// ON DELETE CASCADE, credit notes/geofence/freight-audit are NO ACTION), so
// this test runs the migration with FK enforcement ON and live child rows:
//   - a naive DROP TABLE invoices would silently delete every payment row
//     (CASCADE) or abort the migration (NO ACTION children);
//   - the rebuild must preserve invoices AND children, then pass
//     PRAGMA foreign_key_check.
func TestMigration00192InvoiceNumberPerTenant(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	// Force FK enforcement per connection, like internal/database's hook.
	database, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(1)")
	require.NoError(t, err)
	defer database.Close()

	var fkOn int
	require.NoError(t, database.QueryRow(`PRAGMA foreign_keys`).Scan(&fkOn))
	require.Equal(t, 1, fkOn, "test must run with production FK enforcement")

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	// Migrate to just before the rebuild, then seed live rows with children.
	_, err = provider.UpTo(ctx, 191)
	require.NoError(t, err)

	_, err = database.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'A', 'tenant-a'), ('tenant-b', 'B', 'tenant-b')`)
	require.NoError(t, err)
	// Invoice FK parents must exist, otherwise foreign_key_check reports the
	// seeded children as violations after the rebuild.
	for _, tc := range []struct{ tenant, cust, route, booking, num string }{
		{"tenant-a", "cust-a", "r-a", "bk-a", "INV/2026-27/0001"},
		{"tenant-b", "cust-b", "r-b", "bk-b", "INV/2026-27/0002"},
	} {
		_, err = database.Exec(`INSERT INTO customers (id, name, phone, tenant_id)
			VALUES (?, ?, '+919000000000', ?)`, tc.cust, "Customer "+tc.cust, tc.tenant)
		require.NoError(t, err)
		_, err = database.Exec(`INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id)
			VALUES (?, 'Mumbai', 'Pune', 150, 4, 5000, ?)`, tc.route, tc.tenant)
		require.NoError(t, err)
		_, err = database.Exec(`INSERT INTO bookings
			(id, booking_number, customer_id, pickup_date, route_id, vehicle_type, price, tenant_id)
			VALUES (?, ?, ?, datetime('now'), ?, 'truck', 100, ?)`,
			tc.booking, "BK-"+tc.booking, tc.cust, tc.route, tc.tenant)
		require.NoError(t, err)
	}
	insertInvoice := func(id, tenant, number string) error {
		booking, cust := "bk-a", "cust-a"
		if tenant == "tenant-b" {
			booking, cust = "bk-b", "cust-b"
		}
		_, err := database.Exec(`INSERT INTO invoices
			(id, invoice_number, booking_id, customer_id, subtotal, total, tenant_id)
			VALUES (?, ?, ?, ?, 100, 100, ?)`, id, number, booking, cust, tenant)
		return err
	}
	require.NoError(t, insertInvoice("inv-a", "tenant-a", "INV/2026-27/0001"))
	require.NoError(t, insertInvoice("inv-b", "tenant-b", "INV/2026-27/0002"))
	_, err = database.Exec(`INSERT INTO payments
		(id, invoice_id, payment_date, amount, method, tenant_id)
		VALUES ('pay-a', 'inv-a', datetime('now'), 100, 'cash', 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO credit_debit_notes
		(id, tenant_id, note_number, note_type, invoice_id, reason, taxable_value, total)
		VALUES ('note-a', 'tenant-a', 'CN/1', 'credit', 'inv-a', 'test', 10, 10)`)
	require.NoError(t, err)

	// The rebuild itself (Up migrates 00192 and only 00192).
	_, err = provider.Up(ctx)
	require.NoError(t, err, "rebuild must not abort on NO ACTION children")

	var invoiceCount, paymentCount, noteCount int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM invoices`).Scan(&invoiceCount))
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM payments`).Scan(&paymentCount))
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM credit_debit_notes`).Scan(&noteCount))
	require.Equal(t, 2, invoiceCount, "invoices must survive the rebuild")
	require.Equal(t, 1, paymentCount, "payment rows must survive the rebuild (no FK cascade)")
	require.Equal(t, 1, noteCount, "credit notes must survive the rebuild")
	assertForeignKeyCheckClean(t, database, "00192 up with live children")

	// New contract: per-tenant uniqueness, cross-tenant duplicates allowed.
	require.NoError(t, insertInvoice("inv-b2", "tenant-b", "INV/2026-27/0001"),
		"the same number must be allowed for a different tenant")
	require.Error(t, insertInvoice("inv-a2", "tenant-a", "INV/2026-27/0001"),
		"the same number must be rejected within one tenant")

	// Rollback needs globally unique numbers, so drop the cross-tenant
	// duplicates (inv-b2 carries tenant-a's number; inv-b would collide with
	// the post-rollback insert below).
	_, err = database.Exec(`DELETE FROM invoices WHERE id IN ('inv-b2', 'inv-b')`)
	require.NoError(t, err)
	_, err = provider.DownTo(ctx, 181)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00192 down")
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM payments`).Scan(&paymentCount))
	require.Equal(t, 1, paymentCount, "payment rows must survive the down rebuild")
	require.NoError(t, insertInvoice("inv-a3", "tenant-a", "INV/2026-27/0002"))
	require.Error(t, insertInvoice("inv-b3", "tenant-b", "INV/2026-27/0002"),
		"after rollback the global UNIQUE must be back")

	_, err = database.Exec(`DELETE FROM credit_debit_notes`)
	require.NoError(t, err)
	_, err = database.Exec(`DELETE FROM payments`)
	require.NoError(t, err)
	_, err = database.Exec(`DELETE FROM invoices`)
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00192 re-up")
}
