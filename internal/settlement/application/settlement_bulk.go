package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/settlement/domain"
	"transport-app/internal/settlement/payout"
)

// BulkPayeeItem is one payee in a bulk payout batch. Mode is IMPS (default),
// NEFT, RTGS or UPI; UPI requires VPA.
type BulkPayeeItem struct {
	PayeeID   string  `json:"payee_id"`
	Amount    float64 `json:"amount"`
	Mode      string  `json:"mode,omitempty"`
	VPA       string  `json:"vpa,omitempty"`
	Narration string  `json:"narration,omitempty"`
}

// PrepareBulkRequest creates one bulk batch. IdempotencyKey makes the create
// retry-safe: the batch number is derived from it.
type PrepareBulkRequest struct {
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	Items          []BulkPayeeItem `json:"items"`
}

// maxBulkItems bounds one approval's fan-out.
const maxBulkItems = 500

// PrepareBulkBatch snapshots N payees into one batch awaiting a single checker
// approval. Each line carries its own rail mode and (for UPI) VPA.
func (s *SettlementBatchService) PrepareBulkBatch(ctx context.Context, tenantID, userID string, req PrepareBulkRequest) (*domain.SettlementBatch, error) {
	if tenantID == "" || userID == "" {
		return nil, errors.New("tenant_id and user are required")
	}
	if len(req.Items) == 0 {
		return nil, domain.ErrBatchEmpty
	}
	if len(req.Items) > maxBulkItems {
		return nil, fmt.Errorf("bulk batch limited to %d items", maxBulkItems)
	}

	seen := make(map[string]bool, len(req.Items))
	lines := make([]domain.SettlementBatchLine, 0, len(req.Items))
	var total int64
	for _, it := range req.Items {
		if it.PayeeID == "" {
			return nil, errors.New("payee_id is required for every bulk item")
		}
		if seen[it.PayeeID] {
			return nil, fmt.Errorf("duplicate payee %s in bulk batch", it.PayeeID)
		}
		seen[it.PayeeID] = true
		if it.Amount <= 0 {
			return nil, fmt.Errorf("bulk item %s: amount must be positive", it.PayeeID)
		}
		mode := payout.NormalizeMode(payout.Mode(it.Mode))
		if !mode.Valid() {
			return nil, fmt.Errorf("bulk item %s: %w: %q", it.PayeeID, payout.ErrInvalidMode, it.Mode)
		}
		if mode.IsUPI() && it.VPA == "" {
			return nil, fmt.Errorf("bulk item %s: vpa is required for UPI", it.PayeeID)
		}
		amountMinor := domain.PaiseFromRupees(it.Amount)
		if amountMinor <= 0 {
			return nil, fmt.Errorf("bulk item %s: amount rounds to zero", it.PayeeID)
		}
		total += amountMinor
		desc := it.Narration
		if desc == "" {
			desc = "Bulk payout to " + it.PayeeID
		}
		lines = append(lines, domain.SettlementBatchLine{
			ID: "sbl_" + uuid.NewString(), TenantID: tenantID,
			SourceType: "payout_instruction", SourceRef: "bulk:" + it.PayeeID,
			Description: desc, AmountMinor: amountMinor, Currency: "INR",
			PayoutMode: string(mode), PayoutVPA: it.VPA,
		})
	}

	number := domain.BulkBatchPrefix + uuid.NewString()
	if key := req.IdempotencyKey; key != "" {
		number = domain.BulkBatchPrefix + key
		if existing, err := s.repo.GetBatchByNumber(ctx, tenantID, number); err == nil {
			return existing, nil
		} else if !errors.Is(err, domain.ErrBatchNotFound) {
			return nil, err
		}
	}

	var batchID string
	err := s.repo.WithTransaction(ctx, func(ctx context.Context) error {
		now := time.Now().UTC()
		batch := &domain.SettlementBatch{
			ID: "sbat_" + uuid.NewString(), TenantID: tenantID,
			BatchNumber: number, Status: domain.BatchDraft, Currency: "INR",
			CreatedBy: userID, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.repo.CreateBatch(ctx, tenantID, batch); err != nil {
			return err
		}
		for i := range lines {
			lines[i].BatchID = batch.ID
			lines[i].CreatedAt = now
			if err := s.repo.AddLine(ctx, tenantID, &lines[i]); err != nil {
				return err
			}
		}
		if err := s.repo.UpdateTotals(ctx, tenantID, batch.ID, total, len(lines)); err != nil {
			return err
		}
		if err := s.repo.UpdateBatchState(ctx, tenantID, batch.ID, domain.BatchDraft, domain.BatchPendingApproval, nil, nil); err != nil {
			return err
		}
		batchID = batch.ID
		return nil
	})
	if err != nil {
		if isUniqueConflict(err) && req.IdempotencyKey != "" {
			return s.repo.GetBatchByNumber(ctx, tenantID, number)
		}
		return nil, err
	}
	return s.repo.GetBatch(ctx, tenantID, batchID)
}

// approveBulk pays every line of a bulk batch under one approval. Each line has
// a deterministic idempotency key, so retries converge: a line already linked
// is never paid again, and a failed one is retried. A partial failure marks the
// batch failed and returns ErrBatchPayoutPartial with per-item results.
func (s *SettlementBatchService) approveBulk(ctx context.Context, tenantID string, batch *domain.SettlementBatch, prior domain.BatchStatus) (*domain.SettlementBatch, error) {
	if !s.payout.PayoutRailEnabled() {
		return batch, ErrPayoutRailDisabled
	}

	results := make([]domain.BatchItemResult, 0, len(batch.Lines))
	failed := 0
	for _, line := range batch.Lines {
		item := domain.BatchItemResult{
			LineID: line.ID, PayeeID: bulkPayeeID(line), Mode: line.PayoutMode,
		}
		if line.PayoutInstructionID != "" {
			item.PayoutID, item.Status = line.PayoutInstructionID, "paid"
			results = append(results, item)
			continue
		}
		resp, err := s.payout.InitiatePayout(ctx, tenantID, item.PayeeID, InitiatePayoutRequest{
			IdempotencyKey: "sbat:" + batch.ID + ":" + line.ID,
			Amount:         domain.RupeesFromPaise(line.AmountMinor),
			Mode:           line.PayoutMode,
			VPA:            line.PayoutVPA,
		})
		if err != nil {
			item.Status, item.Error = "failed", err.Error()
			failed++
			results = append(results, item)
			continue
		}
		item.PayoutID, item.Status = resp.PayoutID, string(resp.Status)
		// A duplicate retry can converge on an earlier terminal failure. It is
		// not a success: never link it, or the batch would look paid.
		if resp.Status == domain.PayoutFailed || resp.Status == domain.PayoutReversed || resp.Status == domain.PayoutCancelled {
			item.Error = "payout " + resp.PayoutID + " is " + string(resp.Status) + "; reconcile before retrying"
			failed++
			results = append(results, item)
			continue
		}
		if err := s.repo.LinkPayoutInstruction(ctx, tenantID, batch.ID, resp.PayoutID); err != nil {
			item.Status, item.Error = "failed", "link payout: "+err.Error()
			failed++
			results = append(results, item)
			continue
		}
		if err := s.repo.LinkLinePayout(ctx, tenantID, line.ID, resp.PayoutID); err != nil {
			item.Status, item.Error = "failed", "link line: "+err.Error()
			failed++
			results = append(results, item)
			continue
		}
		results = append(results, item)
	}
	batch.Items = results

	target := domain.BatchProcessing
	if failed > 0 {
		target = domain.BatchFailed
	}
	if err := s.repo.UpdateBatchState(ctx, tenantID, batch.ID, prior, target, batch.SubmittedAt, nil); err != nil {
		if errors.Is(err, domain.ErrBatchStateConflict) && target == domain.BatchProcessing {
			if latest, gerr := s.repo.GetBatch(ctx, tenantID, batch.ID); gerr == nil && latest.Status == domain.BatchProcessing {
				return latest, nil
			}
		}
		return batch, err
	}
	batch.Status = target
	if failed > 0 {
		return batch, fmt.Errorf("%w: %d paid, %d failed", domain.ErrBatchPayoutPartial, len(results)-failed, failed)
	}
	return batch, nil
}

// bulkPayeeID recovers the payee from a bulk line's source ref.
func bulkPayeeID(line domain.SettlementBatchLine) string {
	const prefix = "bulk:"
	if len(line.SourceRef) > len(prefix) && line.SourceRef[:len(prefix)] == prefix {
		return line.SourceRef[len(prefix):]
	}
	return line.SourceRef
}
