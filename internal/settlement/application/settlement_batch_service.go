package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/settlement/domain"
)

// SettlementBatchService builds, approves and pays settlement batches.
//
// Source of truth for statuses is settlement_batches (00209). The migration's
// CHECK does not include the approval states, so domain.BatchStatus maps them
// onto 'submitted' + submitted_at; no schema change is required or made here.
//
// Payout: approval reuses SettlementAppService.InitiatePayout (verified bank
// account, wallet debit, provider dispatch, idempotency) and then links the
// resulting payout_instructions row to the batch.
type SettlementBatchService struct {
	repo   domain.SettlementBatchRepository
	payout *SettlementAppService
}

func NewSettlementBatchService(repo domain.SettlementBatchRepository, payout *SettlementAppService) *SettlementBatchService {
	return &SettlementBatchService{repo: repo, payout: payout}
}

// PrepareBatchRequest identifies the payee and the inclusive period to pull.
type PrepareBatchRequest struct {
	PayeeID string    `json:"payee_id"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
}

// PrepareBatch snapshots eligible settlements (credit), approved expenses and
// advances (debits) into a new batch and submits it for approval. It is
// idempotent on (payee, period): the batch number encodes both.
func (s *SettlementBatchService) PrepareBatch(ctx context.Context, tenantID, userID string, req PrepareBatchRequest) (*domain.SettlementBatch, error) {
	if tenantID == "" || req.PayeeID == "" || userID == "" {
		return nil, errors.New("tenant_id, payee_id and user are required")
	}
	if req.From.IsZero() || req.To.IsZero() || req.To.Before(req.From) {
		return nil, errors.New("a valid from/to period is required")
	}

	number := domain.BuildBatchNumber(req.PayeeID, req.From, req.To)
	if existing, err := s.repo.GetBatchByNumber(ctx, tenantID, number); err == nil {
		return existing, nil
	} else if !errors.Is(err, domain.ErrBatchNotFound) {
		return nil, err
	}

	var batchID string
	err := s.repo.WithTransaction(ctx, func(ctx context.Context) error {
		sources, err := s.pullSources(ctx, tenantID, req)
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			return domain.ErrBatchEmpty
		}

		now := time.Now().UTC()
		batch := &domain.SettlementBatch{
			ID: "sbat_" + uuid.NewString(), TenantID: tenantID,
			BatchNumber: number, PayeeID: req.PayeeID,
			PeriodFrom: req.From, PeriodTo: req.To,
			Status: domain.BatchDraft, Currency: "INR",
			CreatedBy: userID, CreatedAt: now, UpdatedAt: now,
		}
		if err := s.repo.CreateBatch(ctx, tenantID, batch); err != nil {
			return err
		}

		var total int64
		for _, src := range sources {
			line := &domain.SettlementBatchLine{
				ID: "sbl_" + uuid.NewString(), TenantID: tenantID, BatchID: batch.ID,
				SourceType: src.SourceType, SourceRef: src.SourceRef,
				Description: src.Description, AmountMinor: src.AmountMinor,
				Currency: src.Currency, CreatedAt: now,
			}
			if err := s.repo.AddLine(ctx, tenantID, line); err != nil {
				return err
			}
			total += src.AmountMinor
		}
		if err := s.repo.UpdateTotals(ctx, tenantID, batch.ID, total, len(sources)); err != nil {
			return err
		}

		// draft -> pending_approval (the only entry into the approval gate).
		if err := domain.BatchDraft.CanTransitionTo(domain.BatchPendingApproval); err != nil {
			return err
		}
		if err := s.repo.UpdateBatchState(ctx, tenantID, batch.ID, domain.BatchDraft, domain.BatchPendingApproval, nil, nil); err != nil {
			return err
		}
		batchID = batch.ID
		return nil
	})
	if err != nil {
		// Lost a concurrent prepare race: the winner's batch is authoritative.
		if isUniqueConflict(err) {
			return s.repo.GetBatchByNumber(ctx, tenantID, number)
		}
		return nil, err
	}
	return s.repo.GetBatch(ctx, tenantID, batchID)
}

func (s *SettlementBatchService) pullSources(ctx context.Context, tenantID string, req PrepareBatchRequest) ([]domain.BatchSource, error) {
	settlements, err := s.repo.PullSettlementCredits(ctx, tenantID, req.PayeeID, req.From, req.To)
	if err != nil {
		return nil, fmt.Errorf("pull settlements: %w", err)
	}
	expenses, err := s.repo.PullExpenseDebits(ctx, tenantID, req.PayeeID, req.From, req.To)
	if err != nil {
		return nil, fmt.Errorf("pull expenses: %w", err)
	}
	advances, err := s.repo.PullAdvanceDebits(ctx, tenantID, req.PayeeID, req.From, req.To)
	if err != nil {
		return nil, fmt.Errorf("pull advances: %w", err)
	}
	out := make([]domain.BatchSource, 0, len(settlements)+len(expenses)+len(advances))
	out = append(out, settlements...)
	out = append(out, expenses...)
	out = append(out, advances...)
	return out, nil
}

func (s *SettlementBatchService) GetBatch(ctx context.Context, tenantID, batchID string) (*domain.SettlementBatch, error) {
	if tenantID == "" || batchID == "" {
		return nil, domain.ErrBatchNotFound
	}
	return s.repo.GetBatch(ctx, tenantID, batchID)
}

func (s *SettlementBatchService) ListBatches(ctx context.Context, tenantID, status string, limit, offset int) ([]domain.SettlementBatch, error) {
	if tenantID == "" {
		return nil, errors.New("tenant is required")
	}
	return s.repo.ListBatches(ctx, tenantID, status, limit, offset)
}

// ApproveBatch is the checker step: maker != checker, then the payout is
// created through the existing rail and the batch moves to processing. It is
// idempotent: an already-processing/paid batch, or a retry whose payout exists
// under the deterministic key, converges to the same payout. Failed batches are
// retryable here (same idempotency key), so a payout error never strands money.
func (s *SettlementBatchService) ApproveBatch(ctx context.Context, tenantID, batchID, approverID string) (*domain.SettlementBatch, error) {
	if tenantID == "" || batchID == "" || approverID == "" {
		return nil, errors.New("tenant_id, batch_id and approver are required")
	}
	batch, err := s.repo.GetBatch(ctx, tenantID, batchID)
	if err != nil {
		return nil, err
	}

	switch batch.Status {
	case domain.BatchProcessing, domain.BatchPaid:
		return batch, nil
	case domain.BatchPendingApproval, domain.BatchApproved, domain.BatchFailed:
		// Maker-checker applies to every payout path, including resume and
		// retry: the creator can never pay their own batch.
		if batch.CreatedBy == approverID {
			return batch, domain.ErrBatchMakerChecker
		}
	default:
		return batch, fmt.Errorf("%w: cannot approve from %s", domain.ErrBatchIllegalTransition, batch.Status)
	}

	if batch.Status == domain.BatchPendingApproval {
		if err := batch.Status.CanTransitionTo(domain.BatchApproved); err != nil {
			return batch, err
		}
		now := time.Now().UTC()
		// CAS: a racing reject turns the batch cancelled and this loses.
		if err := s.repo.UpdateBatchState(ctx, tenantID, batchID, domain.BatchPendingApproval, domain.BatchApproved, &now, nil); err != nil {
			return batch, err
		}
		batch.Status, batch.SubmittedAt = domain.BatchApproved, &now
	}

	if batch.TotalMinor <= 0 {
		return batch, domain.ErrBatchNotPayable
	}
	if s.payout == nil {
		return batch, ErrPayoutRailDisabled
	}

	prior := batch.Status
	// Bulk batches pay one instruction per line under this single approval.
	if domain.IsBulkBatchNumber(batch.BatchNumber) {
		return s.approveBulk(ctx, tenantID, batch, prior)
	}
	payoutID, err := s.payBatch(ctx, batch)
	if err != nil {
		// A disabled/unconfigured rail is a retryable config state: keep the
		// approval so the batch is not burned. Real payout failures move to
		// failed, which is itself retryable and keeps sources locked.
		if !errors.Is(err, ErrPayoutRailDisabled) {
			if cerr := s.repo.UpdateBatchState(ctx, tenantID, batchID, prior, domain.BatchFailed, batch.SubmittedAt, nil); cerr == nil {
				batch.Status = domain.BatchFailed
			}
		}
		return batch, err
	}
	if err := s.repo.LinkPayoutInstruction(ctx, tenantID, batchID, payoutID); err != nil {
		return batch, err
	}
	if err := prior.CanTransitionTo(domain.BatchProcessing); err != nil {
		return batch, err
	}
	if err := s.repo.UpdateBatchState(ctx, tenantID, batchID, prior, domain.BatchProcessing, batch.SubmittedAt, nil); err != nil {
		// A concurrent resume may have reached processing first; that is the
		// same outcome, not a failure.
		if errors.Is(err, domain.ErrBatchStateConflict) {
			if latest, gerr := s.repo.GetBatch(ctx, tenantID, batchID); gerr == nil &&
				(latest.Status == domain.BatchProcessing || latest.Status == domain.BatchPaid) {
				return latest, nil
			}
		}
		return batch, err
	}
	return s.repo.GetBatch(ctx, tenantID, batchID)
}

// payBatch hands the batch total to the existing payout rail. The deterministic
// key makes retries return the same payout_instructions row.
func (s *SettlementBatchService) payBatch(ctx context.Context, batch *domain.SettlementBatch) (string, error) {
	resp, err := s.payout.InitiatePayout(ctx, batch.TenantID, batch.PayeeID, InitiatePayoutRequest{
		IdempotencyKey: "sbat:" + batch.ID,
		Amount:         domain.RupeesFromPaise(batch.TotalMinor),
	})
	if err != nil {
		return "", err
	}
	if resp == nil || resp.PayoutID == "" {
		return "", errors.New("payout rail returned no payout id")
	}
	return resp.PayoutID, nil
}

// RejectBatch is the checker's veto. The reason is not persisted (00209 has no
// column for it); it is echoed in the response only.
func (s *SettlementBatchService) RejectBatch(ctx context.Context, tenantID, batchID, approverID, _ string) (*domain.SettlementBatch, error) {
	if tenantID == "" || batchID == "" || approverID == "" {
		return nil, errors.New("tenant_id, batch_id and approver are required")
	}
	batch, err := s.repo.GetBatch(ctx, tenantID, batchID)
	if err != nil {
		return nil, err
	}
	if batch.Status == domain.BatchRejected {
		return batch, nil
	}
	if batch.CreatedBy == approverID {
		return batch, domain.ErrBatchMakerChecker
	}
	// Releasing sources is only safe when no payout was dispatched: a failed
	// batch with a payout must be retried/reconciled, never re-batched.
	if batch.Status == domain.BatchFailed || batch.Status == domain.BatchApproved {
		has, err := s.repo.HasPayoutInstruction(ctx, tenantID, batchID)
		if err != nil {
			return batch, err
		}
		if has {
			return batch, domain.ErrBatchPayoutExists
		}
	}
	if err := batch.Status.CanTransitionTo(domain.BatchRejected); err != nil {
		return batch, err
	}
	// CAS: a racing approve that already moved the batch to approved/processing
	// makes this fail instead of cancelling a batch that is being paid.
	if err := s.repo.UpdateBatchState(ctx, tenantID, batchID, batch.Status, domain.BatchRejected, nil, nil); err != nil {
		return batch, err
	}
	return s.repo.GetBatch(ctx, tenantID, batchID)
}

// MarkPaid records the manual confirmation that the rail settled the batch.
func (s *SettlementBatchService) MarkPaid(ctx context.Context, tenantID, batchID string) (*domain.SettlementBatch, error) {
	if tenantID == "" || batchID == "" {
		return nil, errors.New("tenant_id and batch_id are required")
	}
	batch, err := s.repo.GetBatch(ctx, tenantID, batchID)
	if err != nil {
		return nil, err
	}
	if batch.Status == domain.BatchPaid {
		return batch, nil
	}
	if err := batch.Status.CanTransitionTo(domain.BatchPaid); err != nil {
		return batch, err
	}
	now := time.Now().UTC()
	if err := s.repo.UpdateBatchState(ctx, tenantID, batchID, domain.BatchProcessing, domain.BatchPaid, batch.SubmittedAt, &now); err != nil {
		if errors.Is(err, domain.ErrBatchStateConflict) {
			if latest, gerr := s.repo.GetBatch(ctx, tenantID, batchID); gerr == nil && latest.Status == domain.BatchPaid {
				return latest, nil
			}
		}
		return batch, err
	}
	return s.repo.GetBatch(ctx, tenantID, batchID)
}
