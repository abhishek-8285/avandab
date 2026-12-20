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

func newBatchTestHarness(t *testing.T) (*sql.DB, *application.SettlementBatchService) {
	t.Helper()
	db := setupBatchTestDB(t)
	seedBatchSources(t, db)
	seedEncryptedAccount(t, db, "acc-1", "Sunil Sharma", "112233445566", "HDFC0001234")
	payoutSvc := application.NewSettlementAppService(settleSQL.NewSQLSettlementRepository(db), "secret_key_123", 100.0)
	enableFakePayoutRail(t, payoutSvc)
	return db, application.NewSettlementBatchService(settleSQL.NewSQLSettlementBatchRepository(db), payoutSvc)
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
