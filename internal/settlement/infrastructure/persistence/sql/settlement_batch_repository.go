package sql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	appdb "transport-app/internal/database"
	"transport-app/internal/repository"
	"transport-app/internal/settlement/domain"
)

// SQLSettlementBatchRepository persists settlement batches (00209) with the
// same transaction/querier conventions as SQLSettlementRepository.
type SQLSettlementBatchRepository struct {
	db *sql.DB
}

func NewSQLSettlementBatchRepository(db *sql.DB) *SQLSettlementBatchRepository {
	return &SQLSettlementBatchRepository{db: db}
}

func (r *SQLSettlementBatchRepository) q(ctx context.Context) querier {
	if tx := repository.TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.db
}

// WithTransaction runs fn in one transaction, re-entrant on an ambient one.
func (r *SQLSettlementBatchRepository) WithTransaction(ctx context.Context, fn func(context.Context) error) error {
	if repository.TxFromContext(ctx) != nil {
		return fn(ctx)
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(repository.WithTxInContext(ctx, tx)); err != nil {
		return err
	}
	return tx.Commit()
}

const batchColumns = `id, tenant_id, batch_number, provider, status, currency,
	total_minor, line_count, created_by, submitted_at, settled_at, created_at, updated_at`

func scanBatch(row interface{ Scan(...any) error }) (*domain.SettlementBatch, error) {
	var b domain.SettlementBatch
	var status string
	var submittedAt, settledAt sql.NullTime
	if err := row.Scan(&b.ID, &b.TenantID, &b.BatchNumber, &b.Provider, &status, &b.Currency,
		&b.TotalMinor, &b.LineCount, &b.CreatedBy, &submittedAt, &settledAt,
		&b.CreatedAt, &b.UpdatedAt); err != nil {
		return nil, err
	}
	if submittedAt.Valid {
		b.SubmittedAt = &submittedAt.Time
	}
	if settledAt.Valid {
		b.SettledAt = &settledAt.Time
	}
	b.Status = domain.BatchStatusFromDB(status, b.SubmittedAt)
	if payee, from, to, ok := domain.ParseBatchNumber(b.BatchNumber); ok {
		b.PayeeID, b.PeriodFrom, b.PeriodTo = payee, from, to
	}
	return &b, nil
}

func (r *SQLSettlementBatchRepository) CreateBatch(ctx context.Context, tenantID string, b *domain.SettlementBatch) error {
	_, err := r.q(ctx).ExecContext(ctx, `
		INSERT INTO settlement_batches (
			id, tenant_id, batch_number, provider, status, currency,
			total_minor, line_count, created_by, submitted_at, settled_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		b.ID, tenantID, b.BatchNumber, b.Provider, b.Status.DBStatus(), b.Currency,
		b.TotalMinor, b.LineCount, b.CreatedBy, b.SubmittedAt, b.SettledAt, b.CreatedAt, b.UpdatedAt)
	return err
}

func (r *SQLSettlementBatchRepository) AddLine(ctx context.Context, tenantID string, l *domain.SettlementBatchLine) error {
	var payoutID any
	if l.PayoutInstructionID != "" {
		payoutID = l.PayoutInstructionID
	}
	_, err := r.q(ctx).ExecContext(ctx, `
		INSERT INTO settlement_batch_lines (
			id, tenant_id, batch_id, payout_instruction_id, source_type,
			source_ref, description, amount_minor, currency, payout_mode,
			payout_vpa, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		l.ID, tenantID, l.BatchID, payoutID, l.SourceType,
		l.SourceRef, l.Description, l.AmountMinor, l.Currency,
		l.PayoutMode, l.PayoutVPA, l.CreatedAt)
	return err
}

func (r *SQLSettlementBatchRepository) UpdateTotals(ctx context.Context, tenantID, batchID string, totalMinor int64, lineCount int) error {
	_, err := r.q(ctx).ExecContext(ctx, `
		UPDATE settlement_batches
		SET total_minor = $1, line_count = $2, updated_at = $3
		WHERE tenant_id = $4 AND id = $5`,
		totalMinor, lineCount, time.Now().UTC(), tenantID, batchID)
	return err
}

// UpdateBatchState is a compare-and-set on the expected state. pending and
// approved share the DB status 'submitted', so submitted_at (NULL vs set)
// discriminates them in the predicate.
func (r *SQLSettlementBatchRepository) UpdateBatchState(ctx context.Context, tenantID, batchID string, expected, status domain.BatchStatus, submittedAt, settledAt *time.Time) error {
	where := `tenant_id = $5 AND id = $6 AND status = $7`
	switch expected {
	case domain.BatchPendingApproval:
		where += ` AND submitted_at IS NULL`
	case domain.BatchApproved:
		where += ` AND submitted_at IS NOT NULL`
	}
	res, err := r.q(ctx).ExecContext(ctx, `
		UPDATE settlement_batches
		SET status = $1, submitted_at = $2, settled_at = $3, updated_at = $4
		WHERE `+where,
		status.DBStatus(), submittedAt, settledAt, time.Now().UTC(), tenantID, batchID, expected.DBStatus())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Distinguish "gone" from "changed by a concurrent decision".
		var exists int
		if qerr := r.q(ctx).QueryRowContext(ctx,
			`SELECT COUNT(*) FROM settlement_batches WHERE tenant_id = $1 AND id = $2`,
			tenantID, batchID).Scan(&exists); qerr != nil {
			return qerr
		}
		if exists == 0 {
			return domain.ErrBatchNotFound
		}
		return domain.ErrBatchStateConflict
	}
	return nil
}

func (r *SQLSettlementBatchRepository) GetBatch(ctx context.Context, tenantID, batchID string) (*domain.SettlementBatch, error) {
	b, err := scanBatch(r.q(ctx).QueryRowContext(ctx, `
		SELECT `+batchColumns+` FROM settlement_batches
		WHERE tenant_id = $1 AND id = $2`, tenantID, batchID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrBatchNotFound
		}
		return nil, err
	}
	if err := r.loadLines(ctx, tenantID, b); err != nil {
		return nil, err
	}
	return b, nil
}

func (r *SQLSettlementBatchRepository) GetBatchByNumber(ctx context.Context, tenantID, batchNumber string) (*domain.SettlementBatch, error) {
	b, err := scanBatch(r.q(ctx).QueryRowContext(ctx, `
		SELECT `+batchColumns+` FROM settlement_batches
		WHERE tenant_id = $1 AND batch_number = $2`, tenantID, batchNumber))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrBatchNotFound
		}
		return nil, err
	}
	if err := r.loadLines(ctx, tenantID, b); err != nil {
		return nil, err
	}
	return b, nil
}

func (r *SQLSettlementBatchRepository) loadLines(ctx context.Context, tenantID string, b *domain.SettlementBatch) error {
	rows, err := r.q(ctx).QueryContext(ctx, `
		SELECT id, tenant_id, batch_id, payout_instruction_id, source_type,
		       source_ref, description, amount_minor, currency, payout_mode,
		       payout_vpa, created_at
		FROM settlement_batch_lines
		WHERE tenant_id = $1 AND batch_id = $2
		ORDER BY created_at, id`, tenantID, b.ID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var l domain.SettlementBatchLine
		var payoutID sql.NullString
		if err := rows.Scan(&l.ID, &l.TenantID, &l.BatchID, &payoutID, &l.SourceType,
			&l.SourceRef, &l.Description, &l.AmountMinor, &l.Currency,
			&l.PayoutMode, &l.PayoutVPA, &l.CreatedAt); err != nil {
			return err
		}
		if payoutID.Valid {
			l.PayoutInstructionID = payoutID.String
		}
		b.Lines = append(b.Lines, l)
	}
	return rows.Err()
}

func (r *SQLSettlementBatchRepository) ListBatches(ctx context.Context, tenantID, status string, limit, offset int) ([]domain.SettlementBatch, error) {
	if limit <= 0 {
		limit = 50
	}
	where := "tenant_id = $1"
	args := []any{tenantID}
	switch domain.BatchStatus(status) {
	case "":
	case domain.BatchPendingApproval:
		where += " AND status = 'submitted' AND submitted_at IS NULL"
	case domain.BatchApproved:
		where += " AND status = 'submitted' AND submitted_at IS NOT NULL"
	case domain.BatchRejected:
		where += " AND status = 'cancelled'"
	default:
		args = append(args, status)
		where += fmt.Sprintf(" AND status = $%d", len(args))
	}
	args = append(args, limit, offset)
	rows, err := r.q(ctx).QueryContext(ctx, fmt.Sprintf(`
		SELECT %s FROM settlement_batches
		WHERE %s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d`, batchColumns, where, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.SettlementBatch
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// periodClause normalizes the mixed timestamp storage formats (RFC3339 from Go,
// 'YYYY-MM-DD HH:MM:SS' from CURRENT_TIMESTAMP). Postgres compares timestamptz
// directly; SQLite needs datetime() to normalize text.
func (r *SQLSettlementBatchRepository) periodClause(col string) string {
	if appdb.IsPostgres(r.db) {
		return fmt.Sprintf("%s >= $3 AND %s <= $4", col, col)
	}
	return fmt.Sprintf("datetime(CAST(%s AS TEXT)) >= datetime($3) AND datetime(CAST(%s AS TEXT)) <= datetime($4)", col, col)
}

func (r *SQLSettlementBatchRepository) PullSettlementCredits(ctx context.Context, tenantID, driverID string, from, to time.Time) ([]domain.BatchSource, error) {
	rows, err := r.q(ctx).QueryContext(ctx, `
		SELECT ds.id, COALESCE(ds.trip_id, ''), ds.net_payout
		FROM driver_settlements ds
		WHERE ds.tenant_id = $1 AND ds.driver_id = $2
		  AND `+r.periodClause("ds.created_at")+`
		  AND ds.net_payout > 0
		  AND ds.status IN ('pending', 'processing')
		  AND NOT EXISTS (
		      SELECT 1 FROM settlement_batch_lines l
		      JOIN settlement_batches b ON b.id = l.batch_id
		      WHERE l.tenant_id = ds.tenant_id
		        AND l.source_ref = 'driver_settlement:' || ds.id
		        AND b.status <> 'cancelled' -- failed batches stay locked: retry or reject them
		  )
		ORDER BY ds.created_at, ds.id`,
		tenantID, driverID, from.UTC().Format("2006-01-02 15:04:05"), to.UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.BatchSource
	for rows.Next() {
		var id, tripID string
		var amount float64
		if err := rows.Scan(&id, &tripID, &amount); err != nil {
			return nil, err
		}
		desc := "Settlement " + id
		if tripID != "" {
			desc += " (trip " + tripID + ")"
		}
		out = append(out, domain.BatchSource{
			SourceType: "other", SourceRef: "driver_settlement:" + id,
			Description: desc, AmountMinor: domain.PaiseFromRupees(amount), Currency: "INR",
		})
	}
	return out, rows.Err()
}

func (r *SQLSettlementBatchRepository) PullExpenseDebits(ctx context.Context, tenantID, driverID string, from, to time.Time) ([]domain.BatchSource, error) {
	rows, err := r.q(ctx).QueryContext(ctx, `
		SELECT de.id, de.category, de.amount
		FROM driver_expenses de
		WHERE de.tenant_id = $1 AND de.driver_id = $2
		  AND `+r.periodClause("de.created_at")+`
		  AND de.status = 'approved' AND de.amount > 0
		  AND NOT EXISTS (
		      SELECT 1 FROM settlement_batch_lines l
		      JOIN settlement_batches b ON b.id = l.batch_id
		      WHERE l.tenant_id = de.tenant_id
		        AND l.source_ref = 'driver_expense:' || de.id
		        AND b.status <> 'cancelled' -- failed batches stay locked: retry or reject them
		  )
		ORDER BY de.created_at, de.id`,
		tenantID, driverID, from.UTC().Format("2006-01-02 15:04:05"), to.UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.BatchSource
	for rows.Next() {
		var id, category string
		var amount float64
		if err := rows.Scan(&id, &category, &amount); err != nil {
			return nil, err
		}
		out = append(out, domain.BatchSource{
			SourceType: "expense", SourceRef: "driver_expense:" + id,
			Description: "Approved expense " + category + " " + id,
			AmountMinor: -domain.PaiseFromRupees(amount), Currency: "INR",
		})
	}
	return out, rows.Err()
}

func (r *SQLSettlementBatchRepository) PullAdvanceDebits(ctx context.Context, tenantID, driverID string, from, to time.Time) ([]domain.BatchSource, error) {
	rows, err := r.q(ctx).QueryContext(ctx, `
		SELECT dar.id, dar.reason, dar.amount
		FROM driver_advance_requests dar
		WHERE dar.tenant_id = $1 AND dar.driver_id = $2
		  AND `+r.periodClause("dar.requested_at")+`
		  AND dar.status = 'approved' AND dar.amount > 0
		  AND NOT EXISTS (
		      SELECT 1 FROM settlement_batch_lines l
		      JOIN settlement_batches b ON b.id = l.batch_id
		      WHERE l.tenant_id = dar.tenant_id
		        AND l.source_ref = 'driver_advance:' || dar.id
		        AND b.status <> 'cancelled' -- failed batches stay locked: retry or reject them
		  )
		ORDER BY dar.requested_at, dar.id`,
		tenantID, driverID, from.UTC().Format("2006-01-02 15:04:05"), to.UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.BatchSource
	for rows.Next() {
		var id, reason string
		var amount float64
		if err := rows.Scan(&id, &reason, &amount); err != nil {
			return nil, err
		}
		desc := "Advance " + id
		if reason != "" {
			desc += ": " + reason
		}
		out = append(out, domain.BatchSource{
			SourceType: "adjustment", SourceRef: "driver_advance:" + id,
			Description: desc, AmountMinor: -domain.PaiseFromRupees(amount), Currency: "INR",
		})
	}
	return out, rows.Err()
}

func (r *SQLSettlementBatchRepository) HasPayoutInstruction(ctx context.Context, tenantID, batchID string) (bool, error) {
	var n int
	err := r.q(ctx).QueryRowContext(ctx, `
		SELECT COUNT(*) FROM payout_instructions
		WHERE tenant_id = $1 AND settlement_batch_id = $2`, tenantID, batchID).Scan(&n)
	if err != nil {
		if strings.Contains(err.Error(), "settlement_batch_id") {
			return false, nil // older schema: no link column means no linked payout
		}
		return false, err
	}
	return n > 0, nil
}

func (r *SQLSettlementBatchRepository) LinkLinePayout(ctx context.Context, tenantID, lineID, payoutID string) error {
	res, err := r.q(ctx).ExecContext(ctx, `
		UPDATE settlement_batch_lines
		SET payout_instruction_id = $1
		WHERE tenant_id = $2 AND id = $3`,
		payoutID, tenantID, lineID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("settlement batch line %s not found for tenant", lineID)
	}
	return nil
}

func (r *SQLSettlementBatchRepository) LinkPayoutInstruction(ctx context.Context, tenantID, batchID, payoutID string) error {
	res, err := r.q(ctx).ExecContext(ctx, `
		UPDATE payout_instructions
		SET settlement_batch_id = $1, updated_at = $2
		WHERE tenant_id = $3 AND id = $4`,
		batchID, time.Now().UTC(), tenantID, payoutID)
	if err != nil {
		// Older/test schemas may predate 00209; surface a clear error instead
		// of silently leaving the payout unlinked.
		if strings.Contains(err.Error(), "settlement_batch_id") {
			return fmt.Errorf("payout_instructions.settlement_batch_id missing (apply migration 00209): %w", err)
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("payout instruction %s not found for tenant", payoutID)
	}
	return nil
}
