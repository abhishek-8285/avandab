package accounting

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Period is one accounting window (usually a calendar month).
type Period struct {
	ID        string `json:"id"`
	TenantID  string `json:"tenant_id"`
	PeriodKey string `json:"period_key"`
	StartDate string `json:"start_date"`
	EndDate   string `json:"end_date"`
	Status    string `json:"status"`
	ClosedAt  string `json:"closed_at,omitempty"`
	ClosedBy  string `json:"closed_by,omitempty"`
}

const periodColumns = `id, tenant_id, period_key, start_date, end_date, status`

func scanPeriod(row interface{ Scan(...any) error }, p *Period) error {
	var start, end any
	if err := row.Scan(&p.ID, &p.TenantID, &p.PeriodKey, &start, &end, &p.Status); err != nil {
		return err
	}
	p.StartDate, p.EndDate = dateString(start), dateString(end)
	return nil
}

// CreatePeriod opens a period. Overlapping windows are rejected so a date
// can never resolve to two periods.
func (s *Service) CreatePeriod(ctx context.Context, startDate, endDate string) (Period, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return Period{}, err
	}
	start, err := normalizeDate(startDate)
	if err != nil {
		return Period{}, err
	}
	end, err := normalizeDate(endDate)
	if err != nil {
		return Period{}, err
	}
	if end < start {
		return Period{}, fmt.Errorf("%w: end_date before start_date", ErrInvalid)
	}
	key := start[:7]
	var p Period
	err = s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var overlap int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM accounting_periods
			 WHERE tenant_id = $1 AND start_date <= $2 AND end_date >= $3`,
			tenant, end, start).Scan(&overlap); err != nil {
			return err
		}
		if overlap > 0 {
			return fmt.Errorf("%w: period overlaps an existing window", ErrConflict)
		}
		id := uuid.NewString()
		_, err := tx.ExecContext(ctx,
			`INSERT INTO accounting_periods (id, tenant_id, period_key, start_date, end_date, status)
			 VALUES ($1,$2,$3,$4,$5,'open')`, id, tenant, key, start, end)
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: period %s", ErrConflict, key)
			}
			return err
		}
		row := tx.QueryRowContext(ctx,
			`SELECT `+periodColumns+` FROM accounting_periods WHERE tenant_id = $1 AND id = $2`, tenant, id)
		return scanPeriod(row, &p)
	})
	return p, err
}

// ListPeriods returns periods newest first.
func (s *Service) ListPeriods(ctx context.Context) ([]Period, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.ready(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+periodColumns+` FROM accounting_periods
		 WHERE tenant_id = $1 ORDER BY start_date DESC`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Period
	for rows.Next() {
		var p Period
		if err := scanPeriod(rows, &p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPeriod returns one period for the caller's tenant.
func (s *Service) GetPeriod(ctx context.Context, id string) (Period, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return Period{}, err
	}
	if err := s.ready(); err != nil {
		return Period{}, err
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+periodColumns+` FROM accounting_periods WHERE tenant_id = $1 AND id = $2`, tenant, id)
	var p Period
	err = scanPeriod(row, &p)
	if err == sql.ErrNoRows {
		return Period{}, ErrNotFound
	}
	return p, err
}

// CloseResult reports what a period close did.
type CloseResult struct {
	Period           Period `json:"period"`
	NextPeriod       Period `json:"next_period"`
	ClosingVoucherID string `json:"closing_voucher_id,omitempty"`
	NetProfitMinor   int64  `json:"net_profit_minor"`
}

// ClosePeriod posts the closing entry (zero every P&L head into retained
// earnings), locks the period and seeds the next period's opening balances.
// Idempotent in the sense that a closed period is never closed twice.
func (s *Service) ClosePeriod(ctx context.Context, periodID, closedBy string) (CloseResult, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return CloseResult{}, err
	}
	var res CloseResult
	err = s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var p Period
		row := tx.QueryRowContext(ctx,
			`SELECT `+periodColumns+` FROM accounting_periods WHERE tenant_id = $1 AND id = $2`, tenant, periodID)
		if err := scanPeriod(row, &p); err != nil {
			if err == sql.ErrNoRows {
				return ErrNotFound
			}
			return err
		}
		if p.Status == "closed" {
			return fmt.Errorf("%w: %s", ErrPeriodClosed, p.PeriodKey)
		}

		end, err := time.Parse(dateLayout, p.EndDate)
		if err != nil {
			return err
		}
		nextStart := end.AddDate(0, 0, 1)
		nextEnd := time.Date(nextStart.Year(), nextStart.Month()+1, 0, 0, 0, 0, 0, time.UTC)
		nextKey := nextStart.Format("2006-01")

		// Close in order: closing a later period first would post its closing
		// entry against books whose earlier periods are still open.
		var priorOpen int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM accounting_periods
			 WHERE tenant_id = $1 AND start_date < $2 AND status <> 'closed'`,
			tenant, p.StartDate).Scan(&priorOpen); err != nil {
			return err
		}
		if priorOpen > 0 {
			return fmt.Errorf("%w: close earlier periods before %s", ErrPeriodOrder, p.PeriodKey)
		}
		// The next period receives the carry-forward: never mutate closed books.
		var nextStatus string
		switch err := tx.QueryRowContext(ctx,
			`SELECT status FROM accounting_periods WHERE tenant_id = $1 AND period_key = $2`,
			tenant, nextKey).Scan(&nextStatus); {
		case err == sql.ErrNoRows:
		case err != nil:
			return err
		case nextStatus == "closed":
			return fmt.Errorf("%w: next period %s is already closed", ErrPeriodOrder, nextKey)
		}

		if err := ensureDefaultChartTx(ctx, tx, tenant); err != nil {
			return err
		}

		// Zero the P&L heads: each account's closing balance becomes a
		// contra line; the net goes to retained earnings.
		type plRow struct {
			id   string
			code string
			bal  int64
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT ah.id, ah.code, ab.closing_minor
			 FROM account_balances ab
			 JOIN account_heads ah ON ah.id = ab.account_id
			 WHERE ab.tenant_id = $1 AND ab.period_id = $2
			   AND ah.account_type IN ('income','expense') AND ab.closing_minor <> 0
			 ORDER BY ah.code`, tenant, p.ID)
		if err != nil {
			return err
		}
		var pl []plRow
		for rows.Next() {
			var r plRow
			if err := rows.Scan(&r.id, &r.code, &r.bal); err != nil {
				rows.Close()
				return err
			}
			pl = append(pl, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		var debitPL, creditPL int64 // P&L legs: debit of income, credit of expense
		var lines []VoucherLine
		for _, r := range pl {
			if r.bal > 0 { // expense (debit balance): credit it away
				lines = append(lines, VoucherLine{AccountID: r.id, CreditMinor: r.bal, Memo: "period close " + p.PeriodKey})
				creditPL += r.bal
			} else { // income (credit balance): debit it away
				lines = append(lines, VoucherLine{AccountID: r.id, DebitMinor: -r.bal, Memo: "period close " + p.PeriodKey})
				debitPL += -r.bal
			}
		}
		if len(lines) > 0 {
			retainedID, err := accountIDByCodeTx(ctx, tx, tenant, CodeRetainedEarnings)
			if err != nil {
				return err
			}
			net := debitPL - creditPL // positive = profit
			if net > 0 {
				lines = append(lines, VoucherLine{AccountID: retainedID, CreditMinor: net, Memo: "retained earnings " + p.PeriodKey})
			} else if net < 0 {
				lines = append(lines, VoucherLine{AccountID: retainedID, DebitMinor: -net, Memo: "retained earnings " + p.PeriodKey})
			}
			res.NetProfitMinor = net
			v, err := s.postVoucherTx(ctx, tx, tenant, PostVoucherInput{
				VoucherType: VoucherJournal,
				EntryDate:   p.EndDate,
				SourceTable: "accounting_periods",
				SourceID:    p.ID,
				PostedBy:    closedBy,
				Memo:        "Close period " + p.PeriodKey,
				Lines:       lines,
			})
			if err != nil {
				return err
			}
			res.ClosingVoucherID = v.ID
		}

		closed, err := tx.ExecContext(ctx,
			`UPDATE accounting_periods
			 SET status = 'closed', closed_at = CURRENT_TIMESTAMP, closed_by = $1,
			     updated_at = CURRENT_TIMESTAMP
			 WHERE tenant_id = $2 AND id = $3 AND status = 'open'`, nullable(closedBy), tenant, p.ID)
		if err != nil {
			return err
		}
		if n, _ := closed.RowsAffected(); n == 0 {
			return fmt.Errorf("%w: %s", ErrPeriodClosed, p.PeriodKey)
		}
		p.Status = "closed"
		res.Period = p

		// Open the next calendar month and carry closing balances forward.
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO accounting_periods (id, tenant_id, period_key, start_date, end_date, status)
			 VALUES ($1,$2,$3,$4,$5,'open')
			 ON CONFLICT (tenant_id, period_key) DO NOTHING`,
			uuid.NewString(), tenant, nextKey, nextStart.Format(dateLayout), nextEnd.Format(dateLayout)); err != nil {
			return err
		}
		var np Period
		row = tx.QueryRowContext(ctx,
			`SELECT `+periodColumns+` FROM accounting_periods WHERE tenant_id = $1 AND period_key = $2`, tenant, nextKey)
		if err := scanPeriod(row, &np); err != nil {
			return err
		}
		res.NextPeriod = np

		accountRows, err := tx.QueryContext(ctx,
			`SELECT DISTINCT account_id FROM account_balances
			 WHERE tenant_id = $1 AND period_id IN ($2, $3)`, tenant, p.ID, np.ID)
		if err != nil {
			return err
		}
		var accountIDs []string
		for accountRows.Next() {
			var id string
			if err := accountRows.Scan(&id); err != nil {
				accountRows.Close()
				return err
			}
			accountIDs = append(accountIDs, id)
		}
		accountRows.Close()
		if err := accountRows.Err(); err != nil {
			return err
		}
		for _, accountID := range accountIDs {
			var opening int64
			err := tx.QueryRowContext(ctx,
				`SELECT COALESCE(closing_minor, 0) FROM account_balances
				 WHERE tenant_id = $1 AND account_id = $2 AND period_id = $3`,
				tenant, accountID, p.ID).Scan(&opening)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			_, err = tx.ExecContext(ctx,
				`INSERT INTO account_balances
					(tenant_id, account_id, period_id, opening_minor, debit_minor, credit_minor, closing_minor)
				 VALUES ($1,$2,$3,$4,0,0,$4)
				 ON CONFLICT (tenant_id, account_id, period_id) DO UPDATE SET
					opening_minor = excluded.opening_minor,
					closing_minor = excluded.opening_minor
					              + account_balances.debit_minor - account_balances.credit_minor,
					updated_at    = CURRENT_TIMESTAMP`,
				tenant, accountID, np.ID, opening)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}
