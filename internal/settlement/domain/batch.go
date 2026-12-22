package domain

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// BatchStatus is the settlement-batch lifecycle state exposed to the
// application and UI. The database CHECK on settlement_batches.status (00209)
// only allows draft/submitted/processing/paid/partially_paid/failed/cancelled,
// so the approval states are persisted on 'submitted' + submitted_at (see
// DBStatus / BatchStatusFromDB). No migration edit is needed for that mapping.
type BatchStatus string

const (
	BatchDraft           BatchStatus = "draft"
	BatchPendingApproval BatchStatus = "pending_approval"
	BatchApproved        BatchStatus = "approved"
	BatchRejected        BatchStatus = "rejected"
	BatchProcessing      BatchStatus = "processing"
	BatchPaid            BatchStatus = "paid"
	BatchFailed          BatchStatus = "failed"
)

var (
	ErrBatchNotFound          = errors.New("settlement batch not found")
	ErrBatchEmpty             = errors.New("settlement batch has no payable lines")
	ErrBatchMakerChecker      = errors.New("maker-checker violation: approver must differ from batch creator")
	ErrBatchIllegalTransition = errors.New("illegal settlement batch status transition")
	ErrBatchNotPayable        = errors.New("settlement batch total must be positive to pay")
	// ErrBatchStateConflict means a concurrent decision changed the batch
	// between the read and the compare-and-set write (e.g. reject vs approve).
	ErrBatchStateConflict = errors.New("settlement batch state changed concurrently")
	// ErrBatchPayoutExists blocks rejecting a failed batch whose payout was
	// already dispatched: its source rows must stay locked until reconciled.
	ErrBatchPayoutExists = errors.New("settlement batch already has a payout instruction")
	// ErrBatchPayoutPartial reports a bulk approval where at least one item
	// failed. Successful items are already paid and stay linked; the batch is
	// retryable and retries converge per item by idempotency key.
	ErrBatchPayoutPartial = errors.New("settlement bulk payout partially failed")
)

// CanTransitionTo enforces the batch state machine:
// draft -> pending_approval -> approved|rejected -> processing -> paid|failed.
// A failed batch is retryable (it pays again under the same idempotency key)
// or can be rejected to release its source rows for reconciliation.
func (s BatchStatus) CanTransitionTo(next BatchStatus) error {
	if s == next {
		return nil // idempotent no-op
	}
	allowed := map[BatchStatus][]BatchStatus{
		BatchDraft:           {BatchPendingApproval},
		BatchPendingApproval: {BatchApproved, BatchRejected},
		BatchApproved:        {BatchProcessing, BatchFailed},
		BatchProcessing:      {BatchPaid, BatchFailed},
		BatchFailed:          {BatchProcessing, BatchRejected},
	}
	for _, candidate := range allowed[s] {
		if candidate == next {
			return nil
		}
	}
	return fmt.Errorf("%w: %s -> %s", ErrBatchIllegalTransition, s, next)
}

// DBStatus maps the domain state onto the values allowed by the 00209 CHECK.
func (s BatchStatus) DBStatus() string {
	switch s {
	case BatchPendingApproval, BatchApproved:
		return "submitted"
	case BatchRejected:
		return "cancelled"
	default:
		return string(s)
	}
}

// BatchStatusFromDB reverses DBStatus. submitted_at distinguishes a batch
// awaiting approval (nil) from one already approved (set).
func BatchStatusFromDB(status string, submittedAt *time.Time) BatchStatus {
	switch status {
	case "draft":
		return BatchDraft
	case "submitted":
		if submittedAt != nil {
			return BatchApproved
		}
		return BatchPendingApproval
	case "cancelled":
		return BatchRejected
	case "partially_paid", "processing":
		return BatchProcessing
	case "paid":
		return BatchPaid
	case "failed":
		return BatchFailed
	default:
		return BatchStatus(status)
	}
}

// PaiseFromRupees converts rupee amounts (REAL columns) to signed paise.
func PaiseFromRupees(rupees float64) int64 {
	return int64(math.Round(rupees * 100))
}

// RupeesFromPaise converts signed paise back to rupees for the payout rail.
func RupeesFromPaise(paise int64) float64 {
	return float64(paise) / 100.0
}

// SettlementBatch is one payable grouping for a payee and period.
type SettlementBatch struct {
	ID          string                `json:"id"`
	TenantID    string                `json:"tenant_id"`
	BatchNumber string                `json:"batch_number"`
	PayeeID     string                `json:"payee_id"`
	PeriodFrom  time.Time             `json:"period_from"`
	PeriodTo    time.Time             `json:"period_to"`
	Provider    string                `json:"provider"`
	Status      BatchStatus           `json:"status"`
	Currency    string                `json:"currency"`
	TotalMinor  int64                 `json:"total_minor"`
	LineCount   int                   `json:"line_count"`
	CreatedBy   string                `json:"created_by"`
	SubmittedAt *time.Time            `json:"submitted_at,omitempty"`
	SettledAt   *time.Time            `json:"settled_at,omitempty"`
	CreatedAt   time.Time             `json:"created_at"`
	UpdatedAt   time.Time             `json:"updated_at"`
	Lines       []SettlementBatchLine `json:"lines,omitempty"`
	// Items carries the per-payee outcome of a bulk approval. It is a
	// response view, not persisted.
	Items []BatchItemResult `json:"items,omitempty"`
}

// BatchItemResult is the per-payee outcome of approving a bulk batch.
type BatchItemResult struct {
	LineID   string `json:"line_id"`
	PayeeID  string `json:"payee_id"`
	PayoutID string `json:"payout_id,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

// SettlementBatchLine is an immutable snapshot of one source money movement.
type SettlementBatchLine struct {
	ID                  string `json:"id"`
	TenantID            string `json:"tenant_id"`
	BatchID             string `json:"batch_id"`
	PayoutInstructionID string `json:"payout_instruction_id,omitempty"`
	SourceType          string `json:"source_type"`
	SourceRef           string `json:"source_ref"`
	Description         string `json:"description"`
	AmountMinor         int64  `json:"amount_minor"`
	Currency            string `json:"currency"`
	// PayoutMode / PayoutVPA snapshot the per-payee rail choice of a bulk
	// batch so a retry pays the same destination with the same mode.
	PayoutMode string    `json:"payout_mode,omitempty"`
	PayoutVPA  string    `json:"payout_vpa,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// BatchSource is one read-only money movement pulled into a batch.
type BatchSource struct {
	SourceType  string
	SourceRef   string
	Description string
	AmountMinor int64
	Currency    string
}

// TotalRupees is the template-friendly batch total.
func (b SettlementBatch) TotalRupees() float64 { return RupeesFromPaise(b.TotalMinor) }

// AmountRupees is the template-friendly signed line amount.
func (l SettlementBatchLine) AmountRupees() float64 { return RupeesFromPaise(l.AmountMinor) }

const batchNumberSep = "|"

// BuildBatchNumber encodes payee and period: the settlement_batches table has
// no payee/period columns, and its (tenant_id, batch_number) UNIQUE gives
// prepare its idempotency key.
func BuildBatchNumber(payeeID string, from, to time.Time) string {
	return fmt.Sprintf("SB|%s|%s|%s", payeeID, from.Format("20060102"), to.Format("20060102"))
}

// BulkBatchPrefix marks a batch whose lines each pay one payee: one checker
// approval, N payout instructions, per-item results.
const BulkBatchPrefix = "BULK|"

// IsBulkBatchNumber reports whether the batch is a multi-payee bulk batch.
func IsBulkBatchNumber(number string) bool { return strings.HasPrefix(number, BulkBatchPrefix) }

// ParseBatchNumber reverses BuildBatchNumber. ok is false for foreign formats.
func ParseBatchNumber(number string) (payeeID string, from, to time.Time, ok bool) {
	parts := strings.Split(number, batchNumberSep)
	if len(parts) != 4 || parts[0] != "SB" {
		return "", time.Time{}, time.Time{}, false
	}
	from, errFrom := time.Parse("20060102", parts[2])
	to, errTo := time.Parse("20060102", parts[3])
	if errFrom != nil || errTo != nil {
		return "", time.Time{}, time.Time{}, false
	}
	return parts[1], from, to, true
}

// SettlementBatchRepository persists batches and pulls their read-only
// sources. Every method is tenant-scoped: a batch from another tenant is
// reported as ErrBatchNotFound, never returned.
type SettlementBatchRepository interface {
	// WithTransaction runs fn with all repository calls in one transaction.
	WithTransaction(ctx context.Context, fn func(context.Context) error) error

	CreateBatch(ctx context.Context, tenantID string, b *SettlementBatch) error
	AddLine(ctx context.Context, tenantID string, l *SettlementBatchLine) error
	UpdateTotals(ctx context.Context, tenantID, batchID string, totalMinor int64, lineCount int) error
	// UpdateBatchState is a compare-and-set: it only writes when the stored
	// state still matches expected (status, plus submitted_at NULL/not-NULL
	// for the approval states). It returns ErrBatchStateConflict when another
	// decision won the race.
	UpdateBatchState(ctx context.Context, tenantID, batchID string, expected, status BatchStatus, submittedAt, settledAt *time.Time) error

	GetBatch(ctx context.Context, tenantID, batchID string) (*SettlementBatch, error)
	GetBatchByNumber(ctx context.Context, tenantID, batchNumber string) (*SettlementBatch, error)
	ListBatches(ctx context.Context, tenantID, status string, limit, offset int) ([]SettlementBatch, error)

	// Read-only source pulls for [from, to). Sources claimed by any batch that
	// is not cancelled are excluded: a failed batch keeps its sources locked
	// until it is retried or rejected, so no second batch can pay them.
	PullSettlementCredits(ctx context.Context, tenantID, driverID string, from, to time.Time) ([]BatchSource, error)
	PullExpenseDebits(ctx context.Context, tenantID, driverID string, from, to time.Time) ([]BatchSource, error)
	PullAdvanceDebits(ctx context.Context, tenantID, driverID string, from, to time.Time) ([]BatchSource, error)

	// LinkPayoutInstruction stamps payout_instructions.settlement_batch_id.
	LinkPayoutInstruction(ctx context.Context, tenantID, batchID, payoutID string) error
	// LinkLinePayout stamps settlement_batch_lines.payout_instruction_id for
	// one bulk item so a retry never pays it again.
	LinkLinePayout(ctx context.Context, tenantID, lineID, payoutID string) error
	// HasPayoutInstruction reports whether a payout was already created for
	// the batch (money may have moved even when the local state says failed).
	HasPayoutInstruction(ctx context.Context, tenantID, batchID string) (bool, error)
}
