package accounting

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/repository"
)

// Voucher types mirror the CHECK constraint on journal_vouchers.
const (
	VoucherJournal  = "journal"
	VoucherReceipt  = "receipt"
	VoucherPayment  = "payment"
	VoucherContra   = "contra"
	VoucherSales    = "sales"
	VoucherPurchase = "purchase"
	VoucherReversal = "reversal"
)

// Voucher statuses.
const (
	StatusDraft  = "draft"
	StatusPosted = "posted"
	StatusVoid   = "void"
)

var validVoucherTypes = map[string]bool{
	VoucherJournal: true, VoucherReceipt: true, VoucherPayment: true,
	VoucherContra: true, VoucherSales: true, VoucherPurchase: true, VoucherReversal: true,
}

var voucherPrefix = map[string]string{
	VoucherJournal: "JV", VoucherReceipt: "RV", VoucherPayment: "PV",
	VoucherContra: "CV", VoucherSales: "SV", VoucherPurchase: "PUR", VoucherReversal: "REV",
}

// VoucherLine is one debit or credit leg. Exactly one of DebitMinor /
// CreditMinor is positive.
type VoucherLine struct {
	AccountID      string `json:"account_id"`
	DebitMinor     int64  `json:"debit_minor"`
	CreditMinor    int64  `json:"credit_minor"`
	Memo           string `json:"memo"`
	CostCenterType string `json:"cost_center_type,omitempty"`
	CostCenterID   string `json:"cost_center_id,omitempty"`
}

// PostVoucherInput is a manual or automatic voucher. When SourceTable and
// SourceID are set, posting is idempotent per source document.
type PostVoucherInput struct {
	VoucherType string        `json:"voucher_type"`
	EntryDate   string        `json:"entry_date"`
	SourceTable string        `json:"source_table"`
	SourceID    string        `json:"source_id"`
	PostedBy    string        `json:"posted_by"`
	Memo        string        `json:"memo"`
	Lines       []VoucherLine `json:"lines"`
}

// Voucher is the stored header plus its lines.
type Voucher struct {
	ID            string        `json:"id"`
	TenantID      string        `json:"tenant_id"`
	VoucherNo     string        `json:"voucher_no"`
	VoucherType   string        `json:"voucher_type"`
	SourceTable   string        `json:"source_table,omitempty"`
	SourceID      string        `json:"source_id,omitempty"`
	EntryDate     string        `json:"entry_date"`
	PeriodID      string        `json:"period_id"`
	Status        string        `json:"status"`
	PostedBy      string        `json:"posted_by,omitempty"`
	Memo          string        `json:"memo,omitempty"`
	Lines         []VoucherLine `json:"lines"`
	AlreadyPosted bool          `json:"already_posted,omitempty"`
}

// PostVoucher validates a voucher (balanced legs, postable accounts, open
// period) and posts it atomically: header, money_ledger lines and
// account_balances are all written in one transaction.
func (s *Service) PostVoucher(ctx context.Context, in PostVoucherInput) (Voucher, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return Voucher{}, err
	}
	if err := validateVoucherLines(in.Lines); err != nil {
		return Voucher{}, err
	}
	var out Voucher
	err = s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		v, err := s.postVoucherTx(ctx, tx, tenant, in)
		if err != nil {
			return err
		}
		out = v
		return nil
	})
	if err != nil && in.SourceTable != "" && in.SourceID != "" && isUniqueViolation(err) &&
		repository.TxFromContext(ctx) == nil {
		// A concurrent post won the source-document race and 00228's partial
		// unique index rejected ours. The failed tx is rolled back, so read
		// the winner in a fresh one and return it instead of double posting.
		if existing, ferr := s.findVoucherBySource(ctx, tenant, in.SourceTable, in.SourceID); ferr == nil && existing != nil {
			existing.AlreadyPosted = true
			return *existing, nil
		}
	}
	return out, err
}

// findVoucherBySource runs the source-document lookup outside a failed
// transaction (Postgres aborts one after a unique violation).
func (s *Service) findVoucherBySource(ctx context.Context, tenant, table, id string) (*Voucher, error) {
	var v *Voucher
	err := s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		existing, err := findVoucherBySourceTx(ctx, tx, tenant, table, id)
		v = existing
		return err
	})
	return v, err
}

func validateVoucherLines(lines []VoucherLine) error {
	if len(lines) < 2 {
		return fmt.Errorf("%w: at least two lines are required", ErrInvalid)
	}
	var debit, credit int64
	for i, l := range lines {
		if strings.TrimSpace(l.AccountID) == "" {
			return fmt.Errorf("%w: line %d has no account", ErrInvalid, i+1)
		}
		if l.DebitMinor < 0 || l.CreditMinor < 0 {
			return fmt.Errorf("%w: line %d has a negative amount", ErrInvalid, i+1)
		}
		if (l.DebitMinor > 0) == (l.CreditMinor > 0) {
			return fmt.Errorf("%w: line %d needs exactly one of debit or credit", ErrInvalid, i+1)
		}
		debit += l.DebitMinor
		credit += l.CreditMinor
	}
	if debit == 0 || credit == 0 {
		return fmt.Errorf("%w: amounts must be positive", ErrInvalid)
	}
	if debit != credit {
		return fmt.Errorf("%w: debit %d != credit %d", ErrUnbalanced, debit, credit)
	}
	return nil
}

// postVoucherTx is the shared posting engine used by manual vouchers, the
// automatic poster and period closing. Caller owns the transaction.
func (s *Service) postVoucherTx(ctx context.Context, tx *sql.Tx, tenant string, in PostVoucherInput) (Voucher, error) {
	if err := validateVoucherLines(in.Lines); err != nil {
		return Voucher{}, err
	}
	entryDate, err := normalizeDate(in.EntryDate)
	if err != nil {
		return Voucher{}, err
	}
	vType := strings.TrimSpace(in.VoucherType)
	if vType == "" {
		vType = VoucherJournal
	}
	if !validVoucherTypes[vType] {
		return Voucher{}, fmt.Errorf("%w: bad voucher_type %q", ErrInvalid, vType)
	}

	// Idempotency: one live voucher per source document. Checked before the
	// period check so replaying an old event into a closed period is a no-op.
	if in.SourceTable != "" && in.SourceID != "" {
		existing, err := findVoucherBySourceTx(ctx, tx, tenant, in.SourceTable, in.SourceID)
		if err != nil {
			return Voucher{}, err
		}
		if existing != nil {
			existing.AlreadyPosted = true
			return *existing, nil
		}
	}

	period, err := ensurePeriodTx(ctx, tx, tenant, entryDate)
	if err != nil {
		return Voucher{}, err
	}

	if err := validatePostableTx(ctx, tx, tenant, in.Lines); err != nil {
		return Voucher{}, err
	}

	prefix := voucherPrefix[vType]
	for attempt := 0; attempt < 5; attempt++ {
		no, err := nextVoucherNoTx(ctx, tx, tenant, prefix, period.PeriodKey)
		if err != nil {
			return Voucher{}, err
		}
		id := uuid.NewString()
		res, err := tx.ExecContext(ctx,
			`INSERT INTO journal_vouchers
				(id, tenant_id, voucher_no, voucher_type, source_table, source_id,
				 entry_date, period_id, status, posted_at, posted_by)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'posted',CURRENT_TIMESTAMP,$9)
			 ON CONFLICT (tenant_id, voucher_no) DO NOTHING`,
			id, tenant, no, vType, nullable(in.SourceTable), nullable(in.SourceID),
			entryDate, period.ID, nullable(in.PostedBy))
		if err != nil {
			return Voucher{}, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // voucher_no raced; retry with the next sequence
		}
		if err := insertVoucherLinesTx(ctx, tx, tenant, id, in); err != nil {
			return Voucher{}, err
		}
		if err := upsertBalancesTx(ctx, tx, tenant, period.ID, in.Lines); err != nil {
			return Voucher{}, err
		}
		v, err := loadVoucherTx(ctx, tx, tenant, id)
		if err != nil {
			return Voucher{}, err
		}
		v.Memo = in.Memo
		return v, nil
	}
	return Voucher{}, fmt.Errorf("%w: could not allocate voucher number", ErrConflict)
}

// ensurePeriodTx resolves the period covering date, auto-opening the
// calendar month on first use. A closed period rejects the posting.
func ensurePeriodTx(ctx context.Context, tx *sql.Tx, tenant, date string) (Period, error) {
	var p Period
	row := tx.QueryRowContext(ctx,
		`SELECT id, tenant_id, period_key, start_date, end_date, status
		 FROM accounting_periods
		 WHERE tenant_id = $1 AND start_date <= $2 AND end_date >= $2
		 ORDER BY start_date LIMIT 1`, tenant, date)
	err := scanPeriod(row, &p)
	if err == sql.ErrNoRows {
		t, perr := time.Parse(dateLayout, date)
		if perr != nil {
			return Period{}, perr
		}
		key := t.Format("2006-01")
		start := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC).Format(dateLayout)
		end := time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Format(dateLayout)
		_, ierr := tx.ExecContext(ctx,
			`INSERT INTO accounting_periods (id, tenant_id, period_key, start_date, end_date, status)
			 VALUES ($1,$2,$3,$4,$5,'open')
			 ON CONFLICT (tenant_id, period_key) DO NOTHING`,
			uuid.NewString(), tenant, key, start, end)
		if ierr != nil {
			return Period{}, ierr
		}
		row = tx.QueryRowContext(ctx,
			`SELECT id, tenant_id, period_key, start_date, end_date, status
			 FROM accounting_periods WHERE tenant_id = $1 AND period_key = $2`, tenant, key)
		err = scanPeriod(row, &p)
	}
	if err != nil {
		return Period{}, err
	}
	if p.Status == "closed" {
		return Period{}, fmt.Errorf("%w: %s", ErrPeriodClosed, p.PeriodKey)
	}
	return p, nil
}

func validatePostableTx(ctx context.Context, tx *sql.Tx, tenant string, lines []VoucherLine) error {
	seen := map[string]bool{}
	for _, l := range lines {
		if seen[l.AccountID] {
			continue
		}
		seen[l.AccountID] = true
		var active, postable bool
		err := tx.QueryRowContext(ctx,
			`SELECT is_active, is_postable FROM account_heads WHERE tenant_id = $1 AND id = $2`,
			tenant, l.AccountID).Scan(&active, &postable)
		if err == sql.ErrNoRows {
			return fmt.Errorf("%w: account %s", ErrNotFound, l.AccountID)
		}
		if err != nil {
			return err
		}
		if !active {
			return fmt.Errorf("%w: account %s", ErrInactive, l.AccountID)
		}
		if !postable {
			return fmt.Errorf("%w: account %s", ErrNotPostable, l.AccountID)
		}
	}
	return nil
}

// insertVoucherLinesTx mirrors each voucher leg into the append-only
// money_ledger, linked by voucher_id + line_no.
func insertVoucherLinesTx(ctx context.Context, tx *sql.Tx, tenant, voucherID string, in PostVoucherInput) error {
	txnType := ledgerTxnTypeFor(in.VoucherType)
	refTable := in.SourceTable
	refID := in.SourceID
	if refTable == "" || refID == "" {
		refTable, refID = "journal_vouchers", voucherID
	}
	for i, l := range in.Lines {
		direction, amount := "debit", l.DebitMinor
		if l.CreditMinor > 0 {
			direction, amount = "credit", l.CreditMinor
		}
		memo := l.Memo
		if memo == "" {
			memo = in.Memo
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO money_ledger
				(id, tenant_id, txn_type, ref_table, ref_id, direction, amount_minor,
				 currency, memo, created_by, voucher_id, account_id, line_no,
				 cost_center_type, cost_center_id)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,'INR',$8,$9,$10,$11,$12,$13,$14)`,
			uuid.NewString(), tenant, txnType, refTable, refID, direction, amount,
			memo, nullable(in.PostedBy), voucherID, l.AccountID, i+1,
			nullable(l.CostCenterType), nullable(l.CostCenterID))
		if err != nil {
			return fmt.Errorf("accounting: insert ledger line: %w", err)
		}
	}
	return nil
}

// ledgerTxnTypeFor maps a voucher type onto money_ledger's narrower
// txn_type CHECK whitelist (00097).
func ledgerTxnTypeFor(voucherType string) string {
	switch voucherType {
	case VoucherSales:
		return "invoice_generated"
	case VoucherReceipt, VoucherPayment:
		return "payment_recorded"
	case VoucherPurchase:
		return "kharcha_approved"
	default:
		return "adjustment"
	}
}

// upsertBalancesTx maintains account_balances: opening + debit - credit =
// closing, exactly the DB CHECK. Lines are aggregated per account first.
func upsertBalancesTx(ctx context.Context, tx *sql.Tx, tenant, periodID string, lines []VoucherLine) error {
	type agg struct{ debit, credit int64 }
	perAccount := map[string]*agg{}
	order := make([]string, 0, len(lines))
	for _, l := range lines {
		a, ok := perAccount[l.AccountID]
		if !ok {
			a = &agg{}
			perAccount[l.AccountID] = a
			order = append(order, l.AccountID)
		}
		a.debit += l.DebitMinor
		a.credit += l.CreditMinor
	}
	for _, accountID := range order {
		a := perAccount[accountID]
		_, err := tx.ExecContext(ctx,
			`INSERT INTO account_balances
				(tenant_id, account_id, period_id, opening_minor, debit_minor, credit_minor, closing_minor)
			 VALUES ($1,$2,$3,0,$4,$5,CAST($4 AS INTEGER)-CAST($5 AS INTEGER))
			 ON CONFLICT (tenant_id, account_id, period_id) DO UPDATE SET
				debit_minor   = account_balances.debit_minor + excluded.debit_minor,
				credit_minor  = account_balances.credit_minor + excluded.credit_minor,
				closing_minor = account_balances.opening_minor
				              + (account_balances.debit_minor + excluded.debit_minor)
				              - (account_balances.credit_minor + excluded.credit_minor),
				updated_at    = CURRENT_TIMESTAMP`,
			tenant, accountID, periodID, a.debit, a.credit)
		if err != nil {
			return fmt.Errorf("accounting: upsert balance: %w", err)
		}
	}
	return nil
}

func nextVoucherNoTx(ctx context.Context, tx *sql.Tx, tenant, prefix, periodKey string) (string, error) {
	like := prefix + "/" + periodKey + "/%"
	var maxNo sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT MAX(voucher_no) FROM journal_vouchers WHERE tenant_id = $1 AND voucher_no LIKE $2`,
		tenant, like).Scan(&maxNo); err != nil {
		return "", err
	}
	seq := 1
	if maxNo.Valid {
		if i := strings.LastIndex(maxNo.String, "/"); i >= 0 {
			var n int
			if _, err := fmt.Sscanf(maxNo.String[i+1:], "%d", &n); err == nil {
				seq = n + 1
			}
		}
	}
	return fmt.Sprintf("%s/%s/%04d", prefix, periodKey, seq), nil
}

func findVoucherBySourceTx(ctx context.Context, tx *sql.Tx, tenant, sourceTable, sourceID string) (*Voucher, error) {
	var id string
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM journal_vouchers
		 WHERE tenant_id = $1 AND source_table = $2 AND source_id = $3 AND status <> 'void'
		 ORDER BY created_at LIMIT 1`, tenant, sourceTable, sourceID).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, err := loadVoucherTx(ctx, tx, tenant, id)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func loadVoucherTx(ctx context.Context, tx *sql.Tx, tenant, id string) (Voucher, error) {
	var (
		v                     Voucher
		sourceTable, sourceID sql.NullString
		entryDate             any
		periodID              sql.NullString
		postedBy              sql.NullString
		postedAt              sql.NullString
	)
	err := tx.QueryRowContext(ctx,
		`SELECT id, tenant_id, voucher_no, voucher_type, source_table, source_id,
		        entry_date, period_id, status, posted_at, posted_by
		 FROM journal_vouchers WHERE tenant_id = $1 AND id = $2`, tenant, id).
		Scan(&v.ID, &v.TenantID, &v.VoucherNo, &v.VoucherType, &sourceTable, &sourceID,
			&entryDate, &periodID, &v.Status, &postedAt, &postedBy)
	if err == sql.ErrNoRows {
		return Voucher{}, ErrNotFound
	}
	if err != nil {
		return Voucher{}, err
	}
	v.SourceTable, v.SourceID = sourceTable.String, sourceID.String
	v.EntryDate = dateString(entryDate)
	v.PeriodID = periodID.String
	v.PostedBy = postedBy.String

	rows, err := tx.QueryContext(ctx,
		`SELECT account_id, direction, amount_minor, COALESCE(memo, ''),
		        COALESCE(cost_center_type, ''), COALESCE(cost_center_id, '')
		 FROM money_ledger WHERE voucher_id = $1 ORDER BY line_no`, id)
	if err != nil {
		return Voucher{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			l         VoucherLine
			direction string
			amount    int64
		)
		if err := rows.Scan(&l.AccountID, &direction, &amount, &l.Memo,
			&l.CostCenterType, &l.CostCenterID); err != nil {
			return Voucher{}, err
		}
		if direction == "debit" {
			l.DebitMinor = amount
		} else {
			l.CreditMinor = amount
		}
		v.Lines = append(v.Lines, l)
	}
	return v, rows.Err()
}

// ListVouchers returns recent vouchers for the tenant (header only).
func (s *Service) ListVouchers(ctx context.Context, limit int) ([]Voucher, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.ready(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, voucher_no, voucher_type, COALESCE(source_table,''), COALESCE(source_id,''),
		        entry_date, COALESCE(period_id,''), status
		 FROM journal_vouchers WHERE tenant_id = $1
		 ORDER BY created_at DESC LIMIT $2`, tenant, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Voucher
	for rows.Next() {
		var (
			v          Voucher
			entry, per any
		)
		if err := rows.Scan(&v.ID, &v.VoucherNo, &v.VoucherType, &v.SourceTable, &v.SourceID,
			&entry, &per, &v.Status); err != nil {
			return nil, err
		}
		v.TenantID = tenant
		v.EntryDate = dateString(entry)
		v.PeriodID = dateString(per)
		out = append(out, v)
	}
	return out, rows.Err()
}
