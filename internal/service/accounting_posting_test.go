package service_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/accounting"
	"transport-app/internal/domain"
	"transport-app/internal/shared"
)

// RecordPayment must also post the double-entry voucher (00224) at its single
// integration point - and a books failure must never fail the payment.
func TestPaymentService_RecordPayment_PostsAccountingVoucher(t *testing.T) {
	dbConn, svcs := openMigratedDB(t)
	ctx := shared.ContextWithTenantID(context.Background(), shared.TenantID("tenant-1"))

	_, err := dbConn.Exec(
		`INSERT INTO customers (id, name, phone) VALUES ('cus-bs-1', 'Books Customer', '+919999999998')`)
	require.NoError(t, err)
	_, err = dbConn.Exec(
		`INSERT INTO invoices (id, invoice_number, booking_id, customer_id, subtotal, total, tenant_id)
		 VALUES ('inv-bs-1', 'INV-BS-1', 'bk-bs-1', 'cus-bs-1', 500.0, 500.0, 'tenant-1')`)
	require.NoError(t, err)

	paid, err := svcs.Payments.RecordPayment(ctx, domain.InvoiceID("inv-bs-1"),
		125.50, domain.PaymentMethodCash, "ref-bs", "books", "")
	require.NoError(t, err)

	var (
		voucherType, sourceTable, sourceID, status string
	)
	require.NoError(t, dbConn.QueryRow(
		`SELECT voucher_type, source_table, source_id, status FROM journal_vouchers
		 WHERE tenant_id = 'tenant-1' AND source_table = 'payments' AND source_id = $1`,
		string(paid.ID)).Scan(&voucherType, &sourceTable, &sourceID, &status))
	assert.Equal(t, "receipt", voucherType)
	assert.Equal(t, "posted", status)

	// Two balanced legs linked to the voucher.
	var debit, credit int64
	require.NoError(t, dbConn.QueryRow(
		`SELECT COALESCE(SUM(CASE WHEN direction='debit' THEN amount_minor END), 0),
		        COALESCE(SUM(CASE WHEN direction='credit' THEN amount_minor END), 0)
		 FROM money_ledger WHERE voucher_id IS NOT NULL`).Scan(&debit, &credit))
	assert.Equal(t, int64(12550), debit)
	assert.Equal(t, int64(12550), credit)
}

// A failed double-entry post must not vanish into a warn log: the payment
// stands, the posting is queued, and the worker posts it once the books accept
// it again (closed period reopened).
func TestPaymentService_RecordPayment_QueuesFailedPosting(t *testing.T) {
	dbConn, svcs := openMigratedDB(t)
	ctx := shared.ContextWithTenantID(context.Background(), shared.TenantID("tenant-1"))

	_, err := dbConn.Exec(
		`INSERT INTO customers (id, name, phone) VALUES ('cus-q-1', 'Queue Customer', '+919999999997')`)
	require.NoError(t, err)
	_, err = dbConn.Exec(
		`INSERT INTO invoices (id, invoice_number, booking_id, customer_id, subtotal, total, tenant_id)
		 VALUES ('inv-q-1', 'INV-Q-1', 'bk-q-1', 'cus-q-1', 500.0, 500.0, 'tenant-1')`)
	require.NoError(t, err)

	// A closed period covering today blocks the voucher post.
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	end := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	_, err = dbConn.Exec(`INSERT INTO accounting_periods
		(id, tenant_id, period_key, start_date, end_date, status)
		VALUES ('per-q-1', 'tenant-1', ?, ?, ?, 'closed')`, now.Format("2006-01"), start, end)
	require.NoError(t, err)

	paid, err := svcs.Payments.RecordPayment(ctx, domain.InvoiceID("inv-q-1"),
		50.0, domain.PaymentMethodCash, "ref-q", "queue me", "")
	require.NoError(t, err, "a books failure never fails the payment")

	var status, sourceTable, sourceID string
	require.NoError(t, dbConn.QueryRow(
		`SELECT status, source_table, source_id FROM ledger_posting_outbox WHERE tenant_id = 'tenant-1'`).
		Scan(&status, &sourceTable, &sourceID))
	assert.Equal(t, accounting.PostingPending, status)
	assert.Equal(t, "payments", sourceTable)
	assert.Equal(t, string(paid.ID), sourceID)

	// Books accept postings again: the worker drains the queue and posts.
	_, err = dbConn.Exec(`UPDATE accounting_periods SET status = 'open' WHERE id = 'per-q-1'`)
	require.NoError(t, err)
	_, err = dbConn.Exec(`UPDATE ledger_posting_outbox SET next_attempt_at = ?`,
		time.Now().UTC().Add(-time.Minute))
	require.NoError(t, err)

	books := accounting.NewService(dbConn, slog.New(slog.NewTextHandler(io.Discard, nil)))
	n, err := books.ProcessDue(context.Background(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	var vouchers int
	require.NoError(t, dbConn.QueryRow(
		`SELECT COUNT(*) FROM journal_vouchers WHERE source_table = 'payments' AND source_id = ?`,
		string(paid.ID)).Scan(&vouchers))
	assert.Equal(t, 1, vouchers)
	var done string
	require.NoError(t, dbConn.QueryRow(`SELECT status FROM ledger_posting_outbox`).Scan(&done))
	assert.Equal(t, accounting.PostingDone, done)
}
