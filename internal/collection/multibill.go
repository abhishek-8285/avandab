package collection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/shared"
)

// Multi-bill payment links: one link covers N unpaid invoices of a customer.
// A payment is allocated across the bills FIFO or manually, the customer's TDS
// deduction is netted out and parked in collection_tds_receivables, and each
// bill settles its invoice (cash + TDS) while a payments row records the cash.
// All money is integer minor units (paise) at the boundary; invoices and
// payments store rupees as REAL, so conversion happens once, here.

var (
	ErrLinkNotFound         = errors.New("collection: payment link not found")
	ErrLinkClosed           = errors.New("collection: payment link is not open")
	ErrLinkExists           = errors.New("collection: invoice is already on an active payment link")
	ErrCustomerNotFound     = errors.New("collection: customer not found")
	ErrInvalidLinkBill      = errors.New("collection: invoice is not an unpaid bill of this customer")
	ErrNoLinkBills          = errors.New("collection: payment link needs at least one unpaid invoice")
	ErrInvalidAllocation    = errors.New("collection: invalid payment allocation")
	ErrAmountExceedsBalance = errors.New("collection: amount exceeds the open balance")
	ErrReasonRequired       = errors.New("collection: a reason is required")
)

var paymentLinkActive = "('open','partially_paid','disputed')"

// PaymentLink is one multi-bill collection link with its bills and trail.
type PaymentLink struct {
	ID               string                  `json:"id"`
	TenantID         string                  `json:"tenant_id"`
	CustomerID       string                  `json:"customer_id"`
	CustomerName     string                  `json:"customer_name"`
	LinkCode         string                  `json:"link_code"`
	Status           string                  `json:"status"`
	AllocationMode   string                  `json:"allocation_mode"`
	TotalMinor       int64                   `json:"total_minor"`
	TotalINR         string                  `json:"total_inr"`
	PaidMinor        int64                   `json:"paid_minor"`
	PaidINR          string                  `json:"paid_inr"`
	TDSMinor         int64                   `json:"tds_minor"`
	TDSINR           string                  `json:"tds_inr"`
	OpenBalanceMinor int64                   `json:"open_balance_minor"`
	OpenBalanceINR   string                  `json:"open_balance_inr"`
	DisputeReason    string                  `json:"dispute_reason,omitempty"`
	RejectionReason  string                  `json:"rejection_reason,omitempty"`
	ExpiresAt        *time.Time              `json:"expires_at,omitempty"`
	CreatedBy        string                  `json:"created_by"`
	CreatedAt        time.Time               `json:"created_at"`
	UpdatedAt        time.Time               `json:"updated_at"`
	Bills            []PaymentLinkBill       `json:"bills"`
	Allocations      []PaymentLinkAllocation `json:"allocations"`
	TDSReceivables   []TDSReceivable         `json:"tds_receivables,omitempty"`
}

// PaymentLinkBill is one invoice covered by the link.
type PaymentLinkBill struct {
	ID             string     `json:"id"`
	InvoiceID      string     `json:"invoice_id"`
	InvoiceNumber  string     `json:"invoice_number"`
	AmountDueMinor int64      `json:"amount_due_minor"`
	AmountDueINR   string     `json:"amount_due_inr"`
	AllocatedMinor int64      `json:"allocated_minor"`
	AllocatedINR   string     `json:"allocated_inr"`
	OpenMinor      int64      `json:"open_minor"`
	OpenINR        string     `json:"open_inr"`
	Position       int        `json:"position"`
	DueDate        *time.Time `json:"due_date,omitempty"`
}

// PaymentLinkAllocation is one payment slice against one bill.
type PaymentLinkAllocation struct {
	ID            string    `json:"id"`
	BillID        string    `json:"bill_id"`
	InvoiceID     string    `json:"invoice_id"`
	InvoiceNumber string    `json:"invoice_number"`
	AmountMinor   int64     `json:"amount_minor"`
	AmountINR     string    `json:"amount_inr"`
	TDSMinor      int64     `json:"tds_minor"`
	TDSINR        string    `json:"tds_inr"`
	CashMinor     int64     `json:"cash_minor"`
	CashINR       string    `json:"cash_inr"`
	Mode          string    `json:"mode"`
	Reference     string    `json:"reference"`
	RecordedBy    string    `json:"recorded_by"`
	CreatedAt     time.Time `json:"created_at"`
}

// TDSReceivable is the ledger entry for tax deducted by the customer.
type TDSReceivable struct {
	ID          string     `json:"id"`
	CustomerID  string     `json:"customer_id"`
	LinkID      string     `json:"link_id,omitempty"`
	InvoiceID   string     `json:"invoice_id,omitempty"`
	Section     string     `json:"section"`
	AmountMinor int64      `json:"amount_minor"`
	AmountINR   string     `json:"amount_inr"`
	Status      string     `json:"status"`
	Note        string     `json:"note"`
	CreatedAt   time.Time  `json:"created_at"`
	RealizedAt  *time.Time `json:"realized_at,omitempty"`
}

// UnpaidInvoice is a selectable bill in the link builder.
type UnpaidInvoice struct {
	ID               string     `json:"id"`
	InvoiceNumber    string     `json:"invoice_number"`
	TotalMinor       int64      `json:"total_minor"`
	PaidMinor        int64      `json:"paid_minor"`
	OutstandingMinor int64      `json:"outstanding_minor"`
	OutstandingINR   string     `json:"outstanding_inr"`
	PaymentStatus    string     `json:"payment_status"`
	DueDate          *time.Time `json:"due_date,omitempty"`
}

// DueCustomer groups a customer's unpaid invoices for the builder.
type DueCustomer struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	InvoiceCount     int    `json:"invoice_count"`
	OutstandingMinor int64  `json:"outstanding_minor"`
	OutstandingINR   string `json:"outstanding_inr"`
}

// CreatePaymentLinkInput selects bills for a new link.
type CreatePaymentLinkInput struct {
	CustomerID     string
	InvoiceIDs     []string
	AllocationMode string
	ExpiresAt      *time.Time
	CreatedBy      string
}

// ManualAllocation is one bill's share of a manually allocated payment.
type ManualAllocation struct {
	BillID      string `json:"bill_id"`
	AmountMinor int64  `json:"amount_minor"`
}

// ApplyLinkPaymentInput records a customer payment against a link.
// AmountMinor is the gross amount tendered; TDSMinor is deducted by the
// customer, so the net cash is AmountMinor - TDSMinor.
type ApplyLinkPaymentInput struct {
	LinkID            string
	AmountMinor       int64
	TDSMinor          int64
	Mode              string
	ManualAllocations []ManualAllocation
	Method            string
	Reference         string
	TDSSection        string
	Notes             string
	RecordedBy        string
}

func moneyToMinor(v float64) int64 { return shared.FloatToMoney(v, "INR").Amount }

func minorToRupees(n int64) float64 { return float64(n) / 100 }

func validPaymentMethod(m string) bool {
	switch m {
	case "cash", "upi", "bank_transfer", "cheque", "razorpay":
		return true
	}
	return false
}

// ListDueCustomers returns customers with at least one unpaid invoice.
func (s *Service) ListDueCustomers(ctx context.Context) ([]DueCustomer, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, COALESCE(c.name, ''),
			COUNT(i.id), COALESCE(SUM(i.total - COALESCE(i.paid_amount, 0)), 0)
		FROM invoices i
		JOIN customers c ON c.id = i.customer_id AND c.tenant_id = i.tenant_id
		WHERE i.tenant_id = $1 AND i.payment_status <> 'paid'
		GROUP BY c.id, c.name ORDER BY c.name, c.id`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DueCustomer
	for rows.Next() {
		var (
			c     DueCustomer
			total float64
		)
		if err := rows.Scan(&c.ID, &c.Name, &c.InvoiceCount, &total); err != nil {
			return nil, err
		}
		c.OutstandingMinor = moneyToMinor(total)
		if c.OutstandingMinor < 0 {
			c.OutstandingMinor = 0
		}
		c.OutstandingINR = moneyINR(c.OutstandingMinor)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListUnpaidInvoices returns the customer's selectable bills.
func (s *Service) ListUnpaidInvoices(ctx context.Context, customerID string) ([]UnpaidInvoice, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT i.id, i.invoice_number, i.total,
			COALESCE(i.paid_amount, 0), COALESCE(i.payment_status, ''), i.due_date
		FROM invoices i
		WHERE i.tenant_id = $1 AND i.customer_id = $2 AND i.payment_status <> 'paid'
		ORDER BY i.due_date IS NULL, i.due_date, i.invoice_number, i.id`, tenant, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UnpaidInvoice
	for rows.Next() {
		var (
			inv   UnpaidInvoice
			total float64
			paid  float64
			due   sql.NullString
		)
		if err := rows.Scan(&inv.ID, &inv.InvoiceNumber, &total, &paid,
			&inv.PaymentStatus, &due); err != nil {
			return nil, err
		}
		inv.TotalMinor = moneyToMinor(total)
		inv.PaidMinor = moneyToMinor(paid)
		inv.OutstandingMinor = inv.TotalMinor - inv.PaidMinor
		if inv.OutstandingMinor <= 0 {
			continue
		}
		inv.OutstandingINR = moneyINR(inv.OutstandingMinor)
		inv.DueDate = parseDBTime(due)
		out = append(out, inv)
	}
	return out, rows.Err()
}

// CreatePaymentLink opens a link over the selected unpaid invoices.
func (s *Service) CreatePaymentLink(ctx context.Context, in CreatePaymentLinkInput) (*PaymentLink, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	in.CustomerID = strings.TrimSpace(in.CustomerID)
	if in.CustomerID == "" {
		return nil, ErrCustomerNotFound
	}
	switch in.AllocationMode {
	case "", "fifo":
		in.AllocationMode = "fifo"
	case "manual":
	default:
		return nil, fmt.Errorf("%w: unknown allocation mode %q", ErrInvalidAllocation, in.AllocationMode)
	}
	seen := map[string]bool{}
	var invoiceIDs []string
	for _, id := range in.InvoiceIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		invoiceIDs = append(invoiceIDs, id)
	}
	if len(invoiceIDs) == 0 {
		return nil, ErrNoLinkBills
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var customerName string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(name, '') FROM customers WHERE tenant_id = $1 AND id = $2`,
		tenant, in.CustomerID).Scan(&customerName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCustomerNotFound
	}
	if err != nil {
		return nil, err
	}

	type billRow struct {
		invoiceID string
		number    string
		dueMinor  int64
		dueAt     *time.Time
	}
	var bills []billRow
	for _, invID := range invoiceIDs {
		var (
			number       string
			customerID   string
			total, paid  float64
			paymentState string
			due          sql.NullString
		)
		err := tx.QueryRowContext(ctx, `SELECT invoice_number, customer_id, total,
				COALESCE(paid_amount, 0), COALESCE(payment_status, ''), due_date
			FROM invoices WHERE tenant_id = $1 AND id = $2`, tenant, invID).
			Scan(&number, &customerID, &total, &paid, &paymentState, &due)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s", ErrInvalidLinkBill, invID)
		}
		if err != nil {
			return nil, err
		}
		if customerID != in.CustomerID || paymentState == "paid" {
			return nil, fmt.Errorf("%w: %s", ErrInvalidLinkBill, invID)
		}
		dueMinor := moneyToMinor(total) - moneyToMinor(paid)
		if dueMinor <= 0 {
			return nil, fmt.Errorf("%w: %s has nothing outstanding", ErrInvalidLinkBill, invID)
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)
			FROM collection_payment_link_bills b
			JOIN collection_payment_links l ON l.id = b.link_id
			WHERE b.tenant_id = $1 AND b.invoice_id = $2 AND l.status IN `+paymentLinkActive,
			tenant, invID).Scan(&active); err != nil {
			return nil, err
		}
		if active > 0 {
			return nil, fmt.Errorf("%w: %s", ErrLinkExists, invID)
		}
		bills = append(bills, billRow{invoiceID: invID, number: number, dueMinor: dueMinor, dueAt: parseDBTime(due)})
	}
	sort.SliceStable(bills, func(i, j int) bool {
		di, dj := bills[i].dueAt, bills[j].dueAt
		if di == nil && dj != nil {
			return false
		}
		if di != nil && dj == nil {
			return true
		}
		if di != nil && dj != nil && !di.Equal(*dj) {
			return di.Before(*dj)
		}
		if bills[i].number != bills[j].number {
			return bills[i].number < bills[j].number
		}
		return bills[i].invoiceID < bills[j].invoiceID
	})

	var total int64
	for _, b := range bills {
		total += b.dueMinor
	}
	linkID := uuid.NewString()
	var expires any
	if in.ExpiresAt != nil {
		expires = dbTime(*in.ExpiresAt)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO collection_payment_links
		(id, tenant_id, customer_id, link_code, status, allocation_mode, total_minor,
		 paid_minor, tds_minor, open_balance_minor, expires_at, created_by, created_at, updated_at)
		VALUES ($1,$2,$3,$4,'open',$5,$6,0,0,$6,$7,$8,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
		linkID, tenant, in.CustomerID, newLinkCode(), in.AllocationMode, total, expires, in.CreatedBy); err != nil {
		return nil, err
	}
	for i, b := range bills {
		if _, err := tx.ExecContext(ctx, `INSERT INTO collection_payment_link_bills
			(id, tenant_id, link_id, invoice_id, amount_due_minor, allocated_minor, position)
			VALUES ($1,$2,$3,$4,$5,0,$6)`,
			uuid.NewString(), tenant, linkID, b.invoiceID, b.dueMinor, i); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetPaymentLink(ctx, linkID)
}

func newLinkCode() string {
	return "PL-" + strings.ToUpper(uuid.NewString()[:8])
}

// GetPaymentLink returns one tenant-scoped link with bills, allocations and
// TDS ledger rows. A foreign tenant's id is ErrLinkNotFound (handler 404).
func (s *Service) GetPaymentLink(ctx context.Context, linkID string) (*PaymentLink, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	var (
		l       PaymentLink
		expires sql.NullString
		created sql.NullString
		updated sql.NullString
	)
	err = s.db.QueryRowContext(ctx, `SELECT l.id, l.tenant_id, l.customer_id, COALESCE(c.name, ''),
			l.link_code, l.status, l.allocation_mode, l.total_minor, l.paid_minor, l.tds_minor,
			l.open_balance_minor, l.dispute_reason, l.rejection_reason, l.expires_at,
			l.created_by, l.created_at, l.updated_at
		FROM collection_payment_links l
		LEFT JOIN customers c ON c.id = l.customer_id AND c.tenant_id = l.tenant_id
		WHERE l.id = $1 AND l.tenant_id = $2`, linkID, tenant).
		Scan(&l.ID, &l.TenantID, &l.CustomerID, &l.CustomerName, &l.LinkCode, &l.Status,
			&l.AllocationMode, &l.TotalMinor, &l.PaidMinor, &l.TDSMinor, &l.OpenBalanceMinor,
			&l.DisputeReason, &l.RejectionReason, &expires, &l.CreatedBy, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrLinkNotFound
	}
	if err != nil {
		return nil, err
	}
	l.TotalINR = moneyINR(l.TotalMinor)
	l.PaidINR = moneyINR(l.PaidMinor)
	l.TDSINR = moneyINR(l.TDSMinor)
	l.OpenBalanceINR = moneyINR(l.OpenBalanceMinor)
	l.ExpiresAt = parseDBTime(expires)
	l.CreatedAt = timeOrZero(created)
	l.UpdatedAt = timeOrZero(updated)

	if l.Bills, err = s.linkBills(ctx, tenant, linkID); err != nil {
		return nil, err
	}
	if l.Allocations, err = s.linkAllocations(ctx, tenant, linkID); err != nil {
		return nil, err
	}
	if l.TDSReceivables, err = s.linkTDS(ctx, tenant, linkID); err != nil {
		return nil, err
	}
	return &l, nil
}

func (s *Service) linkBills(ctx context.Context, tenant, linkID string) ([]PaymentLinkBill, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT b.id, b.invoice_id, i.invoice_number,
			b.amount_due_minor, b.allocated_minor, b.position, i.due_date
		FROM collection_payment_link_bills b
		JOIN invoices i ON i.id = b.invoice_id AND i.tenant_id = b.tenant_id
		WHERE b.tenant_id = $1 AND b.link_id = $2 ORDER BY b.position`, tenant, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PaymentLinkBill
	for rows.Next() {
		var (
			b   PaymentLinkBill
			due sql.NullString
		)
		if err := rows.Scan(&b.ID, &b.InvoiceID, &b.InvoiceNumber, &b.AmountDueMinor,
			&b.AllocatedMinor, &b.Position, &due); err != nil {
			return nil, err
		}
		b.AmountDueINR = moneyINR(b.AmountDueMinor)
		b.AllocatedINR = moneyINR(b.AllocatedMinor)
		b.OpenMinor = b.AmountDueMinor - b.AllocatedMinor
		if b.OpenMinor < 0 {
			b.OpenMinor = 0
		}
		b.OpenINR = moneyINR(b.OpenMinor)
		b.DueDate = parseDBTime(due)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Service) linkAllocations(ctx context.Context, tenant, linkID string) ([]PaymentLinkAllocation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.bill_id, a.invoice_id, COALESCE(i.invoice_number, ''),
			a.amount_minor, a.tds_minor, a.cash_minor, a.mode, a.reference, a.recorded_by, a.created_at
		FROM collection_payment_link_allocations a
		LEFT JOIN invoices i ON i.id = a.invoice_id AND i.tenant_id = a.tenant_id
		LEFT JOIN collection_payment_link_bills b ON b.id = a.bill_id
		WHERE a.tenant_id = $1 AND a.link_id = $2
		ORDER BY COALESCE(b.position, 0), a.created_at, a.id`, tenant, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PaymentLinkAllocation
	for rows.Next() {
		var (
			a       PaymentLinkAllocation
			created sql.NullString
		)
		if err := rows.Scan(&a.ID, &a.BillID, &a.InvoiceID, &a.InvoiceNumber, &a.AmountMinor,
			&a.TDSMinor, &a.CashMinor, &a.Mode, &a.Reference, &a.RecordedBy, &created); err != nil {
			return nil, err
		}
		a.AmountINR = moneyINR(a.AmountMinor)
		a.TDSINR = moneyINR(a.TDSMinor)
		a.CashINR = moneyINR(a.CashMinor)
		a.CreatedAt = timeOrZero(created)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Service) linkTDS(ctx context.Context, tenant, linkID string) ([]TDSReceivable, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, customer_id, COALESCE(link_id, ''), COALESCE(invoice_id, ''),
			section, amount_minor, status, note, created_at, realized_at
		FROM collection_tds_receivables
		WHERE tenant_id = $1 AND link_id = $2 ORDER BY created_at, id`, tenant, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TDSReceivable
	for rows.Next() {
		var (
			t        TDSReceivable
			created  sql.NullString
			realized sql.NullString
		)
		if err := rows.Scan(&t.ID, &t.CustomerID, &t.LinkID, &t.InvoiceID, &t.Section,
			&t.AmountMinor, &t.Status, &t.Note, &created, &realized); err != nil {
			return nil, err
		}
		t.AmountINR = moneyINR(t.AmountMinor)
		t.CreatedAt = timeOrZero(created)
		t.RealizedAt = parseDBTime(realized)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ApplyLinkPayment allocates a customer payment across the link's bills and
// records the TDS deduction. FIFO follows bill position (due date order);
// manual requires explicit per-bill amounts that sum to the gross payment.
func (s *Service) ApplyLinkPayment(ctx context.Context, in ApplyLinkPaymentInput) (*PaymentLink, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	if in.Method == "" {
		in.Method = "upi"
	}
	if !validPaymentMethod(in.Method) {
		return nil, fmt.Errorf("%w: unknown payment method %q", ErrInvalidAllocation, in.Method)
	}
	if in.TDSSection == "" {
		in.TDSSection = "194C"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		link     PaymentLink
		linkMode string
	)
	err = tx.QueryRowContext(ctx, `SELECT id, customer_id, status, allocation_mode, total_minor,
			paid_minor, tds_minor, open_balance_minor
		FROM collection_payment_links WHERE id = $1 AND tenant_id = $2`, in.LinkID, tenant).
		Scan(&link.ID, &link.CustomerID, &link.Status, &linkMode, &link.TotalMinor,
			&link.PaidMinor, &link.TDSMinor, &link.OpenBalanceMinor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrLinkNotFound
	}
	if err != nil {
		return nil, err
	}
	if link.Status != "open" && link.Status != "partially_paid" {
		return nil, fmt.Errorf("%w: %s", ErrLinkClosed, link.Status)
	}
	if in.AmountMinor <= 0 || in.TDSMinor < 0 || in.TDSMinor >= in.AmountMinor {
		return nil, fmt.Errorf("%w: gross must be positive and greater than TDS", ErrInvalidAllocation)
	}
	if in.AmountMinor > link.OpenBalanceMinor || in.TDSMinor > link.OpenBalanceMinor {
		return nil, fmt.Errorf("%w: open %s", ErrAmountExceedsBalance, moneyINR(link.OpenBalanceMinor))
	}
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = linkMode
	}
	if mode != "fifo" && mode != "manual" {
		return nil, fmt.Errorf("%w: unknown allocation mode %q", ErrInvalidAllocation, mode)
	}

	type liveBill struct {
		ID        string
		InvoiceID string
		Due       int64
		Allocated int64
	}
	bills, err := func() ([]liveBill, error) {
		rows, err := tx.QueryContext(ctx, `SELECT id, invoice_id, amount_due_minor, allocated_minor
			FROM collection_payment_link_bills WHERE tenant_id = $1 AND link_id = $2 ORDER BY position`,
			tenant, in.LinkID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out []liveBill
		for rows.Next() {
			var b liveBill
			if err := rows.Scan(&b.ID, &b.InvoiceID, &b.Due, &b.Allocated); err != nil {
				return nil, err
			}
			out = append(out, b)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	if len(bills) == 0 {
		return nil, ErrNoLinkBills
	}

	byBill := map[string]liveBill{}
	for _, b := range bills {
		byBill[b.ID] = b
	}
	type allocLine struct {
		BillID    string
		InvoiceID string
		Amount    int64
		TDS       int64
		Cash      int64
	}
	var lines []allocLine
	remaining := in.AmountMinor
	switch mode {
	case "fifo":
		for _, b := range bills {
			if remaining <= 0 {
				break
			}
			capacity := b.Due - b.Allocated
			if capacity <= 0 {
				continue
			}
			take := remaining
			if take > capacity {
				take = capacity
			}
			lines = append(lines, allocLine{BillID: b.ID, InvoiceID: b.InvoiceID, Amount: take})
			remaining -= take
		}
		if remaining > 0 {
			return nil, fmt.Errorf("%w: %s unallocated", ErrAmountExceedsBalance, moneyINR(remaining))
		}
	case "manual":
		if len(in.ManualAllocations) == 0 {
			return nil, fmt.Errorf("%w: manual mode needs per-bill amounts", ErrInvalidAllocation)
		}
		var sum int64
		seen := map[string]bool{}
		for _, m := range in.ManualAllocations {
			b, ok := byBill[m.BillID]
			if !ok || seen[m.BillID] || m.AmountMinor <= 0 {
				return nil, fmt.Errorf("%w: bill %s", ErrInvalidAllocation, m.BillID)
			}
			seen[m.BillID] = true
			if m.AmountMinor > b.Due-b.Allocated {
				return nil, fmt.Errorf("%w: bill %s exceeds its open amount", ErrAmountExceedsBalance, m.BillID)
			}
			sum += m.AmountMinor
			lines = append(lines, allocLine{BillID: b.ID, InvoiceID: b.InvoiceID, Amount: m.AmountMinor})
		}
		if sum != in.AmountMinor {
			return nil, fmt.Errorf("%w: manual allocations sum %s, payment %s",
				ErrInvalidAllocation, moneyINR(sum), moneyINR(in.AmountMinor))
		}
		// Keep manual lines in bill order so the TDS split is deterministic.
		pos := map[string]int{}
		for i, b := range bills {
			pos[b.ID] = i
		}
		sort.SliceStable(lines, func(i, j int) bool { return pos[lines[i].BillID] < pos[lines[j].BillID] })
	}

	remainingTDS := in.TDSMinor
	for i := range lines {
		tds := remainingTDS
		if tds > lines[i].Amount {
			tds = lines[i].Amount
		}
		lines[i].TDS = tds
		lines[i].Cash = lines[i].Amount - tds
		remainingTDS -= tds
	}
	if remainingTDS != 0 {
		return nil, fmt.Errorf("%w: TDS not allocated", ErrInvalidAllocation)
	}

	for _, line := range lines {
		res, err := tx.ExecContext(ctx, `UPDATE collection_payment_link_bills
			SET allocated_minor = allocated_minor + $1
			WHERE tenant_id = $2 AND link_id = $3 AND id = $4
			  AND allocated_minor + $1 <= amount_due_minor`,
			line.Amount, tenant, in.LinkID, line.BillID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("%w: bill %s changed concurrently", ErrInvalidAllocation, line.BillID)
		}

		invRes, err := tx.ExecContext(ctx, `UPDATE invoices SET
				paid_amount = paid_amount + $1,
				payment_status = CASE WHEN paid_amount + $1 >= total - 0.005 THEN 'paid' ELSE 'partially_paid' END,
				status = CASE WHEN paid_amount + $1 >= total - 0.005 THEN 'paid' ELSE status END,
				updated_at = CURRENT_TIMESTAMP, version = version + 1
			WHERE tenant_id = $2 AND id = $3`,
			minorToRupees(line.Amount), tenant, line.InvoiceID)
		if err != nil {
			return nil, err
		}
		if n, _ := invRes.RowsAffected(); n == 0 {
			return nil, fmt.Errorf("%w: invoice %s", ErrInvalidLinkBill, line.InvoiceID)
		}

		allocID := uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO collection_payment_link_allocations
			(id, tenant_id, link_id, bill_id, invoice_id, amount_minor, tds_minor, cash_minor,
			 mode, reference, recorded_by, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,CURRENT_TIMESTAMP)`,
			allocID, tenant, in.LinkID, line.BillID, line.InvoiceID, line.Amount,
			line.TDS, line.Cash, mode, in.Reference, in.RecordedBy); err != nil {
			return nil, err
		}
		if line.Cash > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO payments
				(id, invoice_id, payment_date, amount, method, reference, remarks,
				 created_at, updated_at, tenant_id, idempotency_key)
				VALUES ($1,$2,CURRENT_TIMESTAMP,$3,$4,$5,$6,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,$7,$8)`,
				uuid.NewString(), line.InvoiceID, minorToRupees(line.Cash), in.Method,
				in.Reference, fmt.Sprintf("Multi-bill payment %s", in.LinkID), tenant,
				"multibill:"+allocID); err != nil {
				return nil, err
			}
		}
	}

	if in.TDSMinor > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO collection_tds_receivables
			(id, tenant_id, customer_id, link_id, invoice_id, section, amount_minor, status, note, created_at)
			VALUES ($1,$2,$3,$4,NULL,$5,$6,'receivable',$7,CURRENT_TIMESTAMP)`,
			uuid.NewString(), tenant, link.CustomerID, in.LinkID, in.TDSSection,
			in.TDSMinor, in.Notes); err != nil {
			return nil, err
		}
	}

	net := in.AmountMinor - in.TDSMinor
	res, err := tx.ExecContext(ctx, `UPDATE collection_payment_links SET
			paid_minor = paid_minor + $1,
			tds_minor = tds_minor + $2,
			open_balance_minor = CASE
				WHEN total_minor - (paid_minor + $1) - (tds_minor + $2) > 0
				THEN total_minor - (paid_minor + $1) - (tds_minor + $2) ELSE 0 END,
			status = CASE
				WHEN total_minor - (paid_minor + $1) - (tds_minor + $2) <= 0 THEN 'paid'
				ELSE 'partially_paid' END,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = $3 AND tenant_id = $4 AND status IN ('open','partially_paid')`,
		net, in.TDSMinor, in.LinkID, tenant)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrLinkClosed
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetPaymentLink(ctx, in.LinkID)
}

// DisputePaymentLink parks a link with the customer's reason.
func (s *Service) DisputePaymentLink(ctx context.Context, linkID, reason string) (*PaymentLink, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, ErrReasonRequired
	}
	res, err := s.db.ExecContext(ctx, `UPDATE collection_payment_links
		SET status = 'disputed', dispute_reason = $1, updated_at = CURRENT_TIMESTAMP
		WHERE id = $2 AND tenant_id = $3 AND status IN ('open','partially_paid')`,
		reason, linkID, tenant)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, s.linkWriteMiss(ctx, tenant, linkID)
	}
	return s.GetPaymentLink(ctx, linkID)
}

// RejectDispute records the admin's rejection reason and reopens the link.
func (s *Service) RejectDispute(ctx context.Context, linkID, reason string) (*PaymentLink, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, ErrReasonRequired
	}
	res, err := s.db.ExecContext(ctx, `UPDATE collection_payment_links
		SET status = CASE WHEN open_balance_minor <= 0 THEN 'paid'
			WHEN paid_minor > 0 THEN 'partially_paid' ELSE 'open' END,
			rejection_reason = $1, updated_at = CURRENT_TIMESTAMP
		WHERE id = $2 AND tenant_id = $3 AND status = 'disputed'`,
		reason, linkID, tenant)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, s.linkWriteMiss(ctx, tenant, linkID)
	}
	return s.GetPaymentLink(ctx, linkID)
}

func (s *Service) linkWriteMiss(ctx context.Context, tenant, linkID string) error {
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM collection_payment_links WHERE id = $1 AND tenant_id = $2`,
		linkID, tenant).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLinkNotFound
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", ErrLinkClosed, status)
}

// ListPaymentLinks returns recent links, optionally for one customer.
func (s *Service) ListPaymentLinks(ctx context.Context, customerID string, limit int) ([]PaymentLink, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT l.id FROM collection_payment_links l WHERE l.tenant_id = $1`
	args := []any{tenant}
	if strings.TrimSpace(customerID) != "" {
		args = append(args, customerID)
		q += fmt.Sprintf(" AND l.customer_id = $%d", len(args))
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY l.created_at DESC LIMIT $%d", len(args))
	ids, err := func() ([]string, error) {
		rows, err := s.db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		return ids, rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	out := make([]PaymentLink, 0, len(ids))
	for _, id := range ids {
		l, err := s.GetPaymentLink(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, nil
}
