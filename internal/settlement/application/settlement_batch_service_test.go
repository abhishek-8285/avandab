package application_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/settlement/application"
	"transport-app/internal/settlement/domain"
	settleSQL "transport-app/internal/settlement/infrastructure/persistence/sql"
)

// setupBatchTestDB extends the payout rail fixture with the 00209 tables and
// the source tables batches pull from.
func setupBatchTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := setupSettlementTestDB(t)
	_, err := db.Exec(`ALTER TABLE payout_instructions ADD COLUMN settlement_batch_id TEXT`)
	require.NoError(t, err)
	for _, ddl := range []string{
		`CREATE TABLE settlement_batches (
			id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, batch_number TEXT NOT NULL,
			provider TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','submitted','processing','paid','partially_paid','failed','cancelled')),
			currency TEXT NOT NULL DEFAULT 'INR', total_minor INTEGER NOT NULL DEFAULT 0,
			line_count INTEGER NOT NULL DEFAULT 0 CHECK (line_count >= 0),
			created_by TEXT NOT NULL DEFAULT '', submitted_at DATETIME, settled_at DATETIME,
			created_at DATETIME NOT NULL DEFAULT (datetime('now')),
			updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
			UNIQUE (tenant_id, batch_number))`,
		`CREATE TABLE settlement_batch_lines (
			id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
			batch_id TEXT NOT NULL REFERENCES settlement_batches(id) ON DELETE CASCADE,
			payout_instruction_id TEXT REFERENCES payout_instructions(id) ON DELETE SET NULL,
			source_type TEXT NOT NULL DEFAULT 'payout_instruction' CHECK (source_type IN ('payout_instruction','invoice','expense','adjustment','other')),
			source_ref TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
			amount_minor INTEGER NOT NULL, currency TEXT NOT NULL DEFAULT 'INR',
			payout_mode TEXT NOT NULL DEFAULT 'IMPS', payout_vpa TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT (datetime('now')),
			UNIQUE (batch_id, source_ref))`,
		`CREATE TABLE driver_expenses (
			id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL DEFAULT '1', driver_id TEXT,
			trip_id TEXT, category TEXT NOT NULL DEFAULT 'advance', expense_type TEXT NOT NULL DEFAULT 'advance',
			amount REAL NOT NULL, status TEXT NOT NULL DEFAULT 'pending',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE driver_advance_requests (
			id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, driver_id TEXT NOT NULL, trip_id TEXT,
			amount REAL NOT NULL, reason TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending', requested_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			decided_by TEXT, decided_at DATETIME, settlement_id TEXT)`,
	} {
		_, err := db.Exec(ddl)
		require.NoError(t, err)
	}
	return db
}

// seedBatchSources seeds one settlement credit, one approved expense and one
// approved advance for drv-settle-1 plus the wallet balance that backs them.
func seedBatchSources(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`
		INSERT INTO driver_settlements (id, tenant_id, trip_id, driver_id, gross_fare, deductions, net_payout, status, created_at)
		VALUES ('stl-1', 'tenant-1', 'trip-1', 'drv-settle-1', 2000, 218, 1782, 'pending', datetime('now'));
		INSERT INTO driver_expenses (id, tenant_id, driver_id, category, amount, status, created_at)
		VALUES ('exp-1', 'tenant-1', 'drv-settle-1', 'fuel', 100, 'approved', datetime('now'));
		INSERT INTO driver_advance_requests (id, tenant_id, driver_id, amount, reason, status, requested_at)
		VALUES ('adv-1', 'tenant-1', 'drv-settle-1', 200, 'fuel advance', 'approved', datetime('now'));
		INSERT INTO driver_ledger_entries (id, tenant_id, driver_id, entry_type, amount, currency, reference_type, reference_id, balance_after, description)
		VALUES ('led-seed', 'tenant-1', 'drv-settle-1', 'TRIP_EARNING', 1782, 'INR', 'settlement', 'stl-1', 1782, 'seed balance');`)
	require.NoError(t, err)
}

func newBatchHarness(t *testing.T) (*sql.DB, domain.SettlementBatchRepository, *application.SettlementAppService) {
	t.Helper()
	db := setupBatchTestDB(t)
	seedBatchSources(t, db)
	seedEncryptedAccount(t, db, "acc-1", "Sunil Sharma", "112233445566", "HDFC0001234")
	payoutSvc := application.NewSettlementAppService(settleSQL.NewSQLSettlementRepository(db), "secret_key_123", 100.0)
	enableFakePayoutRail(t, payoutSvc)
	return db, settleSQL.NewSQLSettlementBatchRepository(db), payoutSvc
}

func newBatchTestHarness(t *testing.T) (*sql.DB, *application.SettlementBatchService) {
	t.Helper()
	db, repo, payoutSvc := newBatchHarness(t)
	return db, application.NewSettlementBatchService(repo, payoutSvc)
}

// rejectOnApproveRepo simulates a checker rejecting between this checker's
// read and its state write: the reject lands just before the approve CAS.
type rejectOnApproveRepo struct {
	domain.SettlementBatchRepository
	db *sql.DB
}

func (r *rejectOnApproveRepo) UpdateBatchState(ctx context.Context, tenantID, batchID string, expected, status domain.BatchStatus, submittedAt, settledAt *time.Time) error {
	if expected == domain.BatchPendingApproval && status == domain.BatchApproved {
		if _, err := r.db.Exec(
			`UPDATE settlement_batches SET status = 'cancelled', submitted_at = NULL WHERE id = ? AND tenant_id = ?`,
			batchID, tenantID); err != nil {
			return err
		}
	}
	return r.SettlementBatchRepository.UpdateBatchState(ctx, tenantID, batchID, expected, status, submittedAt, settledAt)
}

func batchPeriod() (time.Time, time.Time) {
	now := time.Now().UTC()
	return now.Add(-1 * time.Hour), now.Add(1 * time.Hour)
}

func TestSettlementBatch_PrepareSnapshotsSignedLinesAndTotals(t *testing.T) {
	db, svc := newBatchTestHarness(t)
	from, to := batchPeriod()

	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)
	require.NotNil(t, batch)

	assert.Equal(t, domain.BatchPendingApproval, batch.Status)
	assert.Equal(t, "drv-settle-1", batch.PayeeID)
	assert.Equal(t, 3, batch.LineCount)
	assert.Len(t, batch.Lines, 3)
	// 1782.00 credit - 100.00 expense - 200.00 advance, in paise.
	assert.Equal(t, int64(148200), batch.TotalMinor)

	byRef := map[string]domain.SettlementBatchLine{}
	for _, l := range batch.Lines {
		byRef[l.SourceRef] = l
	}
	assert.Equal(t, int64(178200), byRef["driver_settlement:stl-1"].AmountMinor)
	assert.Equal(t, int64(-10000), byRef["driver_expense:exp-1"].AmountMinor)
	assert.Equal(t, int64(-20000), byRef["driver_advance:adv-1"].AmountMinor)

	// Lines are snapshots: later source edits must not rewrite the batch.
	_, err = db.Exec(`UPDATE driver_settlements SET net_payout = 9999 WHERE id = 'stl-1'`)
	require.NoError(t, err)
	reloaded, err := svc.GetBatch(context.Background(), "tenant-1", batch.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(148200), reloaded.TotalMinor)
	reloadedByRef := map[string]domain.SettlementBatchLine{}
	for _, l := range reloaded.Lines {
		reloadedByRef[l.SourceRef] = l
	}
	assert.Equal(t, int64(178200), reloadedByRef["driver_settlement:stl-1"].AmountMinor, "snapshot line must not follow the source edit")

	// Prepare is idempotent on (payee, period).
	again, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)
	assert.Equal(t, batch.ID, again.ID)
}

func TestSettlementBatch_EmptyPeriodAndCrossTenant(t *testing.T) {
	_, svc := newBatchTestHarness(t)
	from, to := batchPeriod()

	_, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "no-such-payee", From: from, To: to})
	assert.ErrorIs(t, err, domain.ErrBatchEmpty)

	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)
	_, err = svc.GetBatch(context.Background(), "tenant-2", batch.ID)
	assert.ErrorIs(t, err, domain.ErrBatchNotFound, "another tenant must not see the batch")
}

func TestSettlementBatch_StateMachineGuards(t *testing.T) {
	// Domain transitions: the happy chain plus the forbidden shortcuts.
	chain := []domain.BatchStatus{
		domain.BatchDraft, domain.BatchPendingApproval, domain.BatchApproved,
		domain.BatchProcessing, domain.BatchPaid,
	}
	for i := 0; i < len(chain)-1; i++ {
		assert.NoError(t, chain[i].CanTransitionTo(chain[i+1]), "%s -> %s", chain[i], chain[i+1])
	}
	assert.ErrorIs(t, domain.BatchDraft.CanTransitionTo(domain.BatchApproved), domain.ErrBatchIllegalTransition)
	assert.ErrorIs(t, domain.BatchPendingApproval.CanTransitionTo(domain.BatchProcessing), domain.ErrBatchIllegalTransition)
	assert.ErrorIs(t, domain.BatchPaid.CanTransitionTo(domain.BatchProcessing), domain.ErrBatchIllegalTransition)
	assert.ErrorIs(t, domain.BatchApproved.CanTransitionTo(domain.BatchRejected), domain.ErrBatchIllegalTransition)

	// Service guards: cannot mark paid before processing, cannot approve a
	// rejected batch.
	_, svc := newBatchTestHarness(t)
	from, to := batchPeriod()
	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)

	_, err = svc.MarkPaid(context.Background(), "tenant-1", batch.ID)
	assert.ErrorIs(t, err, domain.ErrBatchIllegalTransition)

	rejected, err := svc.RejectBatch(context.Background(), "tenant-1", batch.ID, "u-checker", "wrong period")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchRejected, rejected.Status)

	_, err = svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	assert.ErrorIs(t, err, domain.ErrBatchIllegalTransition)
}

func TestSettlementBatch_MakerCheckerRejectsSelfApproval(t *testing.T) {
	_, svc := newBatchTestHarness(t)
	from, to := batchPeriod()
	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)

	_, err = svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-maker")
	assert.ErrorIs(t, err, domain.ErrBatchMakerChecker)
	_, err = svc.RejectBatch(context.Background(), "tenant-1", batch.ID, "u-maker", "")
	assert.ErrorIs(t, err, domain.ErrBatchMakerChecker)

	still, err := svc.GetBatch(context.Background(), "tenant-1", batch.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.BatchPendingApproval, still.Status, "failed maker-checker must not change state")
}

func TestSettlementBatch_ApprovePaysAndIsIdempotent(t *testing.T) {
	db, svc := newBatchTestHarness(t)
	from, to := batchPeriod()
	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)

	approved, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchProcessing, approved.Status)

	var payoutID, linkedBatch string
	require.NoError(t, db.QueryRow(`SELECT id, settlement_batch_id FROM payout_instructions WHERE idempotency_key = ?`, "sbat:"+batch.ID).Scan(&payoutID, &linkedBatch))
	assert.Equal(t, batch.ID, linkedBatch, "payout must be linked to the batch")

	// Retry after processing: same state, no second payout.
	again, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchProcessing, again.Status)

	// Resume path: force the persisted approval state and retry. The
	// deterministic idempotency key must converge on the same payout row.
	_, err = db.Exec(`UPDATE settlement_batches SET status = 'submitted', submitted_at = datetime('now') WHERE id = ?`, batch.ID)
	require.NoError(t, err)
	resumed, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchProcessing, resumed.Status)

	var payoutCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions WHERE settlement_batch_id = ?`, batch.ID).Scan(&payoutCount))
	assert.Equal(t, 1, payoutCount, "approval retries must not mint a second payout")

	paid, err := svc.MarkPaid(context.Background(), "tenant-1", batch.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.BatchPaid, paid.Status)
	assert.NotNil(t, paid.SettledAt)
}

// shiftSources moves the seeded source rows so another day-granular batch
// period can see them.
func shiftSources(t *testing.T, db *sql.DB, delta string) {
	t.Helper()
	for _, stmt := range []string{
		`UPDATE driver_settlements SET created_at = datetime('now', ?)`,
		`UPDATE driver_expenses SET created_at = datetime('now', ?)`,
		`UPDATE driver_advance_requests SET requested_at = datetime('now', ?)`,
	} {
		_, err := db.Exec(stmt, delta)
		require.NoError(t, err)
	}
}

// A reject that lands between the checker's read and write must win: the
// approve CAS loses and no payout is created for the cancelled batch.
func TestSettlementBatch_RacingRejectCannotBePaid(t *testing.T) {
	db, repo, payoutSvc := newBatchHarness(t)
	svc := application.NewSettlementBatchService(&rejectOnApproveRepo{SettlementBatchRepository: repo, db: db}, payoutSvc)
	from, to := batchPeriod()

	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)

	_, err = svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	assert.ErrorIs(t, err, domain.ErrBatchStateConflict, "approve must lose to the concurrent reject")

	var payouts int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions WHERE settlement_batch_id = ?`, batch.ID).Scan(&payouts))
	assert.Zero(t, payouts, "a cancelled batch must never be paid")
}

// A failed batch keeps its source rows locked (no second batch can pay them)
// and is retryable through ApproveBatch under the same idempotency key.
func TestSettlementBatch_FailedIsRetryableAndKeepsSourcesLocked(t *testing.T) {
	db, svc := newBatchTestHarness(t)
	from, to := batchPeriod()

	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)
	_, err = svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)

	// Simulate a payout-stage failure after the approval.
	_, err = db.Exec(`UPDATE settlement_batches SET status = 'failed' WHERE id = ?`, batch.ID)
	require.NoError(t, err)

	// The same sources must not be pullable into a second batch. Shift them
	// into a different day window: the batch number is date-granular, so the
	// original period would just return the failed batch.
	shiftSources(t, db, "-36 hours")
	otherFrom, otherTo := time.Now().UTC().Add(-48*time.Hour), time.Now().UTC().Add(-24*time.Hour)
	_, err = svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{
		PayeeID: "drv-settle-1", From: otherFrom, To: otherTo,
	})
	require.ErrorIs(t, err, domain.ErrBatchEmpty, "failed batch must keep its sources locked")

	// Retry converges on the existing payout instead of minting another.
	retried, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchProcessing, retried.Status)

	var payoutCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions WHERE settlement_batch_id = ?`, batch.ID).Scan(&payoutCount))
	assert.Equal(t, 1, payoutCount, "retry must reuse the idempotent payout")
}

// Resuming an approved batch is still a payout path: the maker can never be
// the approver, even when the batch is already past the approval gate.
func TestSettlementBatch_ResumeEnforcesMakerChecker(t *testing.T) {
	db, svc := newBatchTestHarness(t)
	from, to := batchPeriod()

	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)
	_, err = svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)

	// Force the approved (resume) state and retry as the maker.
	_, err = db.Exec(`UPDATE settlement_batches SET status = 'submitted', submitted_at = datetime('now') WHERE id = ?`, batch.ID)
	require.NoError(t, err)
	_, err = svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-maker")
	assert.ErrorIs(t, err, domain.ErrBatchMakerChecker, "resume must not bypass maker-checker")
}

// Rejecting a failed batch is the explicit reconciliation path: it releases
// the source rows so they can be re-batched.
func TestSettlementBatch_RejectFailedReleasesSources(t *testing.T) {
	db, svc := newBatchTestHarness(t)
	from, to := batchPeriod()

	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE settlement_batches SET status = 'failed' WHERE id = ?`, batch.ID)
	require.NoError(t, err)

	rejected, err := svc.RejectBatch(context.Background(), "tenant-1", batch.ID, "u-checker", "reconciled manually")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchRejected, rejected.Status)

	shiftSources(t, db, "-36 hours")
	next, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{
		PayeeID: "drv-settle-1", From: time.Now().UTC().Add(-48 * time.Hour), To: time.Now().UTC().Add(-24 * time.Hour),
	})
	require.NoError(t, err)
	assert.NotEqual(t, batch.ID, next.ID)
}

// A failed batch whose payout was dispatched must not be rejected: rejecting
// releases its sources, and the money may already have moved.
func TestSettlementBatch_RejectFailedWithPayoutIsBlocked(t *testing.T) {
	db, svc := newBatchTestHarness(t)
	from, to := batchPeriod()

	batch, err := svc.PrepareBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBatchRequest{PayeeID: "drv-settle-1", From: from, To: to})
	require.NoError(t, err)
	_, err = svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE settlement_batches SET status = 'failed' WHERE id = ?`, batch.ID)
	require.NoError(t, err)

	_, err = svc.RejectBatch(context.Background(), "tenant-1", batch.ID, "u-checker", "give up")
	assert.ErrorIs(t, err, domain.ErrBatchPayoutExists)

	still, err := svc.GetBatch(context.Background(), "tenant-1", batch.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.BatchFailed, still.Status)
}
