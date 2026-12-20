package reconciliation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	appdb "transport-app/internal/database"
)

// candidate is a match found by one rule before it becomes a proposal.
type candidate struct {
	targetTable string
	targetID    string
	confidence  float64
	matchType   string
	rule        string
	reason      string
}

// GenerateProposals (re)builds the proposal set for one item, superseding the
// previous undecided ones. Items already matched are not re-proposed.
func (s *Service) GenerateProposals(ctx context.Context, tenantID, itemID string) ([]Proposal, error) {
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	it, err := s.getItem(ctx, tenantID, itemID)
	if err != nil {
		return nil, err
	}
	if it.Status == "matched" || it.Status == "resolved" {
		return nil, ErrAlreadyDecided
	}

	candidates, err := s.findCandidates(ctx, it)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		UPDATE reconciliation_proposals SET status = 'superseded'
		WHERE tenant_id = ? AND item_id = ? AND status = 'proposed'`, tenantID, itemID); err != nil {
		return nil, err
	}

	proposals := make([]Proposal, 0, len(candidates))
	for _, c := range candidates {
		details, err := json.Marshal(map[string]any{
			"reason": c.reason,
			"rule":   c.rule,
		})
		if err != nil {
			return nil, err
		}
		p := Proposal{
			ID:           s.newID(),
			TenantID:     tenantID,
			ItemID:       itemID,
			Confidence:   c.confidence,
			MatchType:    c.matchType,
			Status:       "proposed",
			TargetTable:  c.targetTable,
			TargetID:     c.targetID,
			ScoreDetails: string(details),
			CreatedAt:    s.now(),
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO reconciliation_proposals
				(id, tenant_id, item_id, confidence, match_type, status, target_table, target_id, score_details, created_at)
			VALUES (?, ?, ?, ?, ?, 'proposed', ?, ?, ?, ?)`,
			p.ID, tenantID, itemID, p.Confidence, p.MatchType, p.TargetTable, p.TargetID,
			p.ScoreDetails, p.CreatedAt.UTC().Format(time.RFC3339)); err != nil {
			return nil, err
		}
		proposals = append(proposals, p)
	}

	if len(proposals) > 0 {
		if _, err := tx.ExecContext(ctx, `
			UPDATE reconciliation_items SET status = 'proposed', updated_at = ?
			WHERE id = ? AND tenant_id = ? AND status IN ('pending','proposed','ignored')`,
			s.nowString(), itemID, tenantID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return proposals, nil
}

// findCandidates runs the matching rules. Incoming money is matched against
// outstanding invoices and recorded payments; outgoing rows get no automatic
// candidates (they are matched manually).
func (s *Service) findCandidates(ctx context.Context, it Item) ([]candidate, error) {
	if it.Direction != "in" {
		return nil, nil
	}
	occurred := it.OccurredAt
	if occurred.IsZero() {
		occurred = s.now()
	}
	from := occurred.AddDate(0, 0, -3).Format("2006-01-02")
	to := occurred.AddDate(0, 0, 3).Format("2006-01-02")
	amount := float64(it.AmountMinor) / 100
	ref := strings.TrimSpace(it.SourceRef)

	// Calendar-day comparisons have no portable spelling: date() on sqlite,
	// an explicit ::date cast on postgres.
	invoiceDate := "date(created_at) BETWEEN date(?) AND date(?)"
	paymentDate := "date(payment_date) BETWEEN date(?) AND date(?)"
	if appdb.IsPostgres(s.db) {
		invoiceDate = "created_at::date BETWEEN ?::date AND ?::date"
		paymentDate = "payment_date::date BETWEEN ?::date AND ?::date"
	}

	found := map[string]candidate{}
	add := func(c candidate) {
		key := c.targetTable + ":" + c.targetID
		if prev, ok := found[key]; ok {
			if c.confidence > prev.confidence {
				c.reason = prev.reason + "; " + c.reason
				found[key] = c
			} else {
				prev.reason += "; " + c.reason
				found[key] = prev
			}
			return
		}
		found[key] = c
	}

	if ref != "" {
		// 1. Exact reference: the statement line names the invoice.
		rows, err := s.db.QueryContext(ctx, `
			SELECT id, invoice_number FROM invoices
			WHERE tenant_id = ? AND lower(trim(invoice_number)) = lower(trim(?))
			LIMIT 5`, it.TenantID, ref)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, number string
			if err := rows.Scan(&id, &number); err != nil {
				return nil, err
			}
			add(candidate{targetTable: "invoices", targetID: id, confidence: 0.95, matchType: "exact",
				rule: "exact_reference", reason: "invoice number " + number + " matches statement reference"})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}

		// 2. Exact reference on an already recorded payment.
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, reference FROM payments
			WHERE tenant_id = ? AND lower(trim(COALESCE(reference,''))) = lower(trim(?))
			LIMIT 5`, it.TenantID, ref)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, reference string
			if err := rows.Scan(&id, &reference); err != nil {
				return nil, err
			}
			add(candidate{targetTable: "payments", targetID: id, confidence: 0.95, matchType: "exact",
				rule: "exact_reference", reason: "payment reference " + reference + " matches statement reference"})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// 3. Exact amount + nearby date against an outstanding invoice.
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, invoice_number, (total - paid_amount) FROM invoices
		WHERE tenant_id = ? AND payment_status != 'paid'
		  AND ABS((total - paid_amount) - ?) < 0.01
		  AND `+invoiceDate+`
		LIMIT 10`, it.TenantID, amount, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, number string
		var outstanding float64
		if err := rows.Scan(&id, &number, &outstanding); err != nil {
			return nil, err
		}
		add(candidate{targetTable: "invoices", targetID: id, confidence: 0.80, matchType: "fuzzy",
			rule: "amount_date", reason: fmt.Sprintf("outstanding %.2f on invoice %s matches amount within date window", outstanding, number)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 4. Exact amount + same day against a recorded payment.
	rows, err = s.db.QueryContext(ctx, `
		SELECT id, invoice_id FROM payments
		WHERE tenant_id = ? AND ABS(amount - ?) < 0.01
		  AND `+paymentDate+`
		LIMIT 10`, it.TenantID, amount, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, invoiceID string
		if err := rows.Scan(&id, &invoiceID); err != nil {
			return nil, err
		}
		add(candidate{targetTable: "payments", targetID: id, confidence: 0.85, matchType: "fuzzy",
			rule: "amount_date", reason: "recorded payment on invoice " + invoiceID + " matches amount and date"})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 5. Customer/invoice hint embedded in the narration.
	hint := strings.TrimSpace(ref + " " + it.RawJSON)
	if hint != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT i.id, i.invoice_number, c.name FROM invoices i
			JOIN customers c ON c.id = i.customer_id
			WHERE i.tenant_id = ? AND i.payment_status != 'paid'
			  AND (lower(?) LIKE '%' || lower(i.invoice_number) || '%'
			       OR lower(?) LIKE '%' || lower(c.name) || '%')
			LIMIT 10`, it.TenantID, hint, hint)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, number, customer string
			if err := rows.Scan(&id, &number, &customer); err != nil {
				return nil, err
			}
			if len(strings.TrimSpace(number)) < 3 || len(strings.TrimSpace(customer)) < 3 {
				continue
			}
			add(candidate{targetTable: "invoices", targetID: id, confidence: 0.60, matchType: "rule",
				rule: "customer_hint", reason: "statement text mentions invoice " + number + " or customer " + customer})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	result := make([]candidate, 0, len(found))
	for _, c := range found {
		result = append(result, c)
	}
	// Stable order for deterministic tests: confidence desc, target asc.
	for i := 1; i < len(result); i++ {
		for j := i; j > 0; j-- {
			a, b := result[j-1], result[j]
			if a.confidence < b.confidence || (a.confidence == b.confidence && a.targetTable+":"+a.targetID > b.targetTable+":"+b.targetID) {
				result[j-1], result[j] = b, a
			} else {
				break
			}
		}
	}
	return result, nil
}
