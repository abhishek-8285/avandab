// Package reconciliation matches incoming settlement/bank statement rows to
// invoices and payments. Items are ingested idempotently by
// (tenant, source, source_ref); match proposals carry a confidence score and a
// rationale; at most one proposal per item can be accepted, and accepting an
// invoice match posts the money through the payment recording use case.
package reconciliation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Item sources allowed by migration 00208.
var validSources = map[string]bool{
	"bank_statement": true, "razorpay": true, "tally": true,
	"sap": true, "manual": true, "other": true,
}

var (
	ErrTenantRequired   = errors.New("tenant is required")
	ErrInvalidInput     = errors.New("invalid reconciliation input")
	ErrNotFound         = errors.New("reconciliation item not found")
	ErrProposalNotFound = errors.New("reconciliation proposal not found")
	ErrAlreadyDecided   = errors.New("reconciliation proposal already decided")
	ErrTargetNotFound   = errors.New("match target not found")
)

// Item is one ingested statement/ledger line.
type Item struct {
	ID          string    `json:"id"`
	TenantID    string    `json:"tenant_id"`
	Source      string    `json:"source"`
	SourceRef   string    `json:"source_ref"`
	Direction   string    `json:"direction"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	OccurredAt  time.Time `json:"occurred_at"`
	Status      string    `json:"status"`
	RawJSON     string    `json:"raw_json"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// AmountMajor renders the minor-unit amount as rupees for templates.
func (i Item) AmountMajor() string { return fmt.Sprintf("%.2f", float64(i.AmountMinor)/100) }

// Proposal is a candidate match for an item.
type Proposal struct {
	ID           string     `json:"id"`
	TenantID     string     `json:"tenant_id"`
	ItemID       string     `json:"item_id"`
	Confidence   float64    `json:"confidence"`
	MatchType    string     `json:"match_type"`
	Status       string     `json:"status"`
	TargetTable  string     `json:"target_table"`
	TargetID     string     `json:"target_id"`
	ScoreDetails string     `json:"score_details"`
	DecidedBy    string     `json:"decided_by"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Rationale returns the human explanation stored in score_details.
func (p Proposal) Rationale() string {
	var d struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal([]byte(p.ScoreDetails), &d) == nil && d.Reason != "" {
		return d.Reason
	}
	return p.ScoreDetails
}

// DecidedAtString formats the decision time for templates.
func (p Proposal) DecidedAtString() string {
	if p.DecidedAt == nil || p.DecidedAt.IsZero() {
		return ""
	}
	return p.DecidedAt.Format("02-01-2006 15:04")
}

// IngestRow is one statement line to ingest.
type IngestRow struct {
	Source      string    `json:"source"`
	SourceRef   string    `json:"source_ref"`
	Direction   string    `json:"direction"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	OccurredAt  time.Time `json:"occurred_at"`
	RawJSON     string    `json:"raw_json"`
}

// MatchPayment is the payment the recorder should post for an accepted match.
type MatchPayment struct {
	TenantID    string
	InvoiceID   string
	AmountMinor int64
	Currency    string
	PaidAt      time.Time
	Method      string
	Reference   string
	Remarks     string
}

// PaymentRecorder posts a matched payment through the existing payment
// recording use case. Implemented by the payment application layer; kept as a
// narrow interface so reconciliation never writes payment rows itself.
type PaymentRecorder interface {
	RecordPayment(ctx context.Context, p MatchPayment) error
}

// AcceptCommand decides a proposal in favour of a match.
type AcceptCommand struct {
	TenantID     string
	ProposalID   string
	DecidedBy    string
	Reason       string
	ApplyPayment bool
}

// ManualMatchCommand creates and accepts a manual invoice match.
type ManualMatchCommand struct {
	TenantID  string
	ItemID    string
	InvoiceID string
	DecidedBy string
	Reason    string
}

// Service is the reconciliation application service.
type Service struct {
	db       *sql.DB
	payments PaymentRecorder
	newID    func() string
	now      func() time.Time
}

// NewService builds the service. payments may be nil in read-only setups;
// accepting an invoice match then only links it without posting money.
func NewService(db *sql.DB, payments PaymentRecorder) *Service {
	return &Service{
		db:       db,
		payments: payments,
		newID:    uuid.NewString,
		now:      time.Now,
	}
}

func (s *Service) nowString() string { return s.now().UTC().Format(time.RFC3339) }

// Ingest upserts statement rows keyed by (tenant, source, source_ref), so a
// replayed statement updates instead of duplicating. Returns rows processed.
func (s *Service) Ingest(ctx context.Context, tenantID string, rows []IngestRow) (int, error) {
	if tenantID == "" {
		return 0, ErrTenantRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	for _, row := range rows {
		source := strings.TrimSpace(row.Source)
		if !validSources[source] {
			return 0, fmt.Errorf("%w: unknown source %q", ErrInvalidInput, row.Source)
		}
		ref := strings.TrimSpace(row.SourceRef)
		if ref == "" {
			return 0, fmt.Errorf("%w: source_ref is required", ErrInvalidInput)
		}
		if row.AmountMinor < 0 {
			return 0, fmt.Errorf("%w: amount_minor must be >= 0", ErrInvalidInput)
		}
		direction := row.Direction
		if direction == "" {
			direction = "in"
		}
		if direction != "in" && direction != "out" {
			return 0, fmt.Errorf("%w: direction must be in or out", ErrInvalidInput)
		}
		currency := row.Currency
		if currency == "" {
			currency = "INR"
		}
		occurred := row.OccurredAt
		if occurred.IsZero() {
			occurred = s.now()
		}
		raw := row.RawJSON
		if raw == "" {
			raw = "{}"
		}
		if !json.Valid([]byte(raw)) {
			return 0, fmt.Errorf("%w: raw_json is not valid JSON", ErrInvalidInput)
		}

		_, err := tx.ExecContext(ctx, `
			INSERT INTO reconciliation_items
				(id, tenant_id, source, source_ref, direction, amount_minor, currency, occurred_at, raw_json, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (tenant_id, source, source_ref) DO UPDATE SET
				direction = excluded.direction,
				amount_minor = excluded.amount_minor,
				currency = excluded.currency,
				occurred_at = excluded.occurred_at,
				raw_json = excluded.raw_json,
				updated_at = excluded.updated_at`,
			s.newID(), tenantID, source, ref, direction, row.AmountMinor, currency,
			occurred.UTC().Format(time.RFC3339), raw, s.nowString())
		if err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(rows), nil
}

// ListItems returns tenant items, optionally filtered by status.
func (s *Service) ListItems(ctx context.Context, tenantID, status string, limit, offset int) ([]Item, int, error) {
	if tenantID == "" {
		return nil, 0, ErrTenantRequired
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	where := "tenant_id = ?"
	args := []any{tenantID}
	switch status {
	case "open":
		where += " AND status IN ('pending','proposed')"
	case "":
	default:
		where += " AND status = ?"
		args = append(args, status)
	}

	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM reconciliation_items WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, tenant_id, source, source_ref, direction, amount_minor, currency,
		       occurred_at, status, raw_json, created_at, updated_at
		FROM reconciliation_items WHERE `+where+`
		ORDER BY occurred_at DESC, id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items := make([]Item, 0, limit)
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, 0, err
		}
		items = append(items, it)
	}
	return items, total, rows.Err()
}

// GetItem returns one tenant-scoped item with its proposals.
func (s *Service) GetItem(ctx context.Context, tenantID, itemID string) (Item, []Proposal, error) {
	if tenantID == "" {
		return Item{}, nil, ErrTenantRequired
	}
	it, err := s.getItem(ctx, tenantID, itemID)
	if err != nil {
		return Item{}, nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, tenant_id, item_id, confidence, match_type, status, target_table,
		       target_id, score_details, decided_by, decided_at, created_at
		FROM reconciliation_proposals WHERE tenant_id = ? AND item_id = ?
		ORDER BY confidence DESC, created_at DESC`, tenantID, itemID)
	if err != nil {
		return Item{}, nil, err
	}
	defer rows.Close()

	proposals := []Proposal{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return Item{}, nil, err
		}
		proposals = append(proposals, p)
	}
	return it, proposals, rows.Err()
}

func (s *Service) getItem(ctx context.Context, tenantID, itemID string) (Item, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, source, source_ref, direction, amount_minor, currency,
		       occurred_at, status, raw_json, created_at, updated_at
		FROM reconciliation_items WHERE id = ? AND tenant_id = ?`, itemID, tenantID)
	it, err := scanItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	return it, err
}

// RejectProposal records a rejection; the audit row is kept.
func (s *Service) RejectProposal(ctx context.Context, tenantID, proposalID, decidedBy, reason string) error {
	if tenantID == "" {
		return ErrTenantRequired
	}
	if strings.TrimSpace(decidedBy) == "" {
		return fmt.Errorf("%w: decided_by is required", ErrInvalidInput)
	}
	p, err := s.getProposal(ctx, tenantID, proposalID)
	if err != nil {
		return err
	}
	if p.Status != "proposed" {
		return ErrAlreadyDecided
	}
	details := mergeReason(p.ScoreDetails, reason)
	res, err := s.db.ExecContext(ctx, `
		UPDATE reconciliation_proposals SET status = 'rejected', decided_by = ?, decided_at = ?, score_details = ?
		WHERE id = ? AND tenant_id = ? AND status = 'proposed'`,
		decidedBy, s.nowString(), details, proposalID, tenantID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAlreadyDecided
	}
	var open int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM reconciliation_proposals
		WHERE tenant_id = ? AND item_id = ? AND status IN ('proposed','accepted')`,
		tenantID, p.ItemID).Scan(&open); err == nil && open == 0 {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE reconciliation_items SET status = 'pending', updated_at = ?
			WHERE id = ? AND tenant_id = ? AND status = 'proposed'`, s.nowString(), p.ItemID, tenantID)
	}
	return nil
}

// ManualMatch creates a manual invoice proposal and accepts it, applying the
// payment through the recorder.
func (s *Service) ManualMatch(ctx context.Context, cmd ManualMatchCommand) (*Proposal, error) {
	if cmd.TenantID == "" {
		return nil, ErrTenantRequired
	}
	if strings.TrimSpace(cmd.DecidedBy) == "" {
		return nil, fmt.Errorf("%w: decided_by is required", ErrInvalidInput)
	}
	it, err := s.getItem(ctx, cmd.TenantID, cmd.ItemID)
	if err != nil {
		return nil, err
	}
	if it.Status == "matched" || it.Status == "resolved" {
		return nil, ErrAlreadyDecided
	}
	var exists int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM invoices WHERE id = ? AND tenant_id = ?`,
		cmd.InvoiceID, cmd.TenantID).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, ErrTargetNotFound
	}

	details, _ := json.Marshal(map[string]any{
		"reason":   "manually matched to invoice by operator",
		"rule":     "manual",
		"invoice":  cmd.InvoiceID,
		"operator": cmd.DecidedBy,
	})
	proposalID := s.newID()
	if _, err := s.db.ExecContext(ctx, `
		UPDATE reconciliation_proposals SET status = 'superseded'
		WHERE tenant_id = ? AND item_id = ? AND status = 'proposed'`, cmd.TenantID, cmd.ItemID); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO reconciliation_proposals
			(id, tenant_id, item_id, confidence, match_type, status, target_table, target_id, score_details)
		VALUES (?, ?, ?, 1, 'manual', 'proposed', 'invoices', ?, ?)`,
		proposalID, cmd.TenantID, cmd.ItemID, cmd.InvoiceID, string(details)); err != nil {
		return nil, err
	}
	return s.AcceptProposal(ctx, AcceptCommand{
		TenantID: cmd.TenantID, ProposalID: proposalID,
		DecidedBy: cmd.DecidedBy, Reason: cmd.Reason, ApplyPayment: true,
	})
}

// AcceptProposal accepts exactly one proposal per item and, for invoice
// matches, posts the payment through the recorder.
func (s *Service) AcceptProposal(ctx context.Context, cmd AcceptCommand) (*Proposal, error) {
	if cmd.TenantID == "" {
		return nil, ErrTenantRequired
	}
	if strings.TrimSpace(cmd.DecidedBy) == "" {
		return nil, fmt.Errorf("%w: decided_by is required", ErrInvalidInput)
	}
	p, err := s.getProposal(ctx, cmd.TenantID, cmd.ProposalID)
	if err != nil {
		return nil, err
	}
	it, err := s.getItem(ctx, cmd.TenantID, p.ItemID)
	if err != nil {
		return nil, err
	}
	if p.Status == "accepted" {
		// A previous accept committed but the payment may not have: retry it.
		// RecordPayment dedupes on the source reference, so this is safe.
		return s.finishAccepted(ctx, cmd, p, it)
	}
	if p.Status != "proposed" {
		return nil, ErrAlreadyDecided
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var accepted int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM reconciliation_proposals
		WHERE tenant_id = ? AND item_id = ? AND status = 'accepted'`,
		cmd.TenantID, p.ItemID).Scan(&accepted); err != nil {
		return nil, err
	}
	if accepted > 0 {
		return nil, ErrAlreadyDecided
	}

	now := s.now()
	details := mergeReason(p.ScoreDetails, cmd.Reason)
	res, err := tx.ExecContext(ctx, `
		UPDATE reconciliation_proposals
		SET status = 'accepted', decided_by = ?, decided_at = ?, score_details = ?
		WHERE id = ? AND tenant_id = ? AND status = 'proposed'`,
		cmd.DecidedBy, now.UTC().Format(time.RFC3339), details, p.ID, cmd.TenantID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrAlreadyDecided
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE reconciliation_proposals SET status = 'superseded'
		WHERE tenant_id = ? AND item_id = ? AND status = 'proposed'`, cmd.TenantID, p.ItemID); err != nil {
		return nil, err
	}
	// The item is only marked after the payment is recorded (finishAccepted):
	// a recorder failure must leave it retryable, never "matched" with no money.
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	p.Status = "accepted"
	p.DecidedBy = cmd.DecidedBy
	p.DecidedAt = &now
	p.ScoreDetails = details
	return s.finishAccepted(ctx, cmd, p, it)
}

// finishAccepted records the matched money and only then settles the item.
// It is safe to call again for an already-accepted proposal.
func (s *Service) finishAccepted(ctx context.Context, cmd AcceptCommand, p Proposal, it Item) (*Proposal, error) {
	if cmd.ApplyPayment {
		if err := s.applyMatch(ctx, it, p, cmd.Reason); err != nil {
			return &p, err
		}
	}
	status := "matched"
	if cmd.ApplyPayment && (p.TargetTable == "invoices" || p.TargetTable == "payments") {
		status = "resolved"
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE reconciliation_items SET status = ?, updated_at = ?
		WHERE id = ? AND tenant_id = ?`, status, s.nowString(), it.ID, cmd.TenantID); err != nil {
		return &p, err
	}
	return &p, nil
}

// applyMatch posts the money for an accepted invoice match. It never writes
// payment rows itself: the payment recording use case owns that.
func (s *Service) applyMatch(ctx context.Context, it Item, p Proposal, reason string) error {
	if p.TargetTable != "invoices" || it.Direction != "in" {
		return nil
	}
	if s.payments == nil {
		return fmt.Errorf("%w: payment recorder is not configured", ErrInvalidInput)
	}
	remarks := reason
	if strings.TrimSpace(remarks) == "" {
		remarks = "reconciliation " + it.Source + ":" + it.SourceRef
	}
	if err := s.payments.RecordPayment(ctx, MatchPayment{
		TenantID:    it.TenantID,
		InvoiceID:   p.TargetID,
		AmountMinor: it.AmountMinor,
		Currency:    it.Currency,
		PaidAt:      it.OccurredAt,
		Method:      methodForSource(it.Source),
		Reference:   it.SourceRef,
		Remarks:     remarks,
	}); err != nil {
		return fmt.Errorf("match accepted but payment not recorded: %w", err)
	}
	return nil
}

func methodForSource(source string) string {
	switch source {
	case "razorpay":
		return "razorpay"
	case "bank_statement", "tally", "sap":
		return "bank_transfer"
	}
	return "bank_transfer"
}

func (s *Service) getProposal(ctx context.Context, tenantID, proposalID string) (Proposal, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, item_id, confidence, match_type, status, target_table,
		       target_id, score_details, decided_by, decided_at, created_at
		FROM reconciliation_proposals WHERE id = ? AND tenant_id = ?`, proposalID, tenantID)
	p, err := scanProposal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Proposal{}, ErrProposalNotFound
	}
	return p, err
}

func mergeReason(details, reason string) string {
	m := map[string]any{}
	_ = json.Unmarshal([]byte(details), &m)
	if m == nil {
		m = map[string]any{}
	}
	if strings.TrimSpace(reason) != "" {
		m["decision_reason"] = reason
	}
	b, err := json.Marshal(m)
	if err != nil {
		return details
	}
	return string(b)
}

type scanner interface {
	Scan(dest ...any) error
}

func scanItem(row scanner) (Item, error) {
	var it Item
	var occurred, created, updated any
	err := row.Scan(&it.ID, &it.TenantID, &it.Source, &it.SourceRef, &it.Direction,
		&it.AmountMinor, &it.Currency, &occurred, &it.Status, &it.RawJSON, &created, &updated)
	if err != nil {
		return Item{}, err
	}
	it.OccurredAt = parseDBTime(occurred)
	it.CreatedAt = parseDBTime(created)
	it.UpdatedAt = parseDBTime(updated)
	return it, nil
}

func scanProposal(row scanner) (Proposal, error) {
	var p Proposal
	var decidedAt, createdAt any
	err := row.Scan(&p.ID, &p.TenantID, &p.ItemID, &p.Confidence, &p.MatchType, &p.Status,
		&p.TargetTable, &p.TargetID, &p.ScoreDetails, &p.DecidedBy, &decidedAt, &createdAt)
	if err != nil {
		return Proposal{}, err
	}
	if t := parseDBTime(decidedAt); !t.IsZero() {
		p.DecidedAt = &t
	}
	p.CreatedAt = parseDBTime(createdAt)
	return p, nil
}

func parseDBTime(v any) time.Time {
	var raw string
	switch t := v.(type) {
	case time.Time:
		return t
	case string:
		raw = t
	case []byte:
		raw = string(t)
	default:
		return time.Time{}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}
