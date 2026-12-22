package collection_test

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/collection"
)

func seedMultiBill(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO customers (id, name, phone, email, tenant_id)
		VALUES ('cust-mb', 'Multi Bill Co', '+919000000010', 'mb@example.test', 'tenant-a')`)
	require.NoError(t, err)
	for _, row := range []struct {
		id, number string
		total      float64
		due        string
	}{
		{"inv-mb-a", "INV-MB-A", 1000, "2026-01-01 00:00:00"},
		{"inv-mb-b", "INV-MB-B", 500, "2026-02-01 00:00:00"},
	} {
		_, err = db.Exec(`INSERT INTO invoices
			(id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total,
			 payment_status, tenant_id, paid_amount, due_date, status)
			VALUES (?, ?, ?, 'cust-mb', ?, 0, 0, ?, 'pending', 'tenant-a', 0, ?, 'outstanding')`,
			row.id, row.number, "bk-"+row.id, row.total, row.total, row.due)
		require.NoError(t, err)
	}
}

func newMultiBillLink(t *testing.T, svc *collection.Service) *collection.PaymentLink {
	t.Helper()
	link, err := svc.CreatePaymentLink(tenantCtx("tenant-a"), collection.CreatePaymentLinkInput{
		CustomerID: "cust-mb",
		InvoiceIDs: []string{"inv-mb-a", "inv-mb-b"},
		CreatedBy:  "u-acct",
	})
	require.NoError(t, err)
	return link
}

// TestMultiBillFIFOAllocationWithTDS pins the allocation math: FIFO by due
// date, TDS netted out of the tendered amount, invoice settlement by gross and
// one TDS receivable ledger entry.
func TestMultiBillFIFOAllocationWithTDS(t *testing.T) {
	db := openTestDB(t)
	seedMultiBill(t, db)
	svc := collection.NewService(db)
	ctx := tenantCtx("tenant-a")

	link := newMultiBillLink(t, svc)
	require.Len(t, link.Bills, 2)
	assert.Equal(t, int64(150000), link.TotalMinor)
	assert.Equal(t, int64(150000), link.OpenBalanceMinor)
	assert.Equal(t, "inv-mb-a", link.Bills[0].InvoiceID, "FIFO order is due-date order")

	paid, err := svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID:      link.ID,
		AmountMinor: 120000, // gross tendered
		TDSMinor:    10000,  // customer deduction, net cash 110000
		Method:      "upi",
		Reference:   "UTR-MB-1",
		TDSSection:  "194C",
		RecordedBy:  "u-acct",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(110000), paid.PaidMinor, "cash received is gross minus TDS")
	assert.Equal(t, int64(10000), paid.TDSMinor)
	assert.Equal(t, int64(30000), paid.OpenBalanceMinor)
	assert.Equal(t, "partially_paid", paid.Status)
	require.Len(t, paid.Allocations, 2)
	assert.Equal(t, int64(100000), paid.Allocations[0].AmountMinor)
	assert.Equal(t, int64(10000), paid.Allocations[0].TDSMinor)
	assert.Equal(t, int64(90000), paid.Allocations[0].CashMinor)
	assert.Equal(t, int64(20000), paid.Allocations[1].AmountMinor)
	assert.Equal(t, int64(0), paid.Allocations[1].TDSMinor)
	require.Len(t, paid.TDSReceivables, 1)
	assert.Equal(t, int64(10000), paid.TDSReceivables[0].AmountMinor)
	assert.Equal(t, "194C", paid.TDSReceivables[0].Section)
	assert.Equal(t, "receivable", paid.TDSReceivables[0].Status)

	var invAPaid, invBPaid float64
	var invAStatus, invBStatus string
	require.NoError(t, db.QueryRow(`SELECT paid_amount, payment_status FROM invoices WHERE id='inv-mb-a'`).Scan(&invAPaid, &invAStatus))
	require.NoError(t, db.QueryRow(`SELECT paid_amount, payment_status FROM invoices WHERE id='inv-mb-b'`).Scan(&invBPaid, &invBStatus))
	assert.InDelta(t, 1000.0, invAPaid, 1e-9)
	assert.Equal(t, "paid", invAStatus)
	assert.InDelta(t, 200.0, invBPaid, 1e-9)
	assert.Equal(t, "partially_paid", invBStatus)

	var paymentRows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payments WHERE tenant_id='tenant-a'`).Scan(&paymentRows))
	assert.Equal(t, 2, paymentRows, "one cash payment row per bill slice")

	// TDS cannot exceed the tendered amount.
	_, err = svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 1000, TDSMinor: 1000,
	})
	require.ErrorIs(t, err, collection.ErrInvalidAllocation)
}

// TestMultiBillManualAllocation proves a caller can target a bill explicitly
// and that bad manual splits are rejected.
func TestMultiBillManualAllocation(t *testing.T) {
	db := openTestDB(t)
	seedMultiBill(t, db)
	svc := collection.NewService(db)
	ctx := tenantCtx("tenant-a")
	link := newMultiBillLink(t, svc)

	paid, err := svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID:      link.ID,
		AmountMinor: 50000,
		Mode:        "manual",
		ManualAllocations: []collection.ManualAllocation{
			{BillID: link.Bills[1].ID, AmountMinor: 50000},
		},
		Method: "cash",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(50000), paid.Bills[1].AllocatedMinor, "manual mode paid the second bill first")
	assert.Equal(t, int64(0), paid.Bills[0].AllocatedMinor)
	assert.Equal(t, int64(100000), paid.OpenBalanceMinor)

	_, err = svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 50000, Mode: "manual",
		ManualAllocations: []collection.ManualAllocation{{BillID: link.Bills[0].ID, AmountMinor: 40000}},
	})
	require.ErrorIs(t, err, collection.ErrInvalidAllocation, "manual split must sum to the payment")

	_, err = svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 120000, Mode: "manual",
		ManualAllocations: []collection.ManualAllocation{{BillID: link.Bills[0].ID, AmountMinor: 120000}},
	})
	require.ErrorIs(t, err, collection.ErrAmountExceedsBalance, "cannot allocate past the bill's open amount")
}

// TestMultiBillPartialPaymentAndOverpayGuard proves the open balance carries
// across payments and overpayment is refused.
func TestMultiBillPartialPaymentAndOverpayGuard(t *testing.T) {
	db := openTestDB(t)
	seedMultiBill(t, db)
	svc := collection.NewService(db)
	ctx := tenantCtx("tenant-a")
	link := newMultiBillLink(t, svc)

	first, err := svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 50000, Method: "cash",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(100000), first.OpenBalanceMinor)
	assert.Equal(t, "partially_paid", first.Status)

	_, err = svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 200000, Method: "cash",
	})
	require.ErrorIs(t, err, collection.ErrAmountExceedsBalance)

	final, err := svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 100000, Method: "cash",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(0), final.OpenBalanceMinor)
	assert.Equal(t, "paid", final.Status)

	_, err = svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 100, Method: "cash",
	})
	require.ErrorIs(t, err, collection.ErrLinkClosed)
}

// TestMultiBillDisputeAndRejection records the customer reason, blocks
// payments while disputed and records the admin rejection reason on reopen.
func TestMultiBillDisputeAndRejection(t *testing.T) {
	db := openTestDB(t)
	seedMultiBill(t, db)
	svc := collection.NewService(db)
	ctx := tenantCtx("tenant-a")
	link := newMultiBillLink(t, svc)

	disputed, err := svc.DisputePaymentLink(ctx, link.ID, "Invoice amount is wrong")
	require.NoError(t, err)
	assert.Equal(t, "disputed", disputed.Status)
	assert.Equal(t, "Invoice amount is wrong", disputed.DisputeReason)

	_, err = svc.ApplyLinkPayment(ctx, collection.ApplyLinkPaymentInput{
		LinkID: link.ID, AmountMinor: 1000, Method: "cash",
	})
	require.ErrorIs(t, err, collection.ErrLinkClosed)

	reopened, err := svc.RejectDispute(ctx, link.ID, "Contract and POD match the billed amount")
	require.NoError(t, err)
	assert.Equal(t, "open", reopened.Status)
	assert.Equal(t, "Contract and POD match the billed amount", reopened.RejectionReason)

	_, err = svc.DisputePaymentLink(ctx, link.ID, "  ")
	require.ErrorIs(t, err, collection.ErrReasonRequired)
}

// TestMultiBillTenantIsolation proves ids are never an authorization
// boundary: foreign links are not found and foreign invoices cannot be linked.
func TestMultiBillTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	seedMultiBill(t, db)
	svc := collection.NewService(db)
	link := newMultiBillLink(t, svc)

	_, err := svc.GetPaymentLink(tenantCtx("tenant-b"), link.ID)
	require.ErrorIs(t, err, collection.ErrLinkNotFound)

	_, err = svc.CreatePaymentLink(tenantCtx("tenant-b"), collection.CreatePaymentLinkInput{
		CustomerID: "cust-mb",
		InvoiceIDs: []string{"inv-mb-a"},
	})
	require.ErrorIs(t, err, collection.ErrCustomerNotFound, "customer lookup is tenant-scoped")

	otherInvoices, err := svc.ListUnpaidInvoices(tenantCtx("tenant-b"), "cust-mb")
	require.NoError(t, err)
	assert.Empty(t, otherInvoices)

	ownInvoices, err := svc.ListUnpaidInvoices(tenantCtx("tenant-a"), "cust-mb")
	require.NoError(t, err)
	assert.Len(t, ownInvoices, 2)
}
