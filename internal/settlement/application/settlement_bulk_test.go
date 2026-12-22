package application_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/settlement/application"
	"transport-app/internal/settlement/domain"
	settleSQL "transport-app/internal/settlement/infrastructure/persistence/sql"
	"transport-app/internal/settlement/payout"
)

// recordingRail records every provider request and can fail a payee once.
type recordingRail struct {
	mu       sync.Mutex
	reqs     []payout.CreateRequest
	failOnce map[string]bool
}

func (r *recordingRail) CreatePayout(_ context.Context, req payout.CreateRequest) (*payout.CreateResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, req)
	if r.failOnce[req.DriverID] {
		delete(r.failOnce, req.DriverID)
		return nil, errors.New("provider declined " + req.DriverID)
	}
	return &payout.CreateResult{ProviderPayoutID: "pp-" + req.PayoutID, Status: payout.StatusProcessing}, nil
}

func (r *recordingRail) VerifyBankAccount(_ context.Context, _ payout.VerifyRequest) (*payout.VerifyResult, error) {
	return &payout.VerifyResult{FundAccountID: "fa-1", Status: "created"}, nil
}

func (r *recordingRail) requestsFor(driverID string) []payout.CreateRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []payout.CreateRequest
	for _, req := range r.reqs {
		if req.DriverID == driverID {
			out = append(out, req)
		}
	}
	return out
}

// newBulkHarness gives two verified payees with wallet balances and a
// recording payout rail.
func newBulkHarness(t *testing.T, rail *recordingRail) (*sql.DB, *application.SettlementBatchService) {
	t.Helper()
	db := setupBatchTestDB(t)
	seedBatchSources(t, db) // drv-settle-1: balance 1782
	_, err := db.Exec(`
		INSERT INTO drivers (id, tenant_id, first_name, last_name, phone, email, bank_details)
		VALUES ('drv-b', 'tenant-1', 'Amit', 'Verma', '9876500000', 'amit@test.com', '');
		INSERT INTO driver_payout_accounts (id, tenant_id, driver_id, verification_status, is_primary)
		VALUES ('acc-2', 'tenant-1', 'drv-b', 'verified', 1);
		INSERT INTO driver_ledger_entries (id, tenant_id, driver_id, entry_type, amount, currency, reference_type, reference_id, balance_after, description)
		VALUES ('led-b', 'tenant-1', 'drv-b', 'TRIP_EARNING', 1000, 'INR', 'settlement', 'stl-b', 1000, 'seed b');`)
	require.NoError(t, err)
	seedEncryptedAccount(t, db, "acc-2", "Amit Verma", "5566778899", "HDFC0001234")

	payoutSvc := application.NewSettlementAppService(settleSQL.NewSQLSettlementRepository(db), "secret_key_123", 100.0)
	payoutSvc.SetPayoutProvider(rail)
	payoutSvc.SetPayoutRailEnabled(true)
	return db, application.NewSettlementBatchService(settleSQL.NewSQLSettlementBatchRepository(db), payoutSvc)
}

func bulkItems() []application.BulkPayeeItem {
	return []application.BulkPayeeItem{
		{PayeeID: "drv-settle-1", Amount: 700, Mode: "NEFT"},
		{PayeeID: "drv-b", Amount: 500, Mode: "UPI", VPA: "amit@okhdfc"},
	}
}

// One approval pays every payee exactly once, with each item's own mode.
func TestBulkBatch_ApprovePaysEachItemExactlyOnce(t *testing.T) {
	rail := &recordingRail{}
	db, svc := newBulkHarness(t, rail)

	batch, err := svc.PrepareBulkBatch(context.Background(), "tenant-1", "u-maker",
		application.PrepareBulkRequest{Items: bulkItems()})
	require.NoError(t, err)
	assert.Equal(t, domain.BatchPendingApproval, batch.Status)
	assert.Equal(t, int64(120000), batch.TotalMinor)
	assert.Equal(t, 2, batch.LineCount)
	assert.True(t, domain.IsBulkBatchNumber(batch.BatchNumber))

	approved, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchProcessing, approved.Status)
	require.Len(t, approved.Items, 2)
	for _, item := range approved.Items {
		assert.Empty(t, item.Error)
		assert.NotEmpty(t, item.PayoutID)
	}

	neft := rail.requestsFor("drv-settle-1")
	require.Len(t, neft, 1)
	assert.Equal(t, payout.ModeNEFT, neft[0].Mode)
	upi := rail.requestsFor("drv-b")
	require.Len(t, upi, 1)
	assert.Equal(t, payout.ModeUPI, upi[0].Mode)
	assert.Equal(t, "amit@okhdfc", upi[0].VPA)

	var payouts int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions`).Scan(&payouts))
	assert.Equal(t, 2, payouts)

	// Retry from a failed state: linked lines are never paid again.
	_, err = db.Exec(`UPDATE settlement_batches SET status = 'failed' WHERE id = ?`, batch.ID)
	require.NoError(t, err)
	again, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.NoError(t, err)
	assert.Equal(t, domain.BatchProcessing, again.Status)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions`).Scan(&payouts))
	assert.Equal(t, 2, payouts, "retry must not mint a second payout per payee")
	assert.Len(t, rail.requestsFor("drv-settle-1"), 1)
	assert.Len(t, rail.requestsFor("drv-b"), 1)
}

// A partial provider failure keeps the paid item, reports the failed one per
// item, and a retry never pays the successful item twice.
func TestBulkBatch_PartialFailureIsPerItemAndNoDoublePay(t *testing.T) {
	rail := &recordingRail{failOnce: map[string]bool{"drv-b": true}}
	db, svc := newBulkHarness(t, rail)

	batch, err := svc.PrepareBulkBatch(context.Background(), "tenant-1", "u-maker",
		application.PrepareBulkRequest{Items: bulkItems()})
	require.NoError(t, err)

	failed, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.ErrorIs(t, err, domain.ErrBatchPayoutPartial)
	assert.Equal(t, domain.BatchFailed, failed.Status)
	require.Len(t, failed.Items, 2)
	byPayee := map[string]domain.BatchItemResult{}
	for _, item := range failed.Items {
		byPayee[item.PayeeID] = item
	}
	assert.NotEmpty(t, byPayee["drv-settle-1"].PayoutID)
	assert.Contains(t, byPayee["drv-b"].Error, "provider declined")

	var payouts int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions WHERE status IN ('processing','paid')`).Scan(&payouts))
	assert.Equal(t, 1, payouts, "only the successful item may be paid")

	retried, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.ErrorIs(t, err, domain.ErrBatchPayoutPartial, "a terminal failed payout is not a success")
	assert.Equal(t, domain.BatchFailed, retried.Status)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM payout_instructions WHERE status IN ('processing','paid')`).Scan(&payouts))
	assert.Equal(t, 1, payouts, "retry must not pay the successful item twice")
	assert.Len(t, rail.requestsFor("drv-settle-1"), 1, "paid item must not be retried")
	assert.Len(t, rail.requestsFor("drv-b"), 1, "duplicate key converges, no second provider call")
}

// Tenant isolation: another tenant can neither read nor approve the batch,
// and the same idempotency key is scoped per tenant.
func TestBulkBatch_TenantIsolation(t *testing.T) {
	rail := &recordingRail{}
	_, svc := newBulkHarness(t, rail)
	ctx := context.Background()

	batch, err := svc.PrepareBulkBatch(ctx, "tenant-1", "u-maker",
		application.PrepareBulkRequest{IdempotencyKey: "bulk-1", Items: bulkItems()})
	require.NoError(t, err)

	_, err = svc.GetBatch(ctx, "tenant-2", batch.ID)
	assert.ErrorIs(t, err, domain.ErrBatchNotFound)
	_, err = svc.ApproveBatch(ctx, "tenant-2", batch.ID, "u-checker")
	assert.ErrorIs(t, err, domain.ErrBatchNotFound)

	other, err := svc.PrepareBulkBatch(ctx, "tenant-2", "u-maker",
		application.PrepareBulkRequest{IdempotencyKey: "bulk-1", Items: bulkItems()[:1]})
	require.NoError(t, err)
	assert.NotEqual(t, batch.ID, other.ID, "idempotency key is per tenant")
	assert.Equal(t, "tenant-2", other.TenantID)

	// Idempotent create within the owning tenant returns the same batch.
	same, err := svc.PrepareBulkBatch(ctx, "tenant-1", "u-maker",
		application.PrepareBulkRequest{IdempotencyKey: "bulk-1", Items: bulkItems()})
	require.NoError(t, err)
	assert.Equal(t, batch.ID, same.ID)
}

// Maker-checker and per-item validation still guard the bulk path.
func TestBulkBatch_Guards(t *testing.T) {
	rail := &recordingRail{}
	_, svc := newBulkHarness(t, rail)
	ctx := context.Background()

	batch, err := svc.PrepareBulkBatch(ctx, "tenant-1", "u-maker",
		application.PrepareBulkRequest{Items: bulkItems()})
	require.NoError(t, err)
	_, err = svc.ApproveBatch(ctx, "tenant-1", batch.ID, "u-maker")
	assert.ErrorIs(t, err, domain.ErrBatchMakerChecker)

	_, err = svc.PrepareBulkBatch(ctx, "tenant-1", "u-maker", application.PrepareBulkRequest{
		Items: []application.BulkPayeeItem{{PayeeID: "drv-settle-1", Amount: 100}, {PayeeID: "drv-settle-1", Amount: 200}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate payee")

	_, err = svc.PrepareBulkBatch(ctx, "tenant-1", "u-maker", application.PrepareBulkRequest{
		Items: []application.BulkPayeeItem{{PayeeID: "drv-settle-1", Amount: 100, Mode: "UPI"}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "vpa")

	_, err = svc.PrepareBulkBatch(ctx, "tenant-1", "u-maker", application.PrepareBulkRequest{
		Items: []application.BulkPayeeItem{{PayeeID: "drv-settle-1", Amount: 100, Mode: "CHEQUE"}},
	})
	assert.ErrorIs(t, err, payout.ErrInvalidMode)

	_, err = svc.PrepareBulkBatch(ctx, "tenant-1", "u-maker", application.PrepareBulkRequest{
		Items: []application.BulkPayeeItem{{PayeeID: "drv-settle-1", Amount: 0}},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "positive")
}

// Only a checker may approve a bulk batch; the maker is rejected before any
// provider call.
func TestBulkBatch_RailDisabledKeepsApproval(t *testing.T) {
	db := setupBatchTestDB(t)
	seedBatchSources(t, db)
	seedEncryptedAccount(t, db, "acc-1", "Sunil Sharma", "1122334455", "HDFC0001234")
	payoutSvc := application.NewSettlementAppService(settleSQL.NewSQLSettlementRepository(db), "secret_key_123", 100.0)
	// Provider wired but rail not explicitly enabled.
	payoutSvc.SetPayoutProvider(&recordingRail{})
	svc := application.NewSettlementBatchService(settleSQL.NewSQLSettlementBatchRepository(db), payoutSvc)

	batch, err := svc.PrepareBulkBatch(context.Background(), "tenant-1", "u-maker", application.PrepareBulkRequest{
		Items: []application.BulkPayeeItem{{PayeeID: "drv-settle-1", Amount: 500}},
	})
	require.NoError(t, err)
	got, err := svc.ApproveBatch(context.Background(), "tenant-1", batch.ID, "u-checker")
	require.ErrorIs(t, err, application.ErrPayoutRailDisabled)
	assert.Equal(t, domain.BatchApproved, got.Status, "disabled rail is retryable, approval is kept")
}
