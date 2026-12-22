package accounting

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// PostingEvent is the minimal fact the poster needs from a business event.
// AmountMinor is always positive paise; the poster decides the sides.
type PostingEvent struct {
	ID          string // source row id (payment, invoice, ...)
	Date        string // YYYY-MM-DD; empty = today
	AmountMinor int64
	Reference   string // related document (invoice no, driver, ...)
	Memo        string
	CreatedBy   string
}

// Event type keys used by accounting_gl_rule.event_type overrides.
const (
	EventInvoiceGenerated   = "InvoiceGenerated"
	EventPaymentRecorded    = "PaymentRecorded"
	EventCreditNoteIssued   = "CreditNoteIssued"
	EventKharchaApproved    = "KharchaApproved"
	EventSettlementRecorded = "SettlementRecorded"
)

// Poster records existing business events into the journal. Every method is
// idempotent per source document and never partially posts: a failure leaves
// no voucher behind.
type Poster struct{ svc *Service }

// Poster returns the event poster for this service.
func (s *Service) Poster() *Poster { return &Poster{svc: s} }

// InvoiceGenerated: Dr Accounts Receivable / Cr Service Revenue.
func (p *Poster) InvoiceGenerated(ctx context.Context, ev PostingEvent) error {
	return p.post(ctx, VoucherSales, "invoices", EventInvoiceGenerated,
		CodeAccountsReceivable, CodeServiceRevenue, ev)
}

// PaymentReceived: Dr Bank / Cr Accounts Receivable.
func (p *Poster) PaymentReceived(ctx context.Context, ev PostingEvent) error {
	return p.post(ctx, VoucherReceipt, "payments", EventPaymentRecorded,
		CodeBank, CodeAccountsReceivable, ev)
}

// CreditNoteIssued: Dr Service Revenue / Cr Accounts Receivable.
func (p *Poster) CreditNoteIssued(ctx context.Context, ev PostingEvent) error {
	return p.post(ctx, VoucherJournal, "credit_notes", EventCreditNoteIssued,
		CodeServiceRevenue, CodeAccountsReceivable, ev)
}

// KharchaApproved: Dr Kharcha expense / Cr Accounts Payable.
func (p *Poster) KharchaApproved(ctx context.Context, ev PostingEvent) error {
	return p.post(ctx, VoucherPurchase, "driver_expenses", EventKharchaApproved,
		CodeKharcha, CodeAccountsPayable, ev)
}

// SettlementRecorded: Dr Driver Payout / Cr Bank.
func (p *Poster) SettlementRecorded(ctx context.Context, ev PostingEvent) error {
	return p.post(ctx, VoucherPayment, "driver_settlements", EventSettlementRecorded,
		CodeDriverPayout, CodeBank, ev)
}

// post resolves the two accounts (tenant GL rule override, else the default
// chart code) and posts one balanced voucher.
func (p *Poster) post(ctx context.Context, voucherType, sourceTable, eventType, debitCode, creditCode string, ev PostingEvent) error {
	if p == nil || p.svc == nil {
		return nil
	}
	if ev.AmountMinor <= 0 {
		return nil
	}
	if strings.TrimSpace(ev.ID) == "" {
		return fmt.Errorf("%w: posting event needs a source id", ErrInvalid)
	}
	date, err := normalizeDate(ev.Date)
	if err != nil {
		return err
	}
	return p.svc.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		tenant, err := tenantOf(ctx)
		if err != nil {
			return err
		}
		if err := ensureDefaultChartTx(ctx, tx, tenant); err != nil {
			return err
		}
		debit, err := resolveRuleAccountTx(ctx, tx, tenant, eventType, "debit", debitCode)
		if err != nil {
			return err
		}
		credit, err := resolveRuleAccountTx(ctx, tx, tenant, eventType, "credit", creditCode)
		if err != nil {
			return err
		}
		memo := ev.Memo
		if memo == "" {
			memo = eventType + " " + ev.Reference
		}
		_, err = p.svc.postVoucherTx(ctx, tx, tenant, PostVoucherInput{
			VoucherType: voucherType,
			EntryDate:   date,
			SourceTable: sourceTable,
			SourceID:    ev.ID,
			PostedBy:    ev.CreatedBy,
			Memo:        memo,
			Lines: []VoucherLine{
				{AccountID: debit, DebitMinor: ev.AmountMinor, Memo: memo},
				{AccountID: credit, CreditMinor: ev.AmountMinor, Memo: memo},
			},
		})
		return err
	})
}

// resolveRuleAccountTx prefers a tenant-level accounting_gl_rule mapping for
// the event, then falls back to the starter chart code.
func resolveRuleAccountTx(ctx context.Context, tx *sql.Tx, tenant, eventType, side, fallbackCode string) (string, error) {
	var debit, credit sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT debit_account_id, credit_account_id FROM accounting_gl_rule
		 WHERE tenant_id = $1 AND event_type = $2
		 ORDER BY priority DESC LIMIT 1`, tenant, eventType).Scan(&debit, &credit)
	if err != nil && err != sql.ErrNoRows {
		return "", err
	}
	rule := debit
	if side == "credit" {
		rule = credit
	}
	if rule.Valid && rule.String != "" {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM account_heads WHERE tenant_id = $1 AND id = $2 AND is_active = 1`,
			tenant, rule.String).Scan(&exists); err != nil {
			return "", err
		}
		if exists > 0 {
			return rule.String, nil
		}
	}
	return accountIDByCodeTx(ctx, tx, tenant, fallbackCode)
}
