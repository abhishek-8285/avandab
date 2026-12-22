package accounting_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/accounting"
)

// closedPeriod makes every posting for date fail with ErrPeriodClosed until
// the test reopens it - the real-world "books must not silently drop money"
// failure the outbox exists for.
func closedPeriod(t *testing.T, db *sql.DB, tenant, date string) string {
	t.Helper()
	d, err := time.Parse("2006-01-02", date)
	require.NoError(t, err)
	key := d.Format("2006-01")
	start := time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	end := time.Date(d.Year(), d.Month()+1, 0, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
	id := "per-closed-" + tenant + "-" + key
	_, err = db.Exec(`INSERT INTO accounting_periods
		(id, tenant_id, period_key, start_date, end_date, status)
		VALUES (?, ?, ?, ?, ?, 'closed')`, id, tenant, key, start, end)
	require.NoError(t, err)
	return id
}

func outboxRow(t *testing.T, db *sql.DB) (status string, attempts int, next time.Time, lastError sql.NullString) {
	t.Helper()
	require.NoError(t, db.QueryRow(
		`SELECT status, attempts, next_attempt_at, last_error FROM ledger_posting_outbox`).
		Scan(&status, &attempts, &next, &lastError))
	return
}

// Enqueue is safe to call repeatedly: one live row per source document, and a
// terminal row releases the source for a later retry.
func TestPostingOutbox_EnqueueIdempotent(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	ev := accounting.PostingEvent{ID: "pay-1", Date: "2026-08-02", AmountMinor: 500}

	require.NoError(t, svc.EnqueuePostingEvent(ctx, "t1", "payments", ev))
	require.NoError(t, svc.EnqueuePostingEvent(ctx, "t1", "payments", ev))

	var live int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM ledger_posting_outbox WHERE status IN ('pending','processing')`).Scan(&live))
	assert.Equal(t, 1, live)

	// Same source id in another tenant is a different document.
	require.NoError(t, svc.EnqueuePostingEvent(ctx, "t2", "payments", ev))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM ledger_posting_outbox`).Scan(&live))
	assert.Equal(t, 2, live)

	// Once terminal, the source may be enqueued again (manual repair).
	_, err := db.Exec(`UPDATE ledger_posting_outbox SET status = 'done' WHERE tenant_id = 't1'`)
	require.NoError(t, err)
	require.NoError(t, svc.EnqueuePostingEvent(ctx, "t1", "payments", ev))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM ledger_posting_outbox`).Scan(&live))
	assert.Equal(t, 3, live)
}

// A failed posting is retried with exponential backoff and dead-lettered after
// max attempts, firing the alert hook exactly once.
func TestPostingOutbox_BackoffAndMaxAttempts(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	perID := closedPeriod(t, db, "t1", "2026-08-02")

	var hookCalls int
	svc.SetPostingFailureHook(func(_ context.Context, tenantID, sourceTable, sourceID string, postErr error) {
		hookCalls++
		assert.Equal(t, "t1", tenantID)
		assert.Equal(t, "payments", sourceTable)
		assert.Equal(t, "pay-x", sourceID)
		assert.Error(t, postErr)
	})

	require.NoError(t, svc.EnqueuePostingEvent(ctx, "t1", "payments",
		accounting.PostingEvent{ID: "pay-x", Date: "2026-08-02", AmountMinor: 900}))

	var prev time.Time
	for i := 1; i <= accounting.DefaultPostingMaxAttempts; i++ {
		n, err := svc.ProcessDue(context.Background(), 10)
		require.NoError(t, err)
		require.Equal(t, 1, n, "attempt %d", i)

		status, attempts, next, lastErr := outboxRow(t, db)
		require.Equal(t, i, attempts)
		require.True(t, lastErr.Valid)
		require.Contains(t, lastErr.String, "period is closed")
		if i < accounting.DefaultPostingMaxAttempts {
			require.Equal(t, accounting.PostingPending, status)
			require.True(t, next.After(time.Now()), "row must wait for its backoff")
			if !prev.IsZero() {
				require.True(t, next.After(prev), "backoff must grow: %s !> %s", next, prev)
			}
			prev = next
			_, err := db.Exec(`UPDATE ledger_posting_outbox SET next_attempt_at = ?`,
				time.Now().UTC().Add(-time.Second))
			require.NoError(t, err)
		} else {
			require.Equal(t, accounting.PostingFailed, status)
		}
	}

	assert.Equal(t, 1, hookCalls, "alert only after the final attempt")
	var vouchers int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM journal_vouchers`).Scan(&vouchers))
	assert.Zero(t, vouchers, "a closed period never posts")

	// A dead row is not retried; reopening the period does not resurrect it.
	_, err := db.Exec(`UPDATE accounting_periods SET status = 'open' WHERE id = ?`, perID)
	require.NoError(t, err)
	n, err := svc.ProcessDue(context.Background(), 10)
	require.NoError(t, err)
	assert.Zero(t, n)
}

// A live 'processing' claim is never stolen; a stale one (crashed worker) is
// reaped and the posting completes later.
func TestPostingOutbox_ClaimAndStaleReap(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	require.NoError(t, svc.EnqueuePostingEvent(ctx, "t1", "payments",
		accounting.PostingEvent{ID: "pay-live", Date: "2026-08-02", AmountMinor: 700}))

	// Another worker is mid-post: a fresh claim must be left alone.
	_, err := db.Exec(`UPDATE ledger_posting_outbox
		SET status = 'processing', claimed_at = ?`, time.Now().UTC())
	require.NoError(t, err)
	n, err := svc.ProcessDue(context.Background(), 10)
	require.NoError(t, err)
	assert.Zero(t, n, "fresh claim is not double-processed")
	var vouchers int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM journal_vouchers`).Scan(&vouchers))
	assert.Zero(t, vouchers)

	// The claim is stale (worker died): reap, re-post, mark done.
	_, err = db.Exec(`UPDATE ledger_posting_outbox SET claimed_at = ?`,
		time.Now().UTC().Add(-time.Hour))
	require.NoError(t, err)
	n, err = svc.ProcessDue(context.Background(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	status, _, _, _ := outboxRow(t, db)
	assert.Equal(t, accounting.PostingDone, status)
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM journal_vouchers WHERE source_table = 'payments' AND source_id = 'pay-live'`).
		Scan(&vouchers))
	assert.Equal(t, 1, vouchers)
}

// Tenant context scopes the drain; each tenant's posting lands in its own books.
func TestPostingOutbox_TenantIsolation(t *testing.T) {
	db, svc := newTestService(t)

	require.NoError(t, svc.EnqueuePostingEvent(tenantCtx("t1"), "t1", "payments",
		accounting.PostingEvent{ID: "pay-shared", Date: "2026-08-02", AmountMinor: 100}))
	require.NoError(t, svc.EnqueuePostingEvent(tenantCtx("t2"), "t2", "payments",
		accounting.PostingEvent{ID: "pay-shared", Date: "2026-08-02", AmountMinor: 200}))

	// A tenant-scoped drain (manual trigger) touches only that tenant.
	n, err := svc.ProcessDue(tenantCtx("t1"), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	var pending int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM ledger_posting_outbox WHERE tenant_id = 't2' AND status = 'pending'`).Scan(&pending))
	assert.Equal(t, 1, pending, "t2 stays queued")

	// Global drain (worker) picks up the other tenant.
	n, err = svc.ProcessDue(context.Background(), 10)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	for tenant, want := range map[string]int64{"t1": 100, "t2": 200} {
		var got int64
		require.NoError(t, db.QueryRow(
			`SELECT COALESCE(SUM(amount_minor), 0) FROM money_ledger
			 WHERE tenant_id = ? AND voucher_id IS NOT NULL AND direction = 'debit'`, tenant).Scan(&got))
		assert.Equal(t, want, got, tenant)
	}
}
