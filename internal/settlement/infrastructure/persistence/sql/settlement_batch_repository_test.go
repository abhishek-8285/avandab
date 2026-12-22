package sql

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/settlement/domain"
)

func newBatchRepo(t *testing.T) (*SQLSettlementBatchRepository, context.Context) {
	t.Helper()
	db := setupSettlementSQLDB(t)
	return NewSQLSettlementBatchRepository(db), context.Background()
}

func mustCreateBatch(t *testing.T, repo *SQLSettlementBatchRepository, ctx context.Context, b *domain.SettlementBatch) {
	t.Helper()
	require.NoError(t, repo.CreateBatch(ctx, b.TenantID, b))
}

// --- create / get ------------------------------------------------------------

func TestBatchRepo_CreateAndGet_RoundTrip(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	b := newTestBatch("batch-1", "tenant-1", domain.BuildBatchNumber("drv-1", from, to), domain.BatchDraft, at)
	b.TotalMinor = 12345
	b.LineCount = 2
	mustCreateBatch(t, repo, ctx, b)

	got, err := repo.GetBatch(ctx, "tenant-1", "batch-1")
	require.NoError(t, err)
	assert.Equal(t, "batch-1", got.ID)
	assert.Equal(t, "tenant-1", got.TenantID)
	assert.Equal(t, domain.BatchDraft, got.Status)
	assert.Equal(t, int64(12345), got.TotalMinor)
	assert.Equal(t, 2, got.LineCount)
	assert.Equal(t, "razorpayx", got.Provider)
	assert.Equal(t, "drv-1", got.PayeeID, "payee is decoded from the batch number")
	assert.Equal(t, "2026-11-01", got.PeriodFrom.Format("2006-01-02"))
	assert.Equal(t, "2026-11-30", got.PeriodTo.Format("2006-01-02"))
	assert.Nil(t, got.SubmittedAt)
	assert.Nil(t, got.SettledAt)
}

func TestBatchRepo_Get_NotFoundAndTenantScoped(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchDraft, at))

	_, err := repo.GetBatch(ctx, "tenant-1", "missing")
	require.ErrorIs(t, err, domain.ErrBatchNotFound)

	// A batch of another tenant is indistinguishable from a missing one.
	_, err = repo.GetBatch(ctx, "tenant-2", "batch-1")
	require.ErrorIs(t, err, domain.ErrBatchNotFound)
}

func TestBatchRepo_GetBatchByNumber(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	number := domain.BuildBatchNumber("drv-1", at, at)
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", number, domain.BatchDraft, at))

	got, err := repo.GetBatchByNumber(ctx, "tenant-1", number)
	require.NoError(t, err)
	assert.Equal(t, "batch-1", got.ID)

	_, err = repo.GetBatchByNumber(ctx, "tenant-2", number)
	require.ErrorIs(t, err, domain.ErrBatchNotFound)
	_, err = repo.GetBatchByNumber(ctx, "tenant-1", "SB|nope|20260101|20260101")
	require.ErrorIs(t, err, domain.ErrBatchNotFound)
}

func TestBatchRepo_Create_DuplicateBatchNumberRejected(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	number := domain.BuildBatchNumber("drv-1", at, at)
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", number, domain.BatchDraft, at))
	// (tenant_id, batch_number) is the prepare idempotency key.
	err := repo.CreateBatch(ctx, "tenant-1", newTestBatch("batch-2", "tenant-1", number, domain.BatchDraft, at))
	require.Error(t, err)
	// Same number under another tenant is a different batch.
	require.NoError(t, repo.CreateBatch(ctx, "tenant-2", newTestBatch("batch-3", "tenant-2", number, domain.BatchDraft, at)))
}

func TestBatchRepo_Get_LoadsLines(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchDraft, at))
	mustExec(t, repo.db, `INSERT INTO payout_instructions (id, tenant_id, driver_id, amount, idempotency_key)
		VALUES ('po-1', 'tenant-1', 'drv-1', 100, 'idem-1')`)

	require.NoError(t, repo.AddLine(ctx, "tenant-1", &domain.SettlementBatchLine{
		ID: "line-1", BatchID: "batch-1", PayoutInstructionID: "po-1",
		SourceType: "expense", SourceRef: "driver_expense:exp-1", Description: "fuel",
		AmountMinor: -1000, Currency: "INR", PayoutMode: "UPI", PayoutVPA: "drv@upi",
		CreatedAt: at.Add(time.Minute),
	}))
	require.NoError(t, repo.AddLine(ctx, "tenant-1", &domain.SettlementBatchLine{
		ID: "line-2", BatchID: "batch-1",
		SourceType: "other", SourceRef: "driver_settlement:stl-1", Description: "settlement",
		AmountMinor: 1782_00, Currency: "INR", PayoutMode: "IMPS", CreatedAt: at,
	}))

	got, err := repo.GetBatch(ctx, "tenant-1", "batch-1")
	require.NoError(t, err)
	require.Len(t, got.Lines, 2)
	// ordered by created_at, id
	assert.Equal(t, "line-2", got.Lines[0].ID)
	assert.Empty(t, got.Lines[0].PayoutInstructionID, "NULL payout id scans as empty")
	assert.Equal(t, int64(1782_00), got.Lines[0].AmountMinor)
	assert.Equal(t, "line-1", got.Lines[1].ID)
	assert.Equal(t, "po-1", got.Lines[1].PayoutInstructionID)
	assert.Equal(t, int64(-1000), got.Lines[1].AmountMinor, "debit lines stay signed")
	assert.Equal(t, "UPI", got.Lines[1].PayoutMode)
	assert.Equal(t, "drv@upi", got.Lines[1].PayoutVPA)
	assert.Equal(t, "tenant-1", got.Lines[1].TenantID)
}

func TestBatchRepo_AddLine_DuplicateSourceRejectedAndTenantScoped(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchDraft, at))
	line := &domain.SettlementBatchLine{ID: "line-1", BatchID: "batch-1", SourceType: "other", SourceRef: "ref-1", AmountMinor: 10, CreatedAt: at}
	require.NoError(t, repo.AddLine(ctx, "tenant-1", line))
	// One source row may only be claimed once per batch.
	dup := *line
	dup.ID = "line-2"
	require.Error(t, repo.AddLine(ctx, "tenant-1", &dup))
}

// --- totals ------------------------------------------------------------------

func TestBatchRepo_UpdateTotals(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchDraft, at))

	require.NoError(t, repo.UpdateTotals(ctx, "tenant-1", "batch-1", 5000, 3))
	got, err := repo.GetBatch(ctx, "tenant-1", "batch-1")
	require.NoError(t, err)
	assert.Equal(t, int64(5000), got.TotalMinor)
	assert.Equal(t, 3, got.LineCount)

	// Wrong tenant: no rows change, no error leaks the batch's existence.
	require.NoError(t, repo.UpdateTotals(ctx, "tenant-2", "batch-1", 1, 1))
	got, _ = repo.GetBatch(ctx, "tenant-1", "batch-1")
	assert.Equal(t, int64(5000), got.TotalMinor)
}

// --- state CAS ---------------------------------------------------------------

func TestBatchRepo_UpdateBatchState_ApprovalCAS(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchPendingApproval, at))

	submitted := at.Add(time.Hour)
	require.NoError(t, repo.UpdateBatchState(ctx, "tenant-1", "batch-1", domain.BatchPendingApproval, domain.BatchApproved, &submitted, nil))
	got, err := repo.GetBatch(ctx, "tenant-1", "batch-1")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchApproved, got.Status)
	require.NotNil(t, got.SubmittedAt)

	// The same compare-and-set again must not win: the state moved on.
	err = repo.UpdateBatchState(ctx, "tenant-1", "batch-1", domain.BatchPendingApproval, domain.BatchApproved, &submitted, nil)
	require.ErrorIs(t, err, domain.ErrBatchStateConflict)

	// pending and approved share DB status 'submitted'; the submitted_at
	// predicate keeps them apart. Expected=approved now matches.
	require.NoError(t, repo.UpdateBatchState(ctx, "tenant-1", "batch-1", domain.BatchApproved, domain.BatchProcessing, nil, nil))
	got, _ = repo.GetBatch(ctx, "tenant-1", "batch-1")
	assert.Equal(t, domain.BatchProcessing, got.Status)
}

func TestBatchRepo_UpdateBatchState_SubmittedAtDiscriminatesPending(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchPendingApproval, at))

	// A pending batch has submitted_at NULL: claiming it is approved must fail
	// even though the DB status column matches.
	err := repo.UpdateBatchState(ctx, "tenant-1", "batch-1", domain.BatchApproved, domain.BatchPaid, nil, nil)
	require.ErrorIs(t, err, domain.ErrBatchStateConflict)
}

func TestBatchRepo_UpdateBatchState_NotFound(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	err := repo.UpdateBatchState(ctx, "tenant-1", "missing", domain.BatchDraft, domain.BatchPendingApproval, nil, nil)
	require.ErrorIs(t, err, domain.ErrBatchNotFound)

	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchPendingApproval, at))
	// Other tenant sees it as gone, never as a conflict.
	err = repo.UpdateBatchState(ctx, "tenant-2", "batch-1", domain.BatchPendingApproval, domain.BatchApproved, &at, nil)
	require.ErrorIs(t, err, domain.ErrBatchNotFound)
}

func TestBatchRepo_UpdateBatchState_SettledAt(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchProcessing, at))
	settled := at.Add(2 * time.Hour)
	require.NoError(t, repo.UpdateBatchState(ctx, "tenant-1", "batch-1", domain.BatchProcessing, domain.BatchPaid, nil, &settled))
	got, err := repo.GetBatch(ctx, "tenant-1", "batch-1")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchPaid, got.Status)
	require.NotNil(t, got.SettledAt)
}

// --- list --------------------------------------------------------------------

func TestBatchRepo_ListBatches_FiltersAndPaging(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	approvedAt := base.Add(time.Minute)

	batches := []*domain.SettlementBatch{
		newTestBatch("b-draft", "tenant-1", "SB|d|20261101|20261130", domain.BatchDraft, base),
		newTestBatch("b-pending", "tenant-1", "SB|p|20261101|20261130", domain.BatchPendingApproval, base.Add(time.Hour)),
		newTestBatch("b-approved", "tenant-1", "SB|a|20261101|20261130", domain.BatchApproved, base.Add(2*time.Hour)),
		newTestBatch("b-rejected", "tenant-1", "SB|r|20261101|20261130", domain.BatchRejected, base.Add(3*time.Hour)),
		newTestBatch("b-paid", "tenant-1", "SB|x|20261101|20261130", domain.BatchPaid, base.Add(4*time.Hour)),
		newTestBatch("b-other", "tenant-2", "SB|o|20261101|20261130", domain.BatchDraft, base.Add(5*time.Hour)),
	}
	for _, b := range batches {
		if b.Status == domain.BatchApproved {
			b.SubmittedAt = &approvedAt
		}
		mustCreateBatch(t, repo, ctx, b)
	}

	ids := func(bs []domain.SettlementBatch) []string {
		out := make([]string, 0, len(bs))
		for _, b := range bs {
			out = append(out, b.ID)
		}
		return out
	}

	all, err := repo.ListBatches(ctx, "tenant-1", "", 0, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"b-paid", "b-rejected", "b-approved", "b-pending", "b-draft"}, ids(all), "created_at DESC, tenant-scoped")

	pending, err := repo.ListBatches(ctx, "tenant-1", string(domain.BatchPendingApproval), 10, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"b-pending"}, ids(pending))

	approved, err := repo.ListBatches(ctx, "tenant-1", string(domain.BatchApproved), 10, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"b-approved"}, ids(approved))

	rejected, err := repo.ListBatches(ctx, "tenant-1", string(domain.BatchRejected), 10, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"b-rejected"}, ids(rejected))

	// Other statuses hit the generic status = $n branch.
	paid, err := repo.ListBatches(ctx, "tenant-1", string(domain.BatchPaid), 10, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"b-paid"}, ids(paid))

	// Paging: newest first, offset skips.
	page, err := repo.ListBatches(ctx, "tenant-1", "", 2, 2)
	require.NoError(t, err)
	assert.Equal(t, []string{"b-approved", "b-pending"}, ids(page))

	// limit <= 0 falls back to 50, still all rows.
	fallback, err := repo.ListBatches(ctx, "tenant-1", "", -1, 0)
	require.NoError(t, err)
	assert.Len(t, fallback, 5)
}

// --- source pulls ------------------------------------------------------------

func seedBatchSources(t *testing.T, repo *SQLSettlementBatchRepository) {
	t.Helper()
	db := repo.db
	mustExec(t, db, `INSERT INTO driver_settlements (id, tenant_id, trip_id, driver_id, gross_fare, deductions, net_payout, status, created_at) VALUES
		('stl-in',    'tenant-1', 'trip-1', 'drv-1', 2000, 218, 1782, 'pending',    '2026-11-10 10:00:00'),
		('stl-paid',  'tenant-1', 'trip-2', 'drv-1', 500,  0,   500,  'paid',       '2026-11-10 11:00:00'),
		('stl-zero',  'tenant-1', 'trip-3', 'drv-1', 100,  100, 0,    'pending',    '2026-11-10 12:00:00'),
		('stl-old',   'tenant-1', 'trip-4', 'drv-1', 900,  0,   900,  'pending',    '2026-10-01 10:00:00'),
		('stl-claimed','tenant-1','trip-5', 'drv-1', 300,  0,   300,  'processing', '2026-11-11 10:00:00'),
		('stl-release','tenant-1','trip-6', 'drv-1', 400,  0,   400,  'pending',    '2026-11-12 10:00:00'),
		('stl-bare', 'tenant-1', '',       'drv-1', 250,  0,   250,  'pending',    '2026-11-13 10:00:00'),
		('stl-t2',    'tenant-2', 'trip-7', 'drv-1', 700,  0,   700,  'pending',    '2026-11-10 10:00:00')`)

	mustExec(t, db, `INSERT INTO driver_expenses (id, tenant_id, driver_id, category, amount, status, created_at) VALUES
		('exp-in',      'tenant-1', 'drv-1', 'fuel',    100, 'approved', '2026-11-10 10:00:00'),
		('exp-pending', 'tenant-1', 'drv-1', 'fuel',    200, 'pending',  '2026-11-10 10:00:00'),
		('exp-zero',    'tenant-1', 'drv-1', 'fuel',    0,   'approved', '2026-11-10 10:00:00'),
		('exp-old',     'tenant-1', 'drv-1', 'toll',    50,  'approved', '2026-10-01 10:00:00'),
		('exp-claimed', 'tenant-1', 'drv-1', 'repair',  75,  'approved', '2026-11-11 10:00:00')`)

	mustExec(t, db, `INSERT INTO driver_advance_requests (id, tenant_id, driver_id, amount, reason, status, requested_at) VALUES
		('adv-in',      'tenant-1', 'drv-1', 200, 'fuel advance', 'approved', '2026-11-10 10:00:00'),
		('adv-pending', 'tenant-1', 'drv-1', 300, '',             'pending',  '2026-11-10 10:00:00'),
		('adv-old',     'tenant-1', 'drv-1', 100, 'old',          'approved', '2026-10-01 10:00:00'),
		('adv-claimed', 'tenant-1', 'drv-1', 40,  '',             'approved', '2026-11-11 10:00:00')`)

	// Claimed sources: a live batch locks them, a cancelled batch releases them.
	mustExec(t, db, `INSERT INTO settlement_batches (id, tenant_id, batch_number, status) VALUES
		('b-live',      'tenant-1', 'SB|live|20261101|20261130',      'submitted'),
		('b-cancelled', 'tenant-1', 'SB|cancelled|20261101|20261130', 'cancelled')`)
	mustExec(t, db, `INSERT INTO settlement_batch_lines (id, tenant_id, batch_id, source_type, source_ref, amount_minor) VALUES
		('l1', 'tenant-1', 'b-live',      'other', 'driver_settlement:stl-claimed', 30000),
		('l2', 'tenant-1', 'b-live',      'expense', 'driver_expense:exp-claimed', 7500),
		('l3', 'tenant-1', 'b-live',      'adjustment', 'driver_advance:adv-claimed', 4000),
		('l4', 'tenant-1', 'b-cancelled', 'other', 'driver_settlement:stl-release', 40000)`)
}

func TestBatchRepo_PullSettlementCredits(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	seedBatchSources(t, repo)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)

	got, err := repo.PullSettlementCredits(ctx, "tenant-1", "drv-1", from, to)
	require.NoError(t, err)
	refs := make([]string, 0, len(got))
	for _, s := range got {
		refs = append(refs, s.SourceRef)
	}
	// paid / zero / out-of-window / live-claimed excluded; cancelled-batch source released.
	assert.Equal(t, []string{"driver_settlement:stl-in", "driver_settlement:stl-release", "driver_settlement:stl-bare"}, refs)
	for _, s := range got {
		assert.Equal(t, "other", s.SourceType)
		assert.Equal(t, "INR", s.Currency)
		assert.Positive(t, s.AmountMinor)
	}
	assert.Equal(t, int64(178200), got[0].AmountMinor, "rupees convert to paise")
	assert.Contains(t, got[0].Description, "trip-1")
	assert.Contains(t, got[1].Description, "trip-6")
	assert.NotContains(t, got[2].Description, "trip", "empty trip id is omitted")
	assert.Equal(t, "Settlement stl-bare", got[2].Description)
}

func TestBatchRepo_PullExpenseDebits(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	seedBatchSources(t, repo)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)

	got, err := repo.PullExpenseDebits(ctx, "tenant-1", "drv-1", from, to)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "driver_expense:exp-in", got[0].SourceRef)
	assert.Equal(t, "expense", got[0].SourceType)
	assert.Equal(t, int64(-10000), got[0].AmountMinor, "expenses are debits")
	assert.Contains(t, got[0].Description, "fuel")
}

func TestBatchRepo_PullAdvanceDebits(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	seedBatchSources(t, repo)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)

	got, err := repo.PullAdvanceDebits(ctx, "tenant-1", "drv-1", from, to)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "driver_advance:adv-in", got[0].SourceRef)
	assert.Equal(t, "adjustment", got[0].SourceType)
	assert.Equal(t, int64(-20000), got[0].AmountMinor)
	assert.Contains(t, got[0].Description, "fuel advance")
}

// --- payout links ------------------------------------------------------------

func TestBatchRepo_PayoutLinks(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	db := repo.db
	at := time.Now().UTC()
	mustCreateBatch(t, repo, ctx, newTestBatch("batch-1", "tenant-1", "SB|drv-1|20261101|20261130", domain.BatchApproved, at))
	mustExec(t, db, `INSERT INTO payout_instructions (id, tenant_id, driver_id, amount, idempotency_key) VALUES
		('po-1', 'tenant-1', 'drv-1', 100, 'idem-1'),
		('po-2', 'tenant-2', 'drv-2', 100, 'idem-2')`)
	mustExec(t, db, `INSERT INTO settlement_batch_lines (id, tenant_id, batch_id, source_type, source_ref, amount_minor)
		VALUES ('line-1', 'tenant-1', 'batch-1', 'other', 'ref-1', 100)`)

	has, err := repo.HasPayoutInstruction(ctx, "tenant-1", "batch-1")
	require.NoError(t, err)
	assert.False(t, has)
	has, err = repo.HasPayoutInstruction(ctx, "tenant-2", "batch-1")
	require.NoError(t, err)
	assert.False(t, has, "tenant scoping hides the batch's payout")

	require.NoError(t, repo.LinkPayoutInstruction(ctx, "tenant-1", "batch-1", "po-1"))
	has, err = repo.HasPayoutInstruction(ctx, "tenant-1", "batch-1")
	require.NoError(t, err)
	assert.True(t, has)

	// Linking a payout of another tenant must not touch it.
	require.Error(t, repo.LinkPayoutInstruction(ctx, "tenant-1", "batch-1", "po-2"))

	require.NoError(t, repo.LinkLinePayout(ctx, "tenant-1", "line-1", "po-1"))
	var linked string
	require.NoError(t, db.QueryRow(`SELECT payout_instruction_id FROM settlement_batch_lines WHERE id = 'line-1'`).Scan(&linked))
	assert.Equal(t, "po-1", linked)

	require.Error(t, repo.LinkLinePayout(ctx, "tenant-2", "line-1", "po-1"), "wrong tenant sees no line")
	require.Error(t, repo.LinkLinePayout(ctx, "tenant-1", "missing", "po-1"))
}

// --- transactions ------------------------------------------------------------

func TestBatchRepo_WithTransaction_CommitAndRollback(t *testing.T) {
	repo, ctx := newBatchRepo(t)
	at := time.Now().UTC()

	// Commit: both writes visible afterwards.
	err := repo.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := repo.CreateBatch(txCtx, "tenant-1", newTestBatch("b-commit", "tenant-1", "SB|c|20261101|20261130", domain.BatchDraft, at)); err != nil {
			return err
		}
		return repo.AddLine(txCtx, "tenant-1", &domain.SettlementBatchLine{ID: "l-commit", BatchID: "b-commit", SourceType: "other", SourceRef: "r1", AmountMinor: 1, CreatedAt: at})
	})
	require.NoError(t, err)
	got, err := repo.GetBatch(ctx, "tenant-1", "b-commit")
	require.NoError(t, err)
	assert.Len(t, got.Lines, 1)

	// Rollback: the caller's error discards everything.
	sentinel := assert.AnError
	err = repo.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := repo.CreateBatch(txCtx, "tenant-1", newTestBatch("b-rollback", "tenant-1", "SB|r|20261101|20261130", domain.BatchDraft, at)); err != nil {
			return err
		}
		return sentinel
	})
	require.ErrorIs(t, err, sentinel)
	_, err = repo.GetBatch(ctx, "tenant-1", "b-rollback")
	require.ErrorIs(t, err, domain.ErrBatchNotFound)

	// Re-entrant: nested WithTransaction joins the ambient transaction.
	require.NoError(t, repo.WithTransaction(ctx, func(txCtx context.Context) error {
		return repo.WithTransaction(txCtx, func(inner context.Context) error {
			return repo.CreateBatch(inner, "tenant-1", newTestBatch("b-nested", "tenant-1", "SB|n|20261101|20261130", domain.BatchDraft, at))
		})
	}))
	_, err = repo.GetBatch(ctx, "tenant-1", "b-nested")
	require.NoError(t, err)
}
