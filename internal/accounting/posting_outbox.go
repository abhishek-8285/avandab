package accounting

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/shared"
)

// Ledger posting outbox (migration 00234). A business write commits first;
// when the double-entry voucher then fails, the posting is persisted and
// retried by the worker instead of being lost to a warn log. Posting is
// idempotent per source document (00228), so replay is always safe.

// Outbox row statuses (mirror the CHECK in 00234).
const (
	PostingPending    = "pending"
	PostingProcessing = "processing"
	PostingDone       = "done"
	PostingFailed     = "failed"
)

const (
	// DefaultPostingMaxAttempts is when a row is dead-lettered to 'failed'.
	DefaultPostingMaxAttempts = 5
	// DefaultPostingBackoffBase is the first retry delay; it doubles per attempt.
	DefaultPostingBackoffBase = time.Minute
	// DefaultPostingStaleAfter returns a crashed worker's claim to the queue.
	DefaultPostingStaleAfter = 5 * time.Minute
	// DefaultPostingBatchSize caps rows claimed per tick.
	DefaultPostingBatchSize = 100
	// DefaultPostingWorkerInterval is how often the leader polls the queue.
	DefaultPostingWorkerInterval = 60 * time.Second
)

// PostingFailureHook is called once a posting is dead-lettered after max
// attempts (wired to the alerts pipeline in main).
type PostingFailureHook func(ctx context.Context, tenantID, sourceTable, sourceID string, err error)

// EnqueuePosting records a failed posting for retry. It is safe to call
// repeatedly: the 00234 partial unique index keeps one live row per source
// document and the insert is ON CONFLICT DO NOTHING.
func (s *Service) EnqueuePosting(ctx context.Context, tenantID, sourceTable, sourceID, payload string) error {
	tenantID = strings.TrimSpace(tenantID)
	sourceTable = strings.TrimSpace(sourceTable)
	sourceID = strings.TrimSpace(sourceID)
	if tenantID == "" || sourceTable == "" || sourceID == "" {
		return fmt.Errorf("%w: posting outbox needs tenant, source table and source id", ErrInvalid)
	}
	return s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO ledger_posting_outbox (id, tenant_id, source_table, source_id, payload)
			 VALUES ($1,$2,$3,$4,$5)
			 ON CONFLICT DO NOTHING`,
			uuid.NewString(), tenantID, sourceTable, sourceID, payload)
		if err != nil {
			return fmt.Errorf("accounting: enqueue posting: %w", err)
		}
		return nil
	})
}

// EnqueuePostingEvent serializes ev and enqueues it under sourceTable.
func (s *Service) EnqueuePostingEvent(ctx context.Context, tenantID, sourceTable string, ev PostingEvent) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("accounting: marshal posting event: %w", err)
	}
	return s.EnqueuePosting(ctx, tenantID, sourceTable, ev.ID, string(payload))
}

// SetPostingFailureHook wires the dead-letter alert (nil = no alert).
func (s *Service) SetPostingFailureHook(fn PostingFailureHook) {
	if s != nil {
		s.postingFailure = fn
	}
}

// ProcessDue claims due outbox rows with a compare-and-set and re-runs their
// posting. It returns how many rows were claimed and handled. When ctx carries
// a tenant only that tenant's rows are touched (manual trigger); a global-scope
// ctx (the worker) processes every tenant.
func (s *Service) ProcessDue(ctx context.Context, limit int) (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	if limit <= 0 {
		limit = DefaultPostingBatchSize
	}
	now := time.Now().UTC()
	tenant := string(shared.TenantIDFromContext(ctx))

	if err := s.reapStalePostingClaims(ctx, now, tenant); err != nil {
		return 0, err
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM ledger_posting_outbox
		 WHERE status = 'pending' AND next_attempt_at <= $1
		   AND ($2 = '' OR tenant_id = $2)
		 ORDER BY next_attempt_at, created_at
		 LIMIT $3`, now, tenant, limit)
	if err != nil {
		return 0, fmt.Errorf("accounting: poll posting outbox: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("accounting: scan posting outbox: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	processed := 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return processed, err
		}
		claimed, err := s.claimPosting(ctx, id, now)
		if err != nil {
			s.log.Error("accounting: claim posting outbox row failed", "id", id, "error", err)
			continue
		}
		if !claimed {
			continue // another worker won the CAS
		}
		processed++
		if err := s.processClaimedPosting(ctx, id, now); err != nil {
			s.log.Error("accounting: posting retry failed", "id", id, "error", err)
		}
	}
	return processed, nil
}

// RunPostingWorker is the leader-elected loop (runLeadered in main).
func (s *Service) RunPostingWorker(ctx context.Context) {
	if s.DB() == nil {
		s.log.Warn("ledger posting outbox worker disabled: nil database")
		return
	}
	ticker := time.NewTicker(DefaultPostingWorkerInterval)
	defer ticker.Stop()
	s.log.Info("ledger posting outbox worker started", "interval", DefaultPostingWorkerInterval.String())
	for {
		if n, err := s.ProcessDue(ctx, DefaultPostingBatchSize); err != nil {
			s.log.Error("ledger posting outbox: process due failed", "error", err)
		} else if n > 0 {
			s.log.Info("ledger posting outbox: processed", "count", n)
		}
		select {
		case <-ctx.Done():
			s.log.Info("ledger posting outbox worker stopped")
			return
		case <-ticker.C:
		}
	}
}

// reapStalePostingClaims returns rows stuck in 'processing' (worker died
// mid-post) to 'pending'. Re-posting them is safe: the source document guard
// in 00228 makes a replay a no-op.
func (s *Service) reapStalePostingClaims(ctx context.Context, now time.Time, tenant string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE ledger_posting_outbox
		 SET status = 'pending', claimed_at = NULL, updated_at = $1
		 WHERE status = 'processing' AND claimed_at < $2
		   AND ($3 = '' OR tenant_id = $3)`,
		now, now.Add(-DefaultPostingStaleAfter), tenant)
	if err != nil {
		return fmt.Errorf("accounting: reap posting claims: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.log.Warn("ledger posting outbox: reaped stale claims", "count", n)
	}
	return nil
}

// claimPosting is the CAS: exactly one worker flips pending -> processing.
func (s *Service) claimPosting(ctx context.Context, id string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE ledger_posting_outbox
		 SET status = 'processing', claimed_at = $1, updated_at = $1
		 WHERE id = $2 AND status = 'pending'`, now, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// processClaimedPosting replays the posting for one claimed row and records
// done, a backed-off retry, or a dead letter.
func (s *Service) processClaimedPosting(ctx context.Context, id string, now time.Time) error {
	var (
		tenantID, sourceTable, sourceID, payload string
		attempts                                 int
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT tenant_id, source_table, source_id, payload, attempts
		 FROM ledger_posting_outbox WHERE id = $1 AND status = 'processing'`, id).
		Scan(&tenantID, &sourceTable, &sourceID, &payload, &attempts)
	if err != nil {
		return fmt.Errorf("load claimed row: %w", err)
	}

	postCtx := shared.ContextWithTenantID(ctx, shared.TenantID(tenantID))
	postErr := s.postOutboxed(postCtx, sourceTable, payload)

	if postErr == nil {
		_, err := s.db.ExecContext(ctx,
			`UPDATE ledger_posting_outbox
			 SET status = 'done', last_error = NULL, updated_at = $1
			 WHERE id = $2 AND status = 'processing'`, now, id)
		if err != nil {
			return fmt.Errorf("mark posting done: %w", err)
		}
		return nil
	}

	attempts++
	status := PostingPending
	next := now.Add(postingBackoff(attempts))
	if attempts >= DefaultPostingMaxAttempts {
		status = PostingFailed
	}
	_, uerr := s.db.ExecContext(ctx,
		`UPDATE ledger_posting_outbox
		 SET status = $1, attempts = $2, next_attempt_at = $3, last_error = $4, updated_at = $5
		 WHERE id = $6 AND status = 'processing'`,
		status, attempts, next, postErr.Error(), now, id)
	if uerr != nil {
		return fmt.Errorf("mark posting failed: %w (post error: %v)", uerr, postErr)
	}
	if status == PostingFailed && s.postingFailure != nil {
		s.postingFailure(postCtx, tenantID, sourceTable, sourceID, postErr)
	}
	return postErr
}

// postOutboxed replays the payload through the posting path that matches the
// source table.
func (s *Service) postOutboxed(ctx context.Context, sourceTable, payload string) error {
	if strings.TrimSpace(payload) == "" {
		return fmt.Errorf("%w: empty posting payload", ErrInvalid)
	}
	var ev PostingEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return fmt.Errorf("%w: bad posting payload: %v", ErrInvalid, err)
	}
	return s.Poster().postBySource(ctx, sourceTable, ev)
}

// postBySource maps a source document onto its double-entry posting path.
func (p *Poster) postBySource(ctx context.Context, sourceTable string, ev PostingEvent) error {
	switch sourceTable {
	case "invoices":
		return p.InvoiceGenerated(ctx, ev)
	case "payments":
		return p.PaymentReceived(ctx, ev)
	case "credit_notes":
		return p.CreditNoteIssued(ctx, ev)
	case "driver_expenses":
		return p.KharchaApproved(ctx, ev)
	case "driver_settlements":
		return p.SettlementRecorded(ctx, ev)
	default:
		return fmt.Errorf("%w: no posting path for source %q", ErrInvalid, sourceTable)
	}
}

// postingBackoff is exponential from the base, capped at 24h.
func postingBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := DefaultPostingBackoffBase
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= 24*time.Hour {
			return 24 * time.Hour
		}
	}
	return d
}
