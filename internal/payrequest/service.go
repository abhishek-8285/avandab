// Package payrequest sends payment requests for invoices over email,
// WhatsApp and SMS. Every send is idempotent per invoice+channel+day and is
// delivered through comm_outbox, so provider retry/backoff stays in one
// place. Rows in payment_requests are the history/outcome ledger; a paid
// invoice resolves and cancels them.
package payrequest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/comm"
	"transport-app/internal/repository"
	"transport-app/internal/shared"
)

const (
	ChannelEmail    = "email"
	ChannelWhatsApp = "whatsapp"
	ChannelSMS      = "sms"

	TriggerManual    = "manual"
	TriggerBeforeDue = "before_due"
	TriggerOnDue     = "on_due"
	TriggerOverdue   = "overdue"

	TemplateName = "payment_request"
)

var (
	ErrTenantRequired  = errors.New("payrequest: tenant required")
	ErrInvoiceNotFound = errors.New("payrequest: invoice not found")
	ErrInvoicePaid     = errors.New("payrequest: invoice already paid")
	ErrChannel         = errors.New("payrequest: unknown channel")
	ErrNoRecipient     = errors.New("payrequest: customer has no address for this channel")
)

// Service is the payment-request ledger. All reads and writes carry the
// tenant from the context; an invoice id is never an authorization boundary.
type Service struct {
	db *sql.DB
}

func NewService(db *sql.DB) *Service { return &Service{db: db} }

// Request is one payment-request row plus the live outbox provider state.
type Request struct {
	ID            string     `json:"id"`
	InvoiceID     string     `json:"invoice_id"`
	Channel       string     `json:"channel"`
	Trigger       string     `json:"trigger"`
	Recipient     string     `json:"recipient"`
	Status        string     `json:"status"`
	ProviderState string     `json:"provider_state"`
	Outcome       string     `json:"outcome"`
	AmountMinor   int64      `json:"amount_minor"`
	DueDate       *time.Time `json:"due_date,omitempty"`
	OutboxID      string     `json:"outbox_id,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
}

// SendInput asks for one request. BaseURL is the customer-facing origin used
// to build the public /pay/{id} link; Now defaults to the current UTC time.
type SendInput struct {
	InvoiceID string
	Channel   string
	Trigger   string
	BaseURL   string
	Now       time.Time
}

// SendResult reports the row and whether an identical request already
// existed for that invoice+channel+day (the anti-spam path).
type SendResult struct {
	Request   Request `json:"request"`
	Duplicate bool    `json:"duplicate"`
}

type invoiceInfo struct {
	ID           string
	Number       string
	CustomerID   string
	CustomerName string
	Email        string
	Phone        string
	Total        float64
	Paid         float64
	Due          *time.Time
	PaymentState string
}

func (inv invoiceInfo) outstandingMinor() int64 {
	minor := shared.FloatToMoney(inv.Total, "INR").Amount - shared.FloatToMoney(inv.Paid, "INR").Amount
	if minor < 0 {
		return 0
	}
	return minor
}

func tenantFrom(ctx context.Context) (string, error) {
	t, err := shared.RequireTenantID(ctx)
	if err != nil {
		return "", ErrTenantRequired
	}
	return string(t), nil
}

func parseTime(ns sql.NullString) *time.Time {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil
	}
	s := strings.TrimSpace(ns.String)
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}

func timeOrZero(ns sql.NullString) time.Time {
	if t := parseTime(ns); t != nil {
		return *t
	}
	return time.Time{}
}

const invoiceSelect = `SELECT i.id, i.invoice_number, i.customer_id,
		COALESCE(c.name, ''), COALESCE(c.email, ''), COALESCE(c.phone, ''),
		i.total, COALESCE(i.paid_amount, 0), i.due_date, i.payment_status
	FROM invoices i
	LEFT JOIN customers c ON c.id = i.customer_id AND c.tenant_id = i.tenant_id
	WHERE i.id = $1 AND i.tenant_id = $2`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanInvoice(sc rowScanner) (invoiceInfo, error) {
	var (
		inv invoiceInfo
		name,
		email,
		phone,
		due sql.NullString
	)
	if err := sc.Scan(&inv.ID, &inv.Number, &inv.CustomerID, &name, &email, &phone,
		&inv.Total, &inv.Paid, &due, &inv.PaymentState); err != nil {
		return invoiceInfo{}, err
	}
	inv.CustomerName = name.String
	inv.Email = strings.TrimSpace(email.String)
	inv.Phone = strings.TrimSpace(phone.String)
	inv.Due = parseTime(due)
	return inv, nil
}

func (s *Service) loadInvoice(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, tenant, invoiceID string) (invoiceInfo, error) {
	inv, err := scanInvoice(q.QueryRowContext(ctx, invoiceSelect, invoiceID, tenant))
	if errors.Is(err, sql.ErrNoRows) {
		return invoiceInfo{}, ErrInvoiceNotFound
	}
	return inv, err
}

// MultiBill is the open combined payment link covering the invoice, when one
// exists. The public /pay page is per invoice, so the message carries the
// link code and open balance as a reference line.
type MultiBill struct {
	LinkCode      string `json:"link_code"`
	OpenBalance   int64  `json:"open_balance_minor"`
	OpenBalanceIN string `json:"open_balance_inr"`
}

func (s *Service) multiBill(ctx context.Context, tenant, invoiceID string) (MultiBill, bool, error) {
	var mb MultiBill
	err := s.db.QueryRowContext(ctx, `
		SELECT l.link_code, l.open_balance_minor
		FROM collection_payment_link_bills b
		JOIN collection_payment_links l ON l.id = b.link_id AND l.tenant_id = b.tenant_id
		WHERE b.tenant_id = $1 AND b.invoice_id = $2
		  AND l.status IN ('open', 'partially_paid')
		ORDER BY l.created_at DESC LIMIT 1`, tenant, invoiceID).
		Scan(&mb.LinkCode, &mb.OpenBalance)
	if errors.Is(err, sql.ErrNoRows) {
		return MultiBill{}, false, nil
	}
	if err != nil {
		return MultiBill{}, false, err
	}
	mb.OpenBalanceIN = moneyINR(mb.OpenBalance)
	return mb, true, nil
}

func moneyINR(minor int64) string { return fmt.Sprintf("%.2f", float64(minor)/100) }

// Send renders the channel message and enqueues it. A second call for the
// same invoice+channel+day returns the existing row with Duplicate=true and
// enqueues nothing.
func (s *Service) Send(ctx context.Context, in SendInput) (SendResult, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return SendResult{}, err
	}
	if !validChannel(in.Channel) {
		return SendResult{}, ErrChannel
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	trigger := in.Trigger
	if trigger == "" {
		trigger = TriggerManual
	}

	inv, err := s.loadInvoice(ctx, s.db, tenant, in.InvoiceID)
	if err != nil {
		return SendResult{}, err
	}
	if inv.PaymentState == "paid" || inv.outstandingMinor() == 0 {
		return SendResult{}, ErrInvoicePaid
	}

	recipient := inv.Email
	if in.Channel == ChannelWhatsApp || in.Channel == ChannelSMS {
		recipient = inv.Phone
	}
	if strings.TrimSpace(recipient) == "" {
		return SendResult{}, ErrNoRecipient
	}

	mb, hasMB, err := s.multiBill(ctx, tenant, inv.ID)
	if err != nil {
		return SendResult{}, err
	}
	msg := RenderMessage(RenderInput{
		InvoiceID:     inv.ID,
		InvoiceNumber: inv.Number,
		CustomerName:  inv.CustomerName,
		AmountMinor:   inv.outstandingMinor(),
		DueDate:       inv.Due,
		BaseURL:       in.BaseURL,
		MultiBill:     mb,
		HasMultiBill:  hasMB,
	}, in.Channel)

	dedupeKey := fmt.Sprintf("%s:%s:%s", inv.ID, in.Channel, now.UTC().Format("2006-01-02"))

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SendResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	idv := uuid.NewString()
	var due any
	if inv.Due != nil {
		due = inv.Due.UTC().Format("2006-01-02 15:04:05")
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO payment_requests
		(id, tenant_id, invoice_id, customer_id, channel, trigger_kind, recipient,
		 template, amount_minor, due_date, dedupe_key, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'queued')
		ON CONFLICT (tenant_id, dedupe_key) DO NOTHING`,
		idv, tenant, inv.ID, inv.CustomerID, in.Channel, trigger, recipient,
		TemplateName, inv.outstandingMinor(), due, dedupeKey)
	if err != nil {
		return SendResult{}, fmt.Errorf("payrequest: insert: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		existing, err := s.requestByDedupe(ctx, tx, tenant, dedupeKey)
		if err != nil {
			return SendResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return SendResult{}, err
		}
		return SendResult{Request: existing, Duplicate: true}, nil
	}

	txCtx := repository.WithTxInContext(ctx, tx)
	outboxID, err := enqueue(txCtx, s.db, tenant, in.Channel, recipient, msg)
	if err != nil {
		return SendResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE payment_requests
		SET outbox_id = $1, updated_at = CURRENT_TIMESTAMP WHERE id = $2 AND tenant_id = $3`,
		outboxID, idv, tenant); err != nil {
		return SendResult{}, fmt.Errorf("payrequest: attach outbox: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return SendResult{}, err
	}

	req, err := s.get(ctx, tenant, idv)
	if err != nil {
		return SendResult{}, err
	}
	return SendResult{Request: req}, nil
}

func enqueue(ctx context.Context, db *sql.DB, tenant, channel, recipient string, msg Message) (string, error) {
	switch channel {
	case ChannelEmail:
		return comm.EnqueueRichEmail(ctx, db, tenant, recipient, TemplateName, comm.EmailPayload{
			Subject:  msg.Subject,
			Body:     msg.Text,
			HTMLBody: msg.HTML,
		})
	case ChannelWhatsApp:
		return comm.EnqueueRichWhatsApp(ctx, db, tenant, recipient, TemplateName, comm.WhatsAppPayload{
			Text:       msg.Text,
			Body:       msg.Text,
			Template:   msg.WATemplate,
			Params:     msg.WAParams,
			ParamOrder: msg.WAParamOrder,
		})
	case ChannelSMS:
		return comm.EnqueueSMS(ctx, db, tenant, recipient, TemplateName, msg.SMS)
	default:
		return "", ErrChannel
	}
}

func validChannel(ch string) bool {
	return ch == ChannelEmail || ch == ChannelWhatsApp || ch == ChannelSMS
}

const requestSelect = `SELECT pr.id, pr.invoice_id, pr.channel, pr.trigger_kind, pr.recipient,
		pr.status, COALESCE(o.status, ''), pr.outcome, pr.amount_minor, pr.due_date,
		COALESCE(pr.outbox_id, ''), pr.created_at, pr.sent_at, pr.resolved_at
	FROM payment_requests pr
	LEFT JOIN comm_outbox o ON o.id = pr.outbox_id`

func scanRequest(sc rowScanner) (Request, error) {
	var (
		req      Request
		provider sql.NullString
		due,
		sent,
		resolved sql.NullString
		created sql.NullString
	)
	if err := sc.Scan(&req.ID, &req.InvoiceID, &req.Channel, &req.Trigger, &req.Recipient,
		&req.Status, &provider, &req.Outcome, &req.AmountMinor, &due,
		&req.OutboxID, &created, &sent, &resolved); err != nil {
		return Request{}, err
	}
	req.ProviderState = provider.String
	req.DueDate = parseTime(due)
	req.CreatedAt = timeOrZero(created)
	req.SentAt = parseTime(sent)
	req.ResolvedAt = parseTime(resolved)
	return req, nil
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Service) requestByDedupe(ctx context.Context, q queryer, tenant, key string) (Request, error) {
	return scanRequest(q.QueryRowContext(ctx, requestSelect+`
		WHERE pr.tenant_id = $1 AND pr.dedupe_key = $2`, tenant, key))
}

func (s *Service) get(ctx context.Context, tenant, idv string) (Request, error) {
	return scanRequest(s.db.QueryRowContext(ctx, requestSelect+`
		WHERE pr.tenant_id = $1 AND pr.id = $2`, tenant, idv))
}

// History returns the tenant-scoped request trail for one invoice, newest
// first, refreshed with the live comm_outbox provider state.
func (s *Service) History(ctx context.Context, invoiceID string) ([]Request, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.loadInvoice(ctx, s.db, tenant, invoiceID); err != nil {
		return nil, err
	}
	if err := s.syncSendState(ctx, tenant, invoiceID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, requestSelect+`
		WHERE pr.tenant_id = $1 AND pr.invoice_id = $2
		ORDER BY pr.created_at DESC LIMIT 50`, tenant, invoiceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Request
	for rows.Next() {
		req, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, rows.Err()
}

// syncSendState mirrors delivered/dead outbox rows onto the request ledger.
func (s *Service) syncSendState(ctx context.Context, tenant, invoiceID string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE payment_requests
		SET status='sent', sent_at=COALESCE(sent_at, CURRENT_TIMESTAMP),
		    provider_state='sent', updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$1 AND invoice_id=$2 AND status='queued'
		  AND outbox_id IN (SELECT id FROM comm_outbox WHERE status='sent')`,
		tenant, invoiceID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE payment_requests
		SET status='failed', provider_state='dead', updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$1 AND invoice_id=$2 AND status='queued'
		  AND outbox_id IN (SELECT id FROM comm_outbox WHERE status='dead')`,
		tenant, invoiceID)
	return err
}

// MarkOpened records that the customer opened the public pay page.
func (s *Service) MarkOpened(ctx context.Context, invoiceID string) error {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE payment_requests
		SET status='opened', outcome='opened', provider_state='opened', updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$1 AND invoice_id=$2 AND status='sent'`, tenant, invoiceID)
	return err
}

// ResolvePaid closes the ledger for a paid invoice: queued/failed requests
// become cancelled (and their undelivered outbox rows are dead-lettered so a
// paid bill is never chased), delivered ones become paid.
func (s *Service) ResolvePaid(ctx context.Context, invoiceID string) error {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE payment_requests
		SET status='cancelled', outcome='cancelled_paid', resolved_at=CURRENT_TIMESTAMP, updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$1 AND invoice_id=$2 AND status IN ('queued','failed')`,
		tenant, invoiceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE payment_requests
		SET status='paid', outcome='paid', resolved_at=CURRENT_TIMESTAMP, updated_at=CURRENT_TIMESTAMP
		WHERE tenant_id=$1 AND invoice_id=$2 AND status IN ('sent','opened')`,
		tenant, invoiceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE comm_outbox
		SET status='dead', last_error='cancelled: invoice paid'
		WHERE status IN ('pending','failed') AND id IN (
			SELECT outbox_id FROM payment_requests
			WHERE tenant_id=$1 AND invoice_id=$2 AND status='cancelled' AND outbox_id IS NOT NULL)`,
		tenant, invoiceID); err != nil {
		return err
	}
	return tx.Commit()
}
