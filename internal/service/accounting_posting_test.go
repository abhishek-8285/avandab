package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
