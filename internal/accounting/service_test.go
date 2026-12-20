package accounting_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/accounting"
	"transport-app/internal/shared"
)

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_bs_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('t1','Tenant 1','t1'), ('t2','Tenant 2','t2')`)
	require.NoError(t, err)
	return db
}

func newTestService(t *testing.T) (*sql.DB, *accounting.Service) {
	t.Helper()
	db := newTestDB(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return db, accounting.NewService(db, log)
}

func tenantCtx(tenant string) context.Context {
	return shared.ContextWithTenantID(context.Background(), shared.TenantID(tenant))
}

func accountID(t *testing.T, svc *accounting.Service, ctx context.Context, code string) string {
	t.Helper()
	accounts, err := svc.ListAccounts(ctx)
	require.NoError(t, err)
	for _, a := range accounts {
		if a.Code == code {
			return a.ID
		}
	}
	t.Fatalf("account code %s not found", code)
	return ""
}

func seedChart(t *testing.T, svc *accounting.Service, ctx context.Context) {
	t.Helper()
	require.NoError(t, svc.EnsureDefaultChart(ctx))
}

func TestPostVoucher_RejectsUnbalanced(t *testing.T) {
	_, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	ar := accountID(t, svc, ctx, accounting.CodeAccountsReceivable)
	rev := accountID(t, svc, ctx, accounting.CodeServiceRevenue)

	_, err := svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-01-15",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 1000},
			{AccountID: rev, CreditMinor: 900},
		},
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, accounting.ErrUnbalanced), "got %v", err)
}

func TestPostVoucher_RejectsClosedPeriod(t *testing.T) {
	_, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	ar := accountID(t, svc, ctx, accounting.CodeAccountsReceivable)
	rev := accountID(t, svc, ctx, accounting.CodeServiceRevenue)

	_, err := svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-01-10",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 500},
			{AccountID: rev, CreditMinor: 500},
		},
	})
	require.NoError(t, err)

	periods, err := svc.ListPeriods(ctx)
	require.NoError(t, err)
	require.Len(t, periods, 1)
	_, err = svc.ClosePeriod(ctx, periods[0].ID, "admin-1")
	require.NoError(t, err)

	_, err = svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-01-20",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 100},
			{AccountID: rev, CreditMinor: 100},
		},
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, accounting.ErrPeriodClosed), "got %v", err)
}

func TestPostVoucher_IdempotentPerSource(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	ar := accountID(t, svc, ctx, accounting.CodeAccountsReceivable)
	rev := accountID(t, svc, ctx, accounting.CodeServiceRevenue)

	in := accounting.PostVoucherInput{
		EntryDate:   "2026-02-01",
		SourceTable: "payments",
		SourceID:    "pay-1",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 250},
			{AccountID: rev, CreditMinor: 250},
		},
	}
	first, err := svc.PostVoucher(ctx, in)
	require.NoError(t, err)
	assert.False(t, first.AlreadyPosted)

	second, err := svc.PostVoucher(ctx, in)
	require.NoError(t, err)
	assert.True(t, second.AlreadyPosted)
	assert.Equal(t, first.ID, second.ID)

	var vouchers, lines int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM journal_vouchers`).Scan(&vouchers))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM money_ledger WHERE voucher_id IS NOT NULL`).Scan(&lines))
	assert.Equal(t, 1, vouchers, "replay must not create a second voucher")
	assert.Equal(t, 2, lines, "replay must not duplicate ledger lines")

	var debit int64
	require.NoError(t, db.QueryRow(
		`SELECT debit_minor FROM account_balances WHERE account_id = $1`, ar).Scan(&debit))
	assert.Equal(t, int64(250), debit, "balances must not double")
}

func TestAccountBalances_ArithmeticAndCheck(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	ar := accountID(t, svc, ctx, accounting.CodeAccountsReceivable)
	bank := accountID(t, svc, ctx, accounting.CodeBank)
	rev := accountID(t, svc, ctx, accounting.CodeServiceRevenue)

	posts := []accounting.PostVoucherInput{
		{EntryDate: "2026-03-01", Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 1000}, {AccountID: rev, CreditMinor: 1000}}},
		{EntryDate: "2026-03-05", Lines: []accounting.VoucherLine{
			{AccountID: bank, DebitMinor: 400}, {AccountID: ar, CreditMinor: 400}}},
		{EntryDate: "2026-03-06", Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 50}, {AccountID: rev, CreditMinor: 50}}},
	}
	for _, p := range posts {
		_, err := svc.PostVoucher(ctx, p)
		require.NoError(t, err)
	}

	var opening, debit, credit, closing int64
	require.NoError(t, db.QueryRow(
		`SELECT opening_minor, debit_minor, credit_minor, closing_minor
		 FROM account_balances WHERE account_id = $1`, ar).
		Scan(&opening, &debit, &credit, &closing))
	assert.Equal(t, int64(0), opening)
	assert.Equal(t, int64(1050), debit)
	assert.Equal(t, int64(400), credit)
	assert.Equal(t, int64(650), closing)
	assert.Equal(t, closing, opening+debit-credit, "must satisfy the DB CHECK")

	// The DB CHECK itself rejects a manually corrupted row.
	_, err := db.Exec(`UPDATE account_balances SET closing_minor = 999 WHERE account_id = $1`, ar)
	assert.Error(t, err, "CHECK (closing = opening + debit - credit) must hold")
}

func TestClosePeriod_RolloverIntoNextPeriod(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	ar := accountID(t, svc, ctx, accounting.CodeAccountsReceivable)
	rev := accountID(t, svc, ctx, accounting.CodeServiceRevenue)
	exp := accountID(t, svc, ctx, accounting.CodeKharcha)
	ap := accountID(t, svc, ctx, accounting.CodeAccountsPayable)

	_, err := svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-01-10",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 1000}, {AccountID: rev, CreditMinor: 1000},
		},
	})
	require.NoError(t, err)
	_, err = svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-01-12",
		Lines: []accounting.VoucherLine{
			{AccountID: exp, DebitMinor: 300}, {AccountID: ap, CreditMinor: 300},
		},
	})
	require.NoError(t, err)

	periods, err := svc.ListPeriods(ctx)
	require.NoError(t, err)
	require.Len(t, periods, 1)
	res, err := svc.ClosePeriod(ctx, periods[0].ID, "admin-1")
	require.NoError(t, err)
	assert.Equal(t, int64(700), res.NetProfitMinor, "income 1000 - expense 300")
	assert.NotEmpty(t, res.ClosingVoucherID)
	assert.Equal(t, "2026-02", res.NextPeriod.PeriodKey)
	assert.Equal(t, "open", res.NextPeriod.Status)

	// P&L heads are zeroed in the closed period; retained earnings holds 700.
	var revClosing, expClosing, retainedClosing int64
	require.NoError(t, db.QueryRow(`SELECT closing_minor FROM account_balances WHERE account_id=$1 AND period_id=$2`, rev, periods[0].ID).Scan(&revClosing))
	require.NoError(t, db.QueryRow(`SELECT closing_minor FROM account_balances WHERE account_id=$1 AND period_id=$2`, exp, periods[0].ID).Scan(&expClosing))
	retained := accountID(t, svc, ctx, accounting.CodeRetainedEarnings)
	require.NoError(t, db.QueryRow(`SELECT closing_minor FROM account_balances WHERE account_id=$1 AND period_id=$2`, retained, periods[0].ID).Scan(&retainedClosing))
	assert.Equal(t, int64(0), revClosing)
	assert.Equal(t, int64(0), expClosing)
	assert.Equal(t, int64(-700), retainedClosing, "equity is debit-positive, so a 700 credit is -700")

	// Next period opens with the closed period's closings.
	var nextOpening int64
	require.NoError(t, db.QueryRow(
		`SELECT opening_minor FROM account_balances WHERE account_id=$1 AND period_id=$2`,
		retained, res.NextPeriod.ID).Scan(&nextOpening))
	assert.Equal(t, int64(-700), nextOpening)

	// Closing twice is refused.
	_, err = svc.ClosePeriod(ctx, periods[0].ID, "admin-1")
	assert.True(t, errors.Is(err, accounting.ErrPeriodClosed))

	// February accepts new postings.
	_, err = svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-02-03",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 100}, {AccountID: rev, CreditMinor: 100},
		},
	})
	require.NoError(t, err)
}

func TestBalanceSheetAndTrialBalance_Agree(t *testing.T) {
	_, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	ar := accountID(t, svc, ctx, accounting.CodeAccountsReceivable)
	bank := accountID(t, svc, ctx, accounting.CodeBank)
	rev := accountID(t, svc, ctx, accounting.CodeServiceRevenue)

	_, err := svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-04-01",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 1000}, {AccountID: rev, CreditMinor: 1000},
		},
	})
	require.NoError(t, err)
	_, err = svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-04-02",
		Lines: []accounting.VoucherLine{
			{AccountID: bank, DebitMinor: 400}, {AccountID: ar, CreditMinor: 400},
		},
	})
	require.NoError(t, err)

	bs, err := svc.BalanceSheet(ctx, "2026-04-30")
	require.NoError(t, err)
	assert.Equal(t, int64(1000), bs.TotalAssetsMinor, "AR 600 + bank 400")
	assert.Equal(t, int64(1000), bs.CurrentEarningsMinor)
	assert.True(t, bs.Balanced, "assets == liabilities + equity, diff %d", bs.DifferenceMinor)

	// As of a date before the postings nothing exists yet.
	early, err := svc.BalanceSheet(ctx, "2026-03-31")
	require.NoError(t, err)
	assert.Equal(t, int64(0), early.TotalAssetsMinor)

	tb, err := svc.TrialBalance(ctx, "")
	require.NoError(t, err)
	require.NotNil(t, tb.Period)
	assert.Equal(t, int64(1400), tb.TotalDebitMinor)
	assert.Equal(t, int64(1400), tb.TotalCreditMinor)
	assert.True(t, tb.Balanced)
}

func TestAccountLedger_DrillDown(t *testing.T) {
	_, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	ar := accountID(t, svc, ctx, accounting.CodeAccountsReceivable)
	rev := accountID(t, svc, ctx, accounting.CodeServiceRevenue)
	bank := accountID(t, svc, ctx, accounting.CodeBank)

	_, err := svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-05-01",
		Lines: []accounting.VoucherLine{
			{AccountID: ar, DebitMinor: 1000}, {AccountID: rev, CreditMinor: 1000},
		},
	})
	require.NoError(t, err)
	_, err = svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-05-10",
		Lines: []accounting.VoucherLine{
			{AccountID: bank, DebitMinor: 300}, {AccountID: ar, CreditMinor: 300},
		},
	})
	require.NoError(t, err)

	led, err := svc.AccountLedger(ctx, ar, "", "")
	require.NoError(t, err)
	require.Len(t, led.Lines, 2)
	assert.Equal(t, int64(1000), led.Lines[0].RunningMinor)
	assert.Equal(t, int64(700), led.Lines[1].RunningMinor)
	assert.Equal(t, int64(700), led.ClosingMinor)

	// Windowed: opening is the pre-window debit.
	led, err = svc.AccountLedger(ctx, ar, "2026-05-05", "")
	require.NoError(t, err)
	assert.Equal(t, int64(1000), led.OpeningMinor)
	require.Len(t, led.Lines, 1)
	assert.Equal(t, int64(700), led.ClosingMinor)
}

func TestTenantIsolation(t *testing.T) {
	db, svc := newTestService(t)
	ctx1, ctx2 := tenantCtx("t1"), tenantCtx("t2")
	seedChart(t, svc, ctx1)
	seedChart(t, svc, ctx2)
	ar1 := accountID(t, svc, ctx1, accounting.CodeAccountsReceivable)
	rev1 := accountID(t, svc, ctx1, accounting.CodeServiceRevenue)
	ar2 := accountID(t, svc, ctx2, accounting.CodeAccountsReceivable)

	assert.NotEqual(t, ar1, ar2, "each tenant gets its own chart rows")

	// Tenant 2 cannot read tenant 1's account.
	_, err := svc.GetAccount(ctx2, ar1)
	assert.True(t, errors.Is(err, accounting.ErrNotFound))

	// Tenant 2 cannot post against tenant 1's account.
	rev2 := accountID(t, svc, ctx2, accounting.CodeServiceRevenue)
	_, err = svc.PostVoucher(ctx2, accounting.PostVoucherInput{
		EntryDate: "2026-06-01",
		Lines: []accounting.VoucherLine{
			{AccountID: ar1, DebitMinor: 100}, {AccountID: rev2, CreditMinor: 100},
		},
	})
	assert.True(t, errors.Is(err, accounting.ErrNotFound))

	// Postings do not leak into the other tenant's statements.
	_, err = svc.PostVoucher(ctx1, accounting.PostVoucherInput{
		EntryDate: "2026-06-01",
		Lines: []accounting.VoucherLine{
			{AccountID: ar1, DebitMinor: 100}, {AccountID: rev1, CreditMinor: 100},
		},
	})
	require.NoError(t, err)
	bs2, err := svc.BalanceSheet(ctx2, "2026-06-30")
	require.NoError(t, err)
	assert.Equal(t, int64(0), bs2.TotalAssetsMinor)

	var vouchers int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM journal_vouchers WHERE tenant_id='t2'`).Scan(&vouchers))
	assert.Equal(t, 0, vouchers)
}

func TestChart_PostableRulesHierarchyAndCycles(t *testing.T) {
	_, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)

	parent, err := svc.CreateAccount(ctx, accounting.CreateAccountInput{
		Code: "9000", Name: "Custom Parent", AccountType: accounting.AccountAsset,
	})
	require.NoError(t, err)
	assert.True(t, parent.IsPostable, "childless root starts postable")

	child, err := svc.CreateAccount(ctx, accounting.CreateAccountInput{
		Code: "9100", Name: "Custom Child", AccountType: accounting.AccountAsset, ParentID: parent.ID,
	})
	require.NoError(t, err)
	parent, err = svc.GetAccount(ctx, parent.ID)
	require.NoError(t, err)
	assert.False(t, parent.IsPostable, "a parent with children is a grouping head")

	bank := accountID(t, svc, ctx, accounting.CodeBank)
	_, err = svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-07-01",
		Lines: []accounting.VoucherLine{
			{AccountID: parent.ID, DebitMinor: 10}, {AccountID: bank, CreditMinor: 10},
		},
	})
	assert.True(t, errors.Is(err, accounting.ErrNotPostable))

	// Cycle: parent's parent cannot become its child.
	cycle := child.ID
	_, err = svc.UpdateAccount(ctx, parent.ID, accounting.UpdateAccountInput{ParentID: &cycle})
	assert.True(t, errors.Is(err, accounting.ErrInvalid), "got %v", err)

	grand, err := svc.CreateAccount(ctx, accounting.CreateAccountInput{
		Code: "9200", Name: "Custom Grandchild", AccountType: accounting.AccountAsset, ParentID: child.ID,
	})
	require.NoError(t, err)
	tree, err := svc.AccountTree(ctx)
	require.NoError(t, err)
	var find func(nodes []accounting.AccountNode, code string) *accounting.AccountNode
	find = func(nodes []accounting.AccountNode, code string) *accounting.AccountNode {
		for i := range nodes {
			if nodes[i].Account.Code == code {
				return &nodes[i]
			}
			if n := find(nodes[i].Children, code); n != nil {
				return n
			}
		}
		return nil
	}
	require.NotNil(t, find(tree, "9000"))
	require.Len(t, find(tree, "9000").Children, 1)
	require.NotNil(t, find(tree, "9200"), "grandchild must survive the tree build")
	require.NotNil(t, find(tree, "9200").Account.ParentID)
	assert.Equal(t, child.ID, *find(tree, "9200").Account.ParentID)
	_ = grand

	// Used accounts cannot be deleted; the leaf (grandchild) is postable.
	grandID := grand.ID
	_, err = svc.PostVoucher(ctx, accounting.PostVoucherInput{
		EntryDate: "2026-07-02",
		Lines: []accounting.VoucherLine{
			{AccountID: grandID, DebitMinor: 10}, {AccountID: bank, CreditMinor: 10},
		},
	})
	require.NoError(t, err)
	assert.True(t, errors.Is(svc.DeleteAccount(ctx, grandID), accounting.ErrInUse))
	// A grouping head with children is protected too.
	assert.True(t, errors.Is(svc.DeleteAccount(ctx, child.ID), accounting.ErrInUse))
}

func TestPoster_RecordsInvoiceAndPaymentOnce(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	poster := svc.Poster()

	require.NoError(t, poster.InvoiceGenerated(ctx, accounting.PostingEvent{
		ID: "inv-1", Date: "2026-08-01", AmountMinor: 1180, Reference: "INV-1",
	}))
	require.NoError(t, poster.PaymentReceived(ctx, accounting.PostingEvent{
		ID: "pay-1", Date: "2026-08-02", AmountMinor: 1180, Reference: "INV-1",
	}))
	// Replays are no-ops.
	require.NoError(t, poster.InvoiceGenerated(ctx, accounting.PostingEvent{
		ID: "inv-1", Date: "2026-08-01", AmountMinor: 1180, Reference: "INV-1",
	}))

	var vouchers int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM journal_vouchers`).Scan(&vouchers))
	assert.Equal(t, 2, vouchers)

	bs, err := svc.BalanceSheet(ctx, "2026-08-31")
	require.NoError(t, err)
	// Receivable cleared by the payment; bank holds the cash.
	assert.Equal(t, int64(1180), bs.TotalAssetsMinor)
	assert.True(t, bs.Balanced)
}

func TestPoster_UsesTenantGLRuleOverride(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")
	seedChart(t, svc, ctx)
	customDebit, err := svc.CreateAccount(ctx, accounting.CreateAccountInput{
		Code: "8100", Name: "Custom Cash", AccountType: accounting.AccountAsset,
	})
	require.NoError(t, err)
	customCredit, err := svc.CreateAccount(ctx, accounting.CreateAccountInput{
		Code: "8200", Name: "Custom Revenue", AccountType: accounting.AccountIncome,
	})
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounting_gl_rule
		(id, event_type, debit_account, credit_account, tenant_id, debit_account_id, credit_account_id)
		VALUES ('rule-1', 'PaymentRecorded', 'x', 'y', 't1', $1, $2)`, customDebit.ID, customCredit.ID)
	require.NoError(t, err)

	require.NoError(t, svc.Poster().PaymentReceived(ctx, accounting.PostingEvent{
		ID: "pay-rule", Date: "2026-10-01", AmountMinor: 500,
	}))

	var debitID, creditID string
	require.NoError(t, db.QueryRow(
		`SELECT account_id FROM money_ledger WHERE voucher_id IS NOT NULL AND direction='debit'`).
		Scan(&debitID))
	require.NoError(t, db.QueryRow(
		`SELECT account_id FROM money_ledger WHERE voucher_id IS NOT NULL AND direction='credit'`).
		Scan(&creditID))
	assert.Equal(t, customDebit.ID, debitID, "rule override wins over the default chart")
	assert.Equal(t, customCredit.ID, creditID)

	var lineNos int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(DISTINCT line_no) FROM money_ledger WHERE voucher_id IS NOT NULL`).Scan(&lineNos))
	assert.Equal(t, 2, lineNos)
}
