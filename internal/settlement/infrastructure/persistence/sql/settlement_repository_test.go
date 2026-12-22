package sql

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/settlement/domain"
)

func newSettlementRepo(t *testing.T) (*SQLSettlementRepository, context.Context) {
	t.Helper()
	db := setupSettlementSQLDB(t)
	return NewSQLSettlementRepository(db), context.Background()
}

func strPtr(s string) *string { return &s }

// --- settlements -------------------------------------------------------------

func TestSettlementRepo_CreateAndGetByTrip(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s := &domain.Settlement{
		ID: "stl-1", TripID: "trip-1", DriverID: "drv-1", GrossFare: 2000,
		CommissionRate: 0.10, CommissionAmount: 200, TollAdjustment: 150,
		AdvanceDeductions: 300, TDSRate: 0.01, TDSAmount: 18, NetPayout: 1632,
		Status: "calculated", CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, repo.CreateSettlement(ctx, "tenant-1", s))

	got, err := repo.GetSettlementByTripID(ctx, "tenant-1", "trip-1")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "stl-1", got.ID)
	assert.Equal(t, "tenant-1", got.TenantID)
	assert.Equal(t, "drv-1", got.DriverID)
	assert.Equal(t, 2000.0, got.GrossFare)
	assert.Equal(t, 200.0, got.CommissionAmount)
	assert.Equal(t, 150.0, got.TollAdjustment)
	assert.Equal(t, 300.0, got.AdvanceDeductions)
	assert.Equal(t, 18.0, got.TDSAmount)
	assert.Equal(t, 1632.0, got.NetPayout)
	// deductions = commission + advance + tds - toll
	assert.Equal(t, 368.0, 2000.0-got.NetPayout, "net is gross minus stored deductions")

	// Tenant scoping and absence both read as nil, never an error.
	got, err = repo.GetSettlementByTripID(ctx, "tenant-2", "trip-1")
	require.NoError(t, err)
	assert.Nil(t, got)
	got, err = repo.GetSettlementByTripID(ctx, "tenant-1", "missing")
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestSettlementRepo_Create_OnePerTrip(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	now := time.Now().UTC()
	base := &domain.Settlement{ID: "stl-1", TripID: "trip-1", DriverID: "drv-1", GrossFare: 100, NetPayout: 90, Status: "pending", CreatedAt: now, UpdatedAt: now}
	require.NoError(t, repo.CreateSettlement(ctx, "tenant-1", base))

	dup := *base
	dup.ID = "stl-2"
	err := repo.CreateSettlement(ctx, "tenant-1", &dup)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	// Another tenant may settle the same trip id independently (tenant scoping).
	other := *base
	other.ID = "stl-3"
	require.NoError(t, repo.CreateSettlement(ctx, "tenant-2", &other))
}

func TestSettlementRepo_GetTripSettlementInputs(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	mustExec(t, repo.db, `INSERT INTO trips (id, tenant_id, driver_id, booking_id) VALUES ('trip-1', 'tenant-1', 'drv-1', 'bk-1')`)
	mustExec(t, repo.db, `INSERT INTO bookings (id, tenant_id, price) VALUES ('bk-1', 'tenant-1', 2500.50)`)

	driverID, fare, err := repo.GetTripSettlementInputs(ctx, "tenant-1", "trip-1")
	require.NoError(t, err)
	assert.Equal(t, "drv-1", driverID)
	assert.Equal(t, 2500.50, fare)

	_, _, err = repo.GetTripSettlementInputs(ctx, "tenant-2", "trip-1")
	require.Error(t, err, "cross-tenant trip lookup finds nothing")
}

func TestSettlementRepo_ApproveSettlement(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	mustExec(t, repo.db, `INSERT INTO driver_settlements (id, tenant_id, trip_id, driver_id, gross_fare, deductions, net_payout, status)
		VALUES ('stl-1', 'tenant-1', 'trip-1', 'drv-1', 100, 10, 90, 'calculated')`)
	require.NoError(t, repo.ApproveSettlement(ctx, "tenant-1", "stl-1"))
	var status string
	require.NoError(t, repo.db.QueryRow(`SELECT status FROM driver_settlements WHERE id = 'stl-1'`).Scan(&status))
	assert.Equal(t, "approved", status)

	// Wrong tenant is a no-op, not an error.
	require.NoError(t, repo.ApproveSettlement(ctx, "tenant-2", "stl-1"))
}

// --- ledger ------------------------------------------------------------------

func TestSettlementRepo_AppendLedgerEntry_AccumulatesBalance(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	first := &domain.LedgerEntry{ID: "led-1", DriverID: "drv-1", EntryType: domain.EntryTripEarning,
		Amount: 1000, Currency: "INR", ReferenceType: "settlement", ReferenceID: "stl-1", CreatedAt: base}
	require.NoError(t, repo.AppendLedgerEntry(ctx, "tenant-1", first))
	assert.Equal(t, 1000.0, first.BalanceAfter, "first entry starts from zero")

	second := &domain.LedgerEntry{ID: "led-2", DriverID: "drv-1", EntryType: domain.EntryCommission,
		Amount: -100.5, Currency: "INR", ReferenceType: "settlement", ReferenceID: "stl-1", CreatedAt: base.Add(time.Minute)}
	require.NoError(t, repo.AppendLedgerEntry(ctx, "tenant-1", second))
	assert.Equal(t, 899.5, second.BalanceAfter, "balance accumulates and stays rounded to paise")

	// CreatedAt defaults to now when the caller leaves it zero.
	third := &domain.LedgerEntry{ID: "led-3", DriverID: "drv-1", EntryType: domain.EntryBonus,
		Amount: 10, Currency: "INR", ReferenceType: "adjustment", ReferenceID: "adj-1"}
	require.NoError(t, repo.AppendLedgerEntry(ctx, "tenant-1", third))
	assert.False(t, third.CreatedAt.IsZero())
	assert.Equal(t, 909.5, third.BalanceAfter)

	// Tenant isolation: the balance chain is per tenant, so a second tenant
	// does not inherit tenant-1's balance.
	other := &domain.LedgerEntry{ID: "led-4", DriverID: "drv-1", EntryType: domain.EntryTripEarning,
		Amount: 50, Currency: "INR", ReferenceType: "settlement", ReferenceID: "stl-2", CreatedAt: base}
	require.NoError(t, repo.AppendLedgerEntry(ctx, "tenant-2", other))
	assert.Equal(t, 50.0, other.BalanceAfter)

	bal, err := repo.GetDriverBalance(ctx, "tenant-1", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, 909.5, bal)
	bal, err = repo.GetDriverBalance(ctx, "tenant-1", "drv-unknown")
	require.NoError(t, err)
	assert.Zero(t, bal, "unknown driver reads zero, not an error")
}

func TestSettlementRepo_AppendLedgerEntry_InAmbientTx(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	entry := &domain.LedgerEntry{ID: "led-1", DriverID: "drv-1", EntryType: domain.EntryTripEarning,
		Amount: 100, Currency: "INR", ReferenceType: "settlement", ReferenceID: "stl-1", CreatedAt: time.Now().UTC()}

	// Rollback must discard the entry.
	err := repo.WithTransaction(ctx, func(txCtx context.Context) error {
		require.NoError(t, repo.AppendLedgerEntry(txCtx, "tenant-1", entry))
		return assert.AnError
	})
	require.ErrorIs(t, err, assert.AnError)
	var n int
	require.NoError(t, repo.db.QueryRow(`SELECT COUNT(*) FROM driver_ledger_entries`).Scan(&n))
	assert.Zero(t, n)

	// Commit keeps it; nested WithTransaction is re-entrant.
	require.NoError(t, repo.WithTransaction(ctx, func(txCtx context.Context) error {
		return repo.WithTransaction(txCtx, func(inner context.Context) error {
			return repo.AppendLedgerEntry(inner, "tenant-1", entry)
		})
	}))
	require.NoError(t, repo.db.QueryRow(`SELECT COUNT(*) FROM driver_ledger_entries`).Scan(&n))
	assert.Equal(t, 1, n)
}

func TestSettlementRepo_LedgerQueries(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	mustExec(t, repo.db, `INSERT INTO driver_ledger_entries
		(id, tenant_id, driver_id, trip_id, entry_type, amount, currency, reference_type, reference_id, balance_after, description, created_at) VALUES
		('l1', 'tenant-1', 'drv-1', 'trip-1', 'TRIP_EARNING', 1000, 'INR', 'settlement', 'stl-1', 1000, 'earning', '2026-12-01 10:00:00'),
		('l2', 'tenant-1', 'drv-1', NULL,     'COMMISSION',  -100, 'INR', 'settlement', 'stl-1',  900, 'commission', '2026-12-01 11:00:00'),
		('l3', 'tenant-2', 'drv-1', NULL,     'TRIP_EARNING', 50,  'INR', 'settlement', 'stl-1',   50, NULL, '2026-12-01 09:00:00')`)

	types, err := repo.ListLedgerEntryTypes(ctx, "tenant-1", "settlement", "stl-1")
	require.NoError(t, err)
	assert.ElementsMatch(t, []domain.EntryType{domain.EntryTripEarning, domain.EntryCommission}, types)

	has, err := repo.HasCompensatingLedgerEntry(ctx, "tenant-1", "settlement", "stl-1")
	require.NoError(t, err)
	assert.True(t, has)
	has, err = repo.HasCompensatingLedgerEntry(ctx, "tenant-1", "settlement", "missing")
	require.NoError(t, err)
	assert.False(t, has)

	entries, err := repo.GetRecentLedgerEntries(ctx, "tenant-1", "drv-1", 2)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "l2", entries[0].ID, "newest first")
	assert.Equal(t, "l1", entries[1].ID)
	require.NotNil(t, entries[1].TripID)
	assert.Equal(t, "trip-1", *entries[1].TripID)
	assert.Equal(t, "commission", entries[0].Description)

	// limit <= 0 falls back to 20.
	entries, err = repo.GetRecentLedgerEntries(ctx, "tenant-1", "drv-1", 0)
	require.NoError(t, err)
	assert.Len(t, entries, 2)
}

func TestSettlementRepo_GetDriverWallet(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	mustExec(t, repo.db, `INSERT INTO driver_ledger_entries
		(id, tenant_id, driver_id, entry_type, amount, currency, reference_type, reference_id, balance_after, created_at)
		VALUES ('l1', 'tenant-1', 'drv-1', 'TRIP_EARNING', 1000, 'INR', 'settlement', 'stl-1', 1000, '2026-12-01 10:00:00')`)
	mustExec(t, repo.db, `INSERT INTO driver_settlements (id, tenant_id, trip_id, driver_id, gross_fare, deductions, net_payout, status)
		VALUES ('stl-pending', 'tenant-1', 'trip-1', 'drv-1', 500, 0, 500, 'calculated')`)
	mustExec(t, repo.db, `INSERT INTO payout_instructions (id, tenant_id, driver_id, amount, idempotency_key, status) VALUES
		('po-paid',  'tenant-1', 'drv-1', 300, 'k1', 'paid'),
		('po-held',  'tenant-1', 'drv-1', 200, 'k2', 'processing'),
		('po-init',  'tenant-1', 'drv-1', 100, 'k3', 'initiated'),
		('po-other', 'tenant-2', 'drv-1', 999, 'k4', 'paid')`)

	w, err := repo.GetDriverWallet(ctx, "tenant-1", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, "drv-1", w.DriverID)
	assert.Equal(t, 1000.0, w.AvailableBalance)
	assert.Equal(t, 500.0, w.PendingBalance)
	assert.Equal(t, 300.0, w.PaidBalance, "only paid payouts count as paid")
	assert.Equal(t, 300.0, w.HeldBalance, "initiated + processing are held")
	assert.Equal(t, "INR", w.Currency)
	assert.Len(t, w.RecentEntries, 1)
	assert.False(t, w.UpdatedAt.IsZero())
}

// --- payouts -----------------------------------------------------------------

func seedPayout(t *testing.T, repo *SQLSettlementRepository, id, status string, createdAt time.Time) {
	t.Helper()
	mustExec(t, repo.db, `INSERT INTO payout_instructions
		(id, tenant_id, driver_id, payout_account_id, amount, currency, idempotency_key,
		 provider_payout_id, status, failure_reason, utr, initiated_at, completed_at, created_at, updated_at)
		VALUES (?, 'tenant-1', 'drv-1', 'acc-1', 100, 'INR', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, "idem-"+id, "prov-"+id, status, nil, nil, createdAt, nil, createdAt, createdAt)
}

func TestSettlementRepo_PayoutInstructions(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	p := &domain.PayoutInstruction{
		ID: "po-1", DriverID: "drv-1", PayoutAccountID: "acc-1", Amount: 500, Currency: "INR",
		IdempotencyKey: "idem-1", Status: domain.PayoutInitiated,
		InitiatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, repo.CreatePayoutInstruction(ctx, "tenant-1", p))

	got, err := repo.GetPayoutByIdempotencyKey(ctx, "tenant-1", "idem-1")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "po-1", got.ID)
	assert.Equal(t, "tenant-1", got.TenantID)
	assert.Equal(t, domain.PayoutInitiated, got.Status)

	miss, err := repo.GetPayoutByIdempotencyKey(ctx, "tenant-1", "nope")
	require.NoError(t, err)
	assert.Nil(t, miss)
	miss, err = repo.GetPayoutByIdempotencyKey(ctx, "tenant-2", "idem-1")
	require.NoError(t, err)
	assert.Nil(t, miss, "tenant scoping")

	byID, err := repo.GetPayoutByID(ctx, "tenant-1", "po-1")
	require.NoError(t, err)
	assert.Equal(t, "po-1", byID.ID)
	_, err = repo.GetPayoutByID(ctx, "tenant-1", "missing")
	require.Error(t, err)
	_, err = repo.GetPayoutByID(ctx, "tenant-2", "po-1")
	require.Error(t, err)

	// Global lookup ignores tenancy (provider webhook reconciliation).
	global, err := repo.GetPayoutByIDGlobal(ctx, "po-1")
	require.NoError(t, err)
	assert.Equal(t, "tenant-1", global.TenantID)
	_, err = repo.GetPayoutByIDGlobal(ctx, "missing")
	require.Error(t, err)

	// Full transition stamps the nullable provider fields.
	require.NoError(t, repo.UpdatePayoutStatus(ctx, "tenant-1", "po-1", domain.PayoutPaid,
		strPtr("prov-paid"), strPtr("utr-1"), nil))
	paid, err := repo.GetPayoutByID(ctx, "tenant-1", "po-1")
	require.NoError(t, err)
	assert.Equal(t, domain.PayoutPaid, paid.Status)
	require.NotNil(t, paid.ProviderPayoutID)
	assert.Equal(t, "prov-paid", *paid.ProviderPayoutID)
	require.NotNil(t, paid.UTR)
	assert.Equal(t, "utr-1", *paid.UTR)
	require.NotNil(t, paid.CompletedAt, "terminal status stamps completion")

	// A failure keeps previously stored provider fields (COALESCE).
	seedPayout(t, repo, "po-2", "initiated", now)
	require.NoError(t, repo.UpdatePayoutStatus(ctx, "tenant-1", "po-2", domain.PayoutFailed, nil, nil, strPtr("bank rejected")))
	failed, err := repo.GetPayoutByID(ctx, "tenant-1", "po-2")
	require.NoError(t, err)
	assert.Equal(t, domain.PayoutFailed, failed.Status)
	require.NotNil(t, failed.FailureReason)
	assert.Equal(t, "bank rejected", *failed.FailureReason)
	require.NotNil(t, failed.ProviderPayoutID)
	assert.Equal(t, "prov-po-2", *failed.ProviderPayoutID, "nil update args keep stored provider fields")
}

func TestSettlementRepo_ListPayoutsByDriver(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedPayout(t, repo, "po-1", "paid", base)
	seedPayout(t, repo, "po-2", "processing", base.Add(time.Hour))
	seedPayout(t, repo, "po-3", "initiated", base.Add(2*time.Hour))

	got, err := repo.ListPayoutsByDriver(ctx, "tenant-1", "drv-1", 2)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "po-3", got[0].ID, "latest first")
	assert.Equal(t, "po-2", got[1].ID)

	// limit <= 0 falls back to 20.
	got, err = repo.ListPayoutsByDriver(ctx, "tenant-1", "drv-1", 0)
	require.NoError(t, err)
	assert.Len(t, got, 3)

	got, err = repo.ListPayoutsByDriver(ctx, "tenant-2", "drv-1", 10)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestSettlementRepo_ListPayoutsAwaitingCompletion(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	old := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	seedPayout(t, repo, "po-old-init", "initiated", old)
	seedPayout(t, repo, "po-old-proc", "processing", old.Add(time.Hour))
	seedPayout(t, repo, "po-old-paid", "paid", old)
	seedPayout(t, repo, "po-new", "initiated", time.Now().UTC())

	got, err := repo.ListPayoutsAwaitingCompletion(ctx, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 10)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "po-old-init", got[0].ID, "oldest first")
	assert.Equal(t, "po-old-proc", got[1].ID)

	got, err = repo.ListPayoutsAwaitingCompletion(ctx, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 1)
	require.NoError(t, err)
	assert.Len(t, got, 1)

	got, err = repo.ListPayoutsAwaitingCompletion(ctx, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), 0)
	require.NoError(t, err)
	assert.Len(t, got, 2, "limit <= 0 falls back to 100")
}

func TestSettlementRepo_LockDriverPayout(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	require.NoError(t, repo.LockDriverPayout(ctx, "tenant-1", "drv-1"))
	// Missing row is not an error: the verified-account check rejects later.
	require.NoError(t, repo.LockDriverPayout(ctx, "tenant-1", "missing"))
}

// --- payout accounts ---------------------------------------------------------

func seedAccount(t *testing.T, repo *SQLSettlementRepository, id, driverID, status, reference string, primary int) {
	t.Helper()
	mustExec(t, repo.db, `INSERT INTO driver_payout_accounts
		(id, tenant_id, driver_id, account_holder_name, account_number_encrypted, account_number_masked,
		 ifsc_code, bank_name, is_primary, verification_status, verification_reference)
		VALUES (?, 'tenant-1', ?, 'Sunil Sharma', 'enc', 'XXXX1234', 'SBIN0001234', 'SBI', ?, ?, ?)`,
		id, driverID, primary, status, reference)
}

func TestSettlementRepo_PayoutAccounts(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	seedAccount(t, repo, "acc-1", "drv-1", "verified", "fa-1", 1)
	seedAccount(t, repo, "acc-2", "drv-1", "unverified", "fa-2", 0)

	acct, err := repo.GetPrimaryPayoutAccount(ctx, "tenant-1", "drv-1")
	require.NoError(t, err)
	require.NotNil(t, acct)
	assert.Equal(t, "acc-1", acct.ID)
	assert.Equal(t, "XXXX1234", acct.AccountNumberMasked)

	none, err := repo.GetPrimaryPayoutAccount(ctx, "tenant-1", "drv-unknown")
	require.NoError(t, err)
	assert.Nil(t, none)

	byID, err := repo.GetPayoutAccount(ctx, "tenant-1", "acc-1")
	require.NoError(t, err)
	assert.Equal(t, "drv-1", byID.DriverID)
	_, err = repo.GetPayoutAccount(ctx, "tenant-2", "acc-1")
	require.Error(t, err)

	byRef, err := repo.GetPayoutAccountByVerificationReference(ctx, "fa-2")
	require.NoError(t, err)
	assert.Equal(t, "acc-2", byRef.ID)
	_, err = repo.GetPayoutAccountByVerificationReference(ctx, "missing")
	require.Error(t, err)

	verified, id, err := repo.IsDriverPayoutAccountVerified(ctx, "tenant-1", "drv-1")
	require.NoError(t, err)
	assert.True(t, verified)
	assert.Equal(t, "acc-1", id)

	// Penny-drop outcome persists; empty reference/reason keep old values.
	require.NoError(t, repo.UpdatePayoutAccountVerification(ctx, "tenant-1", "acc-2", "verified", "fa-2b", ""))
	byRef, err = repo.GetPayoutAccountByVerificationReference(ctx, "fa-2b")
	require.NoError(t, err)
	assert.Equal(t, "acc-2", byRef.ID)
	var verifiedAt sql.NullString
	require.NoError(t, repo.db.QueryRow(`SELECT verified_at FROM driver_payout_accounts WHERE id = 'acc-2'`).Scan(&verifiedAt))
	assert.True(t, verifiedAt.Valid, "verified status stamps verified_at")

	require.NoError(t, repo.UpdatePayoutAccountVerification(ctx, "tenant-1", "acc-2", "rejected", "", "name mismatch"))
	var reason sql.NullString
	require.NoError(t, repo.db.QueryRow(`SELECT rejected_reason FROM driver_payout_accounts WHERE id = 'acc-2'`).Scan(&reason))
	assert.True(t, reason.Valid)
	assert.Equal(t, "name mismatch", reason.String)
}

func TestSettlementRepo_IsDriverPayoutAccountVerified_Fallbacks(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	seedAccount(t, repo, "acc-1", "drv-1", "unverified", "", 1)

	verified, id, err := repo.IsDriverPayoutAccountVerified(ctx, "tenant-1", "drv-1")
	require.NoError(t, err)
	assert.False(t, verified)
	assert.Equal(t, "acc-1", id)

	// No account row: legacy drivers.bank_details decides.
	verified, id, err = repo.IsDriverPayoutAccountVerified(ctx, "tenant-1", "drv-legacy")
	require.NoError(t, err)
	assert.False(t, verified)
	assert.Empty(t, id)
	mustExec(t, repo.db, `INSERT INTO drivers (id, tenant_id, first_name, bank_details) VALUES ('drv-legacy', 'tenant-1', 'Old', '{"account":"999"}')`)
	verified, id, err = repo.IsDriverPayoutAccountVerified(ctx, "tenant-1", "drv-legacy")
	require.NoError(t, err)
	assert.True(t, verified)
	assert.Equal(t, "legacy_account", id)

	// Short/garbage legacy detail is not accepted.
	mustExec(t, repo.db, `INSERT INTO drivers (id, tenant_id, first_name, bank_details) VALUES ('drv-short', 'tenant-1', 'Bad', 'x')`)
	verified, _, err = repo.IsDriverPayoutAccountVerified(ctx, "tenant-1", "drv-short")
	require.NoError(t, err)
	assert.False(t, verified)
}

// --- provider events / legacy lines ------------------------------------------

func TestSettlementRepo_ProviderEvents(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	processed, err := repo.IsProviderEventProcessed(ctx, "razorpayx", "evt-1")
	require.NoError(t, err)
	assert.False(t, processed)

	require.NoError(t, repo.RecordProviderEvent(ctx, "tenant-1", "razorpayx", "evt-1", "payout.paid", `{"id":"evt-1"}`))
	processed, err = repo.IsProviderEventProcessed(ctx, "razorpayx", "evt-1")
	require.NoError(t, err)
	assert.True(t, processed)

	// Idempotency guard is per provider, not per tenant.
	processed, err = repo.IsProviderEventProcessed(ctx, "other-provider", "evt-1")
	require.NoError(t, err)
	assert.False(t, processed)
}

func TestSettlementRepo_HasLegacySettlementLines(t *testing.T) {
	repo, ctx := newSettlementRepo(t)
	has, err := repo.HasLegacySettlementLines(ctx, "")
	require.NoError(t, err)
	assert.False(t, has, "empty trip short-circuits")

	has, err = repo.HasLegacySettlementLines(ctx, "trip-1")
	require.NoError(t, err)
	assert.False(t, has)

	mustExec(t, repo.db, `INSERT INTO settlement_lines (id, trip_id, amount) VALUES ('sl-1', 'trip-1', 100)`)
	has, err = repo.HasLegacySettlementLines(ctx, "trip-1")
	require.NoError(t, err)
	assert.True(t, has, "legacy trip-close owns this trip")
}
