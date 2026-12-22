package accounting

import (
	"context"
	"database/sql"
	"fmt"
)

// BalanceSheetLine is one account row on the balance sheet.
type BalanceSheetLine struct {
	AccountID    string      `json:"account_id"`
	Code         string      `json:"code"`
	Name         string      `json:"name"`
	AccountType  AccountType `json:"account_type"`
	BalanceMinor int64       `json:"balance_minor"` // signed in the account's normal direction
	RawMinor     int64       `json:"raw_minor"`     // debit-positive
}

// BalanceSheetSection groups lines with a section total.
type BalanceSheetSection struct {
	Name       string             `json:"name"`
	Lines      []BalanceSheetLine `json:"lines"`
	TotalMinor int64              `json:"total_minor"`
}

// BalanceSheet is the as-of-date statement. Assets must equal
// liabilities + equity (current earnings included in equity).
type BalanceSheet struct {
	AsOf                  string              `json:"as_of"`
	Assets                BalanceSheetSection `json:"assets"`
	Liabilities           BalanceSheetSection `json:"liabilities"`
	Equity                BalanceSheetSection `json:"equity"`
	CurrentEarningsMinor  int64               `json:"current_earnings_minor"`
	TotalAssetsMinor      int64               `json:"total_assets_minor"`
	TotalLiabilitiesMinor int64               `json:"total_liabilities_minor"`
	TotalEquityMinor      int64               `json:"total_equity_minor"`
	DifferenceMinor       int64               `json:"difference_minor"`
	Balanced              bool                `json:"balanced"`
}

// balanceRow is one account_balances row joined with its period window.
type balanceRow struct {
	accountID              string
	periodID               string
	opening, debit, credit int64
	closing                int64
	startDate, endDate     string
}

// balancesAsOf reconstructs each account's debit-positive balance as of a
// date from account_balances plus, for the still-open covering period, the
// ledger lines dated up to asOf. It deliberately does not assume openings
// were seeded (that only happens on period close), so it is exact even when
// no period has ever been closed.
func (s *Service) balancesAsOf(ctx context.Context, tenant, asOf string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ab.account_id, ab.period_id, ab.opening_minor, ab.debit_minor,
		        ab.credit_minor, ab.closing_minor, p.start_date, p.end_date
		 FROM account_balances ab
		 JOIN accounting_periods p ON p.id = ab.period_id
		 WHERE ab.tenant_id = $1 AND p.start_date <= $2
		 ORDER BY p.start_date, ab.account_id`, tenant, asOf)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]int64{}
	firstSeen := map[string]bool{}
	for rows.Next() {
		var (
			r          balanceRow
			start, end any
		)
		if err := rows.Scan(&r.accountID, &r.periodID, &r.opening, &r.debit,
			&r.credit, &r.closing, &start, &end); err != nil {
			return nil, err
		}
		r.startDate, r.endDate = dateString(start), dateString(end)
		if !firstSeen[r.accountID] {
			firstSeen[r.accountID] = true
			out[r.accountID] += r.opening
		}
		switch {
		case r.endDate <= asOf:
			out[r.accountID] += r.debit - r.credit
		default: // covering period: only activity dated on/before asOf
			activity, err := s.periodActivityUpTo(ctx, tenant, r.periodID, asOf)
			if err != nil {
				return nil, err
			}
			out[r.accountID] += activity[r.accountID]
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// periodActivityUpTo sums ledger legs per account for one period up to a date.
func (s *Service) periodActivityUpTo(ctx context.Context, tenant, periodID, asOf string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ml.account_id,
		        SUM(CASE WHEN ml.direction = 'debit' THEN ml.amount_minor ELSE -ml.amount_minor END)
		 FROM money_ledger ml
		 JOIN journal_vouchers jv ON jv.id = ml.voucher_id
		 WHERE jv.tenant_id = $1 AND jv.period_id = $2 AND jv.status = 'posted'
		   AND jv.entry_date <= $3 AND ml.account_id IS NOT NULL
		 GROUP BY ml.account_id`, tenant, periodID, asOf)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var (
			accountID string
			sum       int64
		)
		if err := rows.Scan(&accountID, &sum); err != nil {
			return nil, err
		}
		out[accountID] = sum
	}
	return out, rows.Err()
}

// BalanceSheet builds the statement as of a date (empty = today).
func (s *Service) BalanceSheet(ctx context.Context, asOf string) (BalanceSheet, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return BalanceSheet{}, err
	}
	if err := s.ready(); err != nil {
		return BalanceSheet{}, err
	}
	date, err := normalizeDate(asOf)
	if err != nil {
		return BalanceSheet{}, err
	}
	raw, err := s.balancesAsOf(ctx, tenant, date)
	if err != nil {
		return BalanceSheet{}, err
	}
	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return BalanceSheet{}, err
	}

	bs := BalanceSheet{
		AsOf:        date,
		Assets:      BalanceSheetSection{Name: "Assets"},
		Liabilities: BalanceSheetSection{Name: "Liabilities"},
		Equity:      BalanceSheetSection{Name: "Equity"},
	}
	for _, a := range accounts {
		// Filter on the balance, not on flags: an inactive account with
		// history must still appear or the sheet silently loses money.
		b := raw[a.ID]
		if b == 0 {
			continue
		}
		display := b
		if a.NormalBalance == NormalCredit {
			display = -b
		}
		switch a.AccountType {
		case AccountAsset:
			bs.Assets.Lines = append(bs.Assets.Lines, BalanceSheetLine{a.ID, a.Code, a.Name, a.AccountType, display, b})
			bs.Assets.TotalMinor += display
		case AccountLiability:
			bs.Liabilities.Lines = append(bs.Liabilities.Lines, BalanceSheetLine{a.ID, a.Code, a.Name, a.AccountType, display, b})
			bs.Liabilities.TotalMinor += display
		case AccountEquity:
			bs.Equity.Lines = append(bs.Equity.Lines, BalanceSheetLine{a.ID, a.Code, a.Name, a.AccountType, display, b})
			bs.Equity.TotalMinor += display
		case AccountIncome, AccountExpense:
			// Unclosed P&L is shown as current earnings in equity.
			bs.CurrentEarningsMinor += -b
		}
	}
	bs.Equity.Lines = append(bs.Equity.Lines, BalanceSheetLine{
		Code: "-", Name: "Current Earnings", AccountType: AccountEquity,
		BalanceMinor: bs.CurrentEarningsMinor, RawMinor: -bs.CurrentEarningsMinor,
	})
	bs.Equity.TotalMinor += bs.CurrentEarningsMinor
	bs.TotalAssetsMinor = bs.Assets.TotalMinor
	bs.TotalLiabilitiesMinor = bs.Liabilities.TotalMinor
	bs.TotalEquityMinor = bs.Equity.TotalMinor
	bs.DifferenceMinor = bs.TotalAssetsMinor - (bs.TotalLiabilitiesMinor + bs.TotalEquityMinor)
	bs.Balanced = bs.DifferenceMinor == 0
	return bs, nil
}

// TrialBalanceRow is one account's opening/period/closing columns.
type TrialBalanceRow struct {
	AccountID          string      `json:"account_id"`
	Code               string      `json:"code"`
	Name               string      `json:"name"`
	AccountType        AccountType `json:"account_type"`
	NormalBalance      string      `json:"normal_balance"`
	OpeningMinor       int64       `json:"opening_minor"`
	DebitMinor         int64       `json:"debit_minor"`
	CreditMinor        int64       `json:"credit_minor"`
	ClosingMinor       int64       `json:"closing_minor"`
	ClosingDebitMinor  int64       `json:"closing_debit_minor"`
	ClosingCreditMinor int64       `json:"closing_credit_minor"`
}

// TrialBalance proves the ledger: total period debits must equal credits.
type TrialBalance struct {
	Period             *Period           `json:"period,omitempty"`
	AsOf               string            `json:"as_of"`
	Rows               []TrialBalanceRow `json:"rows"`
	TotalOpeningMinor  int64             `json:"total_opening_minor"`
	TotalDebitMinor    int64             `json:"total_debit_minor"`
	TotalCreditMinor   int64             `json:"total_credit_minor"`
	TotalClosingDebit  int64             `json:"total_closing_debit_minor"`
	TotalClosingCredit int64             `json:"total_closing_credit_minor"`
	Balanced           bool              `json:"balanced"`
}

// TrialBalance returns one period's balances. Empty periodID picks the
// latest period; no periods at all returns an empty (zeroed) statement.
func (s *Service) TrialBalance(ctx context.Context, periodID string) (TrialBalance, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return TrialBalance{}, err
	}
	if err := s.ready(); err != nil {
		return TrialBalance{}, err
	}
	var p Period
	if periodID == "" {
		row := s.db.QueryRowContext(ctx,
			`SELECT `+periodColumns+` FROM accounting_periods
			 WHERE tenant_id = $1 ORDER BY start_date DESC LIMIT 1`, tenant)
		if err := scanPeriod(row, &p); err == sql.ErrNoRows {
			return TrialBalance{Balanced: true}, nil
		} else if err != nil {
			return TrialBalance{}, err
		}
	} else {
		row := s.db.QueryRowContext(ctx,
			`SELECT `+periodColumns+` FROM accounting_periods WHERE tenant_id = $1 AND id = $2`, tenant, periodID)
		if err := scanPeriod(row, &p); err == sql.ErrNoRows {
			return TrialBalance{}, ErrNotFound
		} else if err != nil {
			return TrialBalance{}, err
		}
	}
	tb := TrialBalance{Period: &p, AsOf: p.EndDate}
	rows, err := s.db.QueryContext(ctx,
		`SELECT ab.account_id, ah.code, ah.name, ah.account_type, ah.normal_balance,
		        ab.opening_minor, ab.debit_minor, ab.credit_minor, ab.closing_minor
		 FROM account_balances ab
		 JOIN account_heads ah ON ah.id = ab.account_id
		 WHERE ab.tenant_id = $1 AND ab.period_id = $2
		 ORDER BY ah.code`, tenant, p.ID)
	if err != nil {
		return TrialBalance{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r TrialBalanceRow
		if err := rows.Scan(&r.AccountID, &r.Code, &r.Name, &r.AccountType, &r.NormalBalance,
			&r.OpeningMinor, &r.DebitMinor, &r.CreditMinor, &r.ClosingMinor); err != nil {
			return TrialBalance{}, err
		}
		if r.ClosingMinor >= 0 {
			r.ClosingDebitMinor = r.ClosingMinor
		} else {
			r.ClosingCreditMinor = -r.ClosingMinor
		}
		tb.Rows = append(tb.Rows, r)
		tb.TotalOpeningMinor += r.OpeningMinor
		tb.TotalDebitMinor += r.DebitMinor
		tb.TotalCreditMinor += r.CreditMinor
		tb.TotalClosingDebit += r.ClosingDebitMinor
		tb.TotalClosingCredit += r.ClosingCreditMinor
	}
	if err := rows.Err(); err != nil {
		return TrialBalance{}, err
	}
	tb.Balanced = tb.TotalDebitMinor == tb.TotalCreditMinor
	return tb, nil
}

// LedgerLine is one posted leg in an account drill-down.
type LedgerLine struct {
	EntryDate    string `json:"entry_date"`
	VoucherID    string `json:"voucher_id"`
	VoucherNo    string `json:"voucher_no"`
	VoucherType  string `json:"voucher_type"`
	Memo         string `json:"memo"`
	DebitMinor   int64  `json:"debit_minor"`
	CreditMinor  int64  `json:"credit_minor"`
	RunningMinor int64  `json:"running_minor"` // debit-positive
}

// AccountLedger is the account statement between two dates.
type AccountLedger struct {
	Account      AccountHead  `json:"account"`
	From         string       `json:"from"`
	To           string       `json:"to"`
	OpeningMinor int64        `json:"opening_minor"`
	Lines        []LedgerLine `json:"lines"`
	ClosingMinor int64        `json:"closing_minor"`
}

// AccountLedger returns an account's posted lines. The account is resolved
// tenant-scoped, so another tenant's id is ErrNotFound (handler: 404).
func (s *Service) AccountLedger(ctx context.Context, accountID, from, to string) (AccountLedger, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return AccountLedger{}, err
	}
	account, err := s.GetAccount(ctx, accountID)
	if err != nil {
		return AccountLedger{}, err
	}
	fromDate, toDate := "", ""
	if from != "" {
		if fromDate, err = normalizeDate(from); err != nil {
			return AccountLedger{}, err
		}
	}
	if to != "" {
		if toDate, err = normalizeDate(to); err != nil {
			return AccountLedger{}, err
		}
	}
	led := AccountLedger{Account: account, From: fromDate, To: toDate}
	if fromDate != "" {
		if err := s.db.QueryRowContext(ctx,
			`SELECT COALESCE(SUM(CASE WHEN ml.direction = 'debit' THEN ml.amount_minor
			                          ELSE -ml.amount_minor END), 0)
			 FROM money_ledger ml JOIN journal_vouchers jv ON jv.id = ml.voucher_id
			 WHERE ml.tenant_id = $1 AND ml.account_id = $2 AND jv.entry_date < $3`,
			tenant, accountID, fromDate).Scan(&led.OpeningMinor); err != nil {
			return AccountLedger{}, err
		}
	}
	query := `SELECT jv.entry_date, jv.id, jv.voucher_no, jv.voucher_type, COALESCE(ml.memo,''),
	                 ml.direction, ml.amount_minor
	          FROM money_ledger ml JOIN journal_vouchers jv ON jv.id = ml.voucher_id
	          WHERE ml.tenant_id = $1 AND ml.account_id = $2`
	args := []any{tenant, accountID}
	if fromDate != "" {
		query += fmt.Sprintf(" AND jv.entry_date >= $%d", len(args)+1)
		args = append(args, fromDate)
	}
	if toDate != "" {
		query += fmt.Sprintf(" AND jv.entry_date <= $%d", len(args)+1)
		args = append(args, toDate)
	}
	query += " ORDER BY jv.entry_date, jv.created_at, ml.line_no"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return AccountLedger{}, err
	}
	defer rows.Close()
	running := led.OpeningMinor
	for rows.Next() {
		var (
			l         LedgerLine
			entry     any
			direction string
			amount    int64
		)
		if err := rows.Scan(&entry, &l.VoucherID, &l.VoucherNo, &l.VoucherType,
			&l.Memo, &direction, &amount); err != nil {
			return AccountLedger{}, err
		}
		l.EntryDate = dateString(entry)
		if direction == "debit" {
			l.DebitMinor = amount
		} else {
			l.CreditMinor = amount
		}
		running += l.DebitMinor - l.CreditMinor
		l.RunningMinor = running
		led.Lines = append(led.Lines, l)
	}
	if err := rows.Err(); err != nil {
		return AccountLedger{}, err
	}
	led.ClosingMinor = running
	return led, nil
}
