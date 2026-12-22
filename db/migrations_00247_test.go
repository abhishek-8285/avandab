package db_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// TestMigration00247MultiBillCollectionsTDS proves the payment-link tables
// apply, enforce tenant/link identity and roll back cleanly.
func TestMigration00247MultiBillCollectionsTDS(t *testing.T) {
	name := fmt.Sprintf("test_mig_00247_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	defer db.Close()

	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.UpTo(db, "migrations", 247))

	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-mb', 'Multi Bill', 't-mb')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO customers (id, name, phone, tenant_id)
		VALUES ('cust-mb', 'Multi Bill Co', '+919000000020', 't-mb')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO invoices
		(id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total,
		 payment_status, tenant_id, paid_amount, status)
		VALUES ('inv-mb', 'INV-MB', 'bk-mb', 'cust-mb', 1000, 0, 0, 1000, 'pending', 't-mb', 0, 'outstanding')`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO collection_payment_links
		(id, tenant_id, customer_id, link_code, total_minor, open_balance_minor)
		VALUES ('link-1', 't-mb', 'cust-mb', 'PL-1', 100000, 100000)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO collection_payment_links
		(id, tenant_id, customer_id, link_code)
		VALUES ('link-dup', 't-mb', 'cust-mb', 'PL-1')`)
	require.Error(t, err, "link code is unique per tenant")

	_, err = db.Exec(`INSERT INTO collection_payment_link_bills
		(id, tenant_id, link_id, invoice_id, amount_due_minor, position)
		VALUES ('bill-1', 't-mb', 'link-1', 'inv-mb', 100000, 0)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO collection_payment_link_bills
		(id, tenant_id, link_id, invoice_id, amount_due_minor, position)
		VALUES ('bill-dup', 't-mb', 'link-1', 'inv-mb', 100000, 1)`)
	require.Error(t, err, "one bill row per invoice per link")

	_, err = db.Exec(`INSERT INTO collection_payment_link_allocations
		(id, tenant_id, link_id, bill_id, invoice_id, amount_minor, tds_minor, cash_minor)
		VALUES ('alloc-1', 't-mb', 'link-1', 'bill-1', 'inv-mb', 50000, 5000, 45000)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO collection_payment_link_allocations
		(id, tenant_id, link_id, bill_id, invoice_id, amount_minor)
		VALUES ('alloc-zero', 't-mb', 'link-1', 'bill-1', 'inv-mb', 0)`)
	require.Error(t, err, "allocations must be positive")

	_, err = db.Exec(`INSERT INTO collection_tds_receivables
		(id, tenant_id, customer_id, link_id, section, amount_minor)
		VALUES ('tds-1', 't-mb', 'cust-mb', 'link-1', '194C', 5000)`)
	require.NoError(t, err)

	// 00103 tenant convention: an unknown tenant is rejected by the trigger.
	_, err = db.Exec(`INSERT INTO collection_payment_links
		(id, tenant_id, customer_id, link_code) VALUES ('link-bad', 'missing', 'cust-mb', 'PL-BAD')`)
	require.Error(t, err, "tenant trigger rejects an unknown tenant")

	require.NoError(t, goose.DownTo(db, "migrations", 246))

	_, err = db.Exec(`SELECT COUNT(*) FROM collection_payment_links`)
	require.Error(t, err, "expected payment links gone after rollback")
	_, err = db.Exec(`SELECT COUNT(*) FROM collection_tds_receivables`)
	require.Error(t, err, "expected TDS ledger gone after rollback")
}
