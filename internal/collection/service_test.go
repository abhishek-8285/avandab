package collection_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/collection"
	"transport-app/internal/shared"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_collection_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'),
		('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return db
}

func seedInvoice(t *testing.T, db *sql.DB, tenant, invID, customerID, number string, total, paid float64, due string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO customers (id, name, phone, email, tenant_id)
		VALUES (?, ?, '+919000000001', ?, ?)`,
		customerID, "Customer "+customerID, customerID+"@example.test", tenant)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO invoices
		(id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total,
		 payment_status, tenant_id, paid_amount, due_date, status)
		VALUES (?, ?, ?, ?, ?, 0, 0, ?, 'pending', ?, ?, ?, 'outstanding')`,
		invID, number, "bk-"+invID, customerID, total, total, tenant, paid, due)
	require.NoError(t, err)
}

func tenantCtx(tenant string) context.Context {
	return shared.ContextWithTenantID(context.Background(), shared.TenantID(tenant))
}

func TestSweep_IsIdempotentAndTenantScoped(t *testing.T) {
	db := openTestDB(t)
	svc := collection.NewService(db)
	ctxA := tenantCtx("tenant-a")

	seedInvoice(t, db, "tenant-a", "inv-a", "cust-a", "INV-A", 1200, 0, "2020-01-01 00:00:00")
	seedInvoice(t, db, "tenant-b", "inv-b", "cust-b", "INV-B", 800, 0, "2020-01-01 00:00:00")

	r1, err := svc.Sweep(ctxA, "u-admin")
	require.NoError(t, err)
	assert.Equal(t, 1, r1.Scanned, "only tenant A's invoice is in scope")
	assert.Equal(t, 1, r1.Opened)
	assert.Equal(t, 1, r1.Messaged)
	assert.Equal(t, 1, r1.Escalated, "40+ days overdue opens escalated")

	r2, err := svc.Sweep(ctxA, "u-admin")
	require.NoError(t, err)
	assert.Zero(t, r2.Opened, "second sweep must not duplicate the case")
	assert.Zero(t, r2.Messaged, "second sweep must not re-send a message")
	assert.Zero(t, r2.Escalated)

	var casesA, casesB, msgsA, outboxA int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM collection_cases WHERE tenant_id = 'tenant-a'`).Scan(&casesA))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM collection_cases WHERE tenant_id = 'tenant-b'`).Scan(&casesB))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM collection_messages WHERE tenant_id = 'tenant-a'`).Scan(&msgsA))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM comm_outbox WHERE tenant_id = 'tenant-a'`).Scan(&outboxA))
	assert.Equal(t, 1, casesA)
	assert.Zero(t, casesB, "tenant B is untouched by tenant A's sweep")
	assert.Equal(t, 1, msgsA)
	assert.Equal(t, 1, outboxA, "one email queued through comm_outbox, not re-queued")

	cases, err := svc.ListCases(ctxA, collection.CaseFilter{})
	require.NoError(t, err)
	require.Len(t, cases, 1)
	assert.Equal(t, "INV-A", cases[0].InvoiceNumber)

	_, err = svc.Sweep(tenantCtx("tenant-b"), "u-admin")
	require.NoError(t, err)
	var caseB string
	require.NoError(t, db.QueryRow(`SELECT id FROM collection_cases WHERE tenant_id = 'tenant-b'`).Scan(&caseB))
	_, err = svc.GetCase(ctxA, caseB)
	require.ErrorIs(t, err, collection.ErrCaseNotFound, "tenant A must not read tenant B's case")

	_, err = svc.Sweep(context.Background(), "")
	require.ErrorIs(t, err, collection.ErrTenantRequired)
}

func TestRecordPromise_EscalatesOnlyAfterPromiseDue(t *testing.T) {
	db := openTestDB(t)
	svc := collection.NewService(db)
	ctx := tenantCtx("tenant-a")
	seedInvoice(t, db, "tenant-a", "inv-a", "cust-a", "INV-A", 1200, 0, "2020-01-01 00:00:00")
	_, err := svc.Sweep(ctx, "u-admin")
	require.NoError(t, err)

	cases, err := svc.ListCases(ctx, collection.CaseFilter{})
	require.NoError(t, err)
	require.Len(t, cases, 1)
	caseID := cases[0].ID

	due := time.Now().Add(48 * time.Hour)
	out, err := svc.RecordPromise(ctx, caseID, 50000, due, "caller promised", "u-1")
	require.NoError(t, err)
	assert.Equal(t, "promise_to_pay", out.Outcome)
	assert.Greater(t, out.Reward, 0.0)
	assert.Equal(t, int64(50000), out.AmountMinor)

	detail, err := svc.GetCase(ctx, caseID)
	require.NoError(t, err)
	assert.Equal(t, "promised", detail.Case.Status)
	require.NotNil(t, detail.Case.PromisedMinor)
	assert.Equal(t, int64(50000), *detail.Case.PromisedMinor)

	// A live promise holds the case even though the invoice is 30+ days old.
	res, err := svc.Sweep(ctx, "u-admin")
	require.NoError(t, err)
	assert.Zero(t, res.Escalated)
	detail, err = svc.GetCase(ctx, caseID)
	require.NoError(t, err)
	assert.Equal(t, "promised", detail.Case.Status)

	// Expired promise escalates on the next sweep.
	_, err = db.Exec(`UPDATE collection_cases SET promise_due_at = '2020-01-01 00:00:00' WHERE id = ?`, caseID)
	require.NoError(t, err)
	res, err = svc.Sweep(ctx, "u-admin")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Escalated)
	detail, err = svc.GetCase(ctx, caseID)
	require.NoError(t, err)
	assert.Equal(t, "escalated", detail.Case.Status)

	_, err = svc.RecordPromise(ctx, caseID, 0, due, "", "")
	require.ErrorIs(t, err, collection.ErrInvalidPromise)
	_, err = svc.RecordPromise(ctx, caseID, 100, time.Now().Add(-time.Hour), "", "")
	require.ErrorIs(t, err, collection.ErrInvalidPromise)

	_, err = svc.RecordPromise(tenantCtx("tenant-b"), caseID, 100, due, "", "")
	require.ErrorIs(t, err, collection.ErrCaseNotFound, "promise write is tenant-scoped")
}

func TestRecordOutcome_TerminalClosesCaseAndCarriesReward(t *testing.T) {
	db := openTestDB(t)
	svc := collection.NewService(db)
	ctx := tenantCtx("tenant-a")
	seedInvoice(t, db, "tenant-a", "inv-a", "cust-a", "INV-A", 1200, 0, "2020-01-01 00:00:00")
	_, err := svc.Sweep(ctx, "u-admin")
	require.NoError(t, err)
	cases, err := svc.ListCases(ctx, collection.CaseFilter{})
	require.NoError(t, err)
	require.Len(t, cases, 1)
	caseID := cases[0].ID

	partial, err := svc.RecordOutcome(ctx, caseID, "partial_payment", 10000, "part paid", "u-1")
	require.NoError(t, err)
	assert.Equal(t, 0.6, partial.Reward)
	assert.Equal(t, "100.00", partial.AmountINR)
	detail, err := svc.GetCase(ctx, caseID)
	require.NoError(t, err)
	assert.Equal(t, "open", detail.Case.Status, "partial payment keeps the case alive")
	require.Len(t, detail.Outcomes, 1)

	paid, err := svc.RecordOutcome(ctx, caseID, "paid", 120000, "settled", "u-1")
	require.NoError(t, err)
	assert.Equal(t, 1.0, paid.Reward)
	var status string
	var closedAt sql.NullString
	require.NoError(t, db.QueryRow(`SELECT status, closed_at FROM collection_cases WHERE id = ?`, caseID).Scan(&status, &closedAt))
	assert.Equal(t, "resolved", status)
	assert.True(t, closedAt.Valid, "terminal outcome stamps closed_at")

	_, err = svc.RecordOutcome(ctx, caseID, "closed", 0, "", "")
	require.ErrorIs(t, err, collection.ErrCaseClosed)
	_, err = svc.RecordOutcome(ctx, caseID, "bogus", 0, "", "")
	require.ErrorIs(t, err, collection.ErrInvalidOutcome)
	_, err = svc.RecordOutcome(tenantCtx("tenant-b"), caseID, "closed", 0, "", "")
	require.ErrorIs(t, err, collection.ErrCaseNotFound)
}

// A terminal decision that lands between the status read and the write must
// not be overwritten by a stale outcome update.
func TestRecordOutcome_DoesNotOverwriteConcurrentTerminal(t *testing.T) {
	db := openTestDB(t)
	svc := collection.NewService(db)
	ctx := tenantCtx("tenant-a")
	seedInvoice(t, db, "tenant-a", "inv-a", "cust-a", "INV-A", 1200, 0, "2020-01-01 00:00:00")
	_, err := svc.Sweep(ctx, "u-admin")
	require.NoError(t, err)

	var caseID, before string
	require.NoError(t, db.QueryRow(`SELECT id, status FROM collection_cases WHERE tenant_id = 'tenant-a'`).Scan(&caseID, &before))

	// The concurrent decision commits right after the service's SELECT: the
	// insert of our outcome triggers the close before our case UPDATE.
	_, err = db.Exec(`CREATE TRIGGER race_close_case AFTER INSERT ON collection_outcomes
		BEGIN
			UPDATE collection_cases SET status = 'closed' WHERE id = NEW.case_id;
		END`)
	require.NoError(t, err)

	_, err = svc.RecordOutcome(ctx, caseID, "partial_payment", 1000, "part paid", "u-1")
	require.ErrorIs(t, err, collection.ErrCaseClosed)

	var after string
	require.NoError(t, db.QueryRow(`SELECT status FROM collection_cases WHERE id = ?`, caseID).Scan(&after))
	assert.Equal(t, before, after, "a terminal transition must never be overwritten")

	var outcomes int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM collection_outcomes WHERE case_id = ?`, caseID).Scan(&outcomes))
	assert.Zero(t, outcomes, "the rejected outcome is rolled back with the failed update")
}
