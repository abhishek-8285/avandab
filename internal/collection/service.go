// Package collection implements the collections agent: dunning sweeps over
// overdue invoices, per-invoice cases, promises to pay, a message log and
// terminal outcomes. Every read and write is scoped to the tenant carried on
// the context; ids are never an authorization boundary.
package collection

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/comm"
	"transport-app/internal/repository"
	"transport-app/internal/shared"
)

// Active case statuses; the schema's partial unique index allows one per invoice.
const activeStatuses = "('open','contacting','promised','escalated')"

// Terminal case statuses; updates carry this predicate so a stale read can
// never overwrite a terminal decision.
const terminalStatuses = "('resolved','closed','written_off')"

var (
	ErrTenantRequired = errors.New("collection: tenant required")
	ErrCaseNotFound   = errors.New("collection: case not found")
	ErrCaseClosed     = errors.New("collection: case already closed")
	ErrInvalidPromise = errors.New("collection: promise needs a positive amount and a future due date")
	ErrInvalidOutcome = errors.New("collection: unknown outcome")
)

var validOutcomes = map[string]bool{
	"paid": true, "partial_payment": true, "promise_to_pay": true,
	"disputed": true, "unreachable": true, "escalated": true,
	"written_off": true, "closed": true,
}

// outcomeReward is the label reward fed to the agent RL loop. The outcomes
// table has no reward column (schema 00207 is authoritative and migrations
// are append-only), so the reward is derived on read and returned to callers;
// run aggregates are persisted in collection_runs.stats_json.
var outcomeReward = map[string]float64{
	"paid":            1.0,
	"partial_payment": 0.6,
	"promise_to_pay":  0.5,
	"escalated":       0.2,
	"disputed":        0.1,
	"unreachable":     0.05,
	"closed":          0.0,
	"written_off":     -0.5,
}

// Service owns the collections persistence and business rules.
type Service struct {
	db *sql.DB
}

func NewService(db *sql.DB) *Service { return &Service{db: db} }

// Case is one dunning case joined with its invoice and customer labels.
type Case struct {
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	InvoiceID        string     `json:"invoice_id"`
	InvoiceNumber    string     `json:"invoice_number"`
	CustomerID       string     `json:"customer_id"`
	CustomerName     string     `json:"customer_name"`
	RunID            string     `json:"run_id"`
	Status           string     `json:"status"`
	Priority         string     `json:"priority"`
	OutstandingMinor int64      `json:"outstanding_minor"`
	OutstandingINR   string     `json:"outstanding_inr"`
	PromisedMinor    *int64     `json:"promised_minor,omitempty"`
	PromisedINR      string     `json:"promised_inr,omitempty"`
	PromiseDueAt     *time.Time `json:"promise_due_at,omitempty"`
	NextActionAt     *time.Time `json:"next_action_at,omitempty"`
	OpenedAt         time.Time  `json:"opened_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// Message is one logged outbound/inbound dunning message.
type Message struct {
	ID        string     `json:"id"`
	Direction string     `json:"direction"`
	Channel   string     `json:"channel"`
	Status    string     `json:"status"`
	Subject   string     `json:"subject"`
	Body      string     `json:"body"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// Outcome is one labelled case outcome. Reward is derived, not stored.
type Outcome struct {
	ID          string    `json:"id"`
	CaseID      string    `json:"case_id"`
	Outcome     string    `json:"outcome"`
	AmountMinor int64     `json:"amount_minor"`
	AmountINR   string    `json:"amount_inr"`
	Notes       string    `json:"notes"`
	RecordedBy  string    `json:"recorded_by"`
	Reward      float64   `json:"reward"`
	RecordedAt  time.Time `json:"recorded_at"`
}

// CaseDetail is the case desk view: case plus its message and outcome trail.
type CaseDetail struct {
	Case     Case      `json:"case"`
	Messages []Message `json:"messages"`
	Outcomes []Outcome `json:"outcomes"`
}

// CaseFilter narrows the desk list.
type CaseFilter struct {
	Status   string
	Priority string
	Query    string
	Limit    int
	Offset   int
}

// SweepResult is persisted in collection_runs.stats_json and returned to the
// admin trigger.
type SweepResult struct {
	RunID     string `json:"run_id"`
	Scanned   int    `json:"scanned"`
	Opened    int    `json:"opened"`
	Messaged  int    `json:"messaged"`
	Escalated int    `json:"escalated"`
	Errors    int    `json:"errors"`
}

type overdueInvoice struct {
	ID           string
	Number       string
	CustomerID   string
	CustomerName string
	Email        string
	Phone        string
	Total        float64
	Paid         float64
	Due          time.Time
	DaysOverdue  int
	Outstanding  int64
}

func tenantFrom(ctx context.Context) (string, error) {
	t, err := shared.RequireTenantID(ctx)
	if err != nil {
		return "", ErrTenantRequired
	}
	return string(t), nil
}

func dbTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func moneyINR(minor int64) string { return fmt.Sprintf("%.2f", float64(minor)/100) }

func parseDBTime(ns sql.NullString) *time.Time {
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
	if t := parseDBTime(ns); t != nil {
		return *t
	}
	return time.Time{}
}

// stageFor maps days overdue to the dunning stage and priority. Stages only
// move forward in Sweep; a live promise holds the case at "promised".
func stageFor(days int) (status, priority string) {
	switch {
	case days >= 30:
		return "escalated", "urgent"
	case days >= 15:
		return "contacting", "high"
	case days >= 7:
		return "contacting", "normal"
	default:
		return "open", "low"
	}
}

func statusRank(s string) int {
	switch s {
	case "open":
		return 0
	case "contacting":
		return 1
	case "promised":
		return 2
	case "escalated":
		return 3
	default:
		return -1
	}
}

func priorityRank(p string) int {
	switch p {
	case "low":
		return 0
	case "normal":
		return 1
	case "high":
		return 2
	case "urgent":
		return 3
	default:
		return 0
	}
}

func isTerminalStatus(s string) bool {
	return s == "resolved" || s == "closed" || s == "written_off"
}

func caseStatusForOutcome(outcome string) (status string, terminal bool) {
	switch outcome {
	case "paid":
		return "resolved", true
	case "written_off":
		return "written_off", true
	case "closed":
		return "closed", true
	case "promise_to_pay":
		return "promised", false
	case "escalated":
		return "escalated", false
	case "disputed", "unreachable":
		return "contacting", false
	case "partial_payment":
		return "open", false
	default:
		return "", false
	}
}

func dunningMessage(inv overdueInvoice, stage string) (subject, body string) {
	name := inv.CustomerName
	if name == "" {
		name = "customer"
	}
	subject = fmt.Sprintf("Payment reminder: invoice %s", inv.Number)
	switch stage {
	case "escalated":
		subject = fmt.Sprintf("Final reminder: invoice %s is %d days overdue", inv.Number, inv.DaysOverdue)
		body = fmt.Sprintf("Dear %s, invoice %s has an outstanding balance of INR %s and is %d days overdue. Please clear it immediately to avoid service suspension.", name, inv.Number, moneyINR(inv.Outstanding), inv.DaysOverdue)
	case "contacting":
		subject = fmt.Sprintf("Overdue invoice %s", inv.Number)
		body = fmt.Sprintf("Dear %s, invoice %s is %d days overdue. Outstanding balance: INR %s. Please arrange payment or contact us with a payment plan.", name, inv.Number, inv.DaysOverdue, moneyINR(inv.Outstanding))
	default:
		body = fmt.Sprintf("Dear %s, a gentle reminder that invoice %s is due. Outstanding balance: INR %s.", name, inv.Number, moneyINR(inv.Outstanding))
	}
	return subject, body
}

// Sweep opens cases for overdue invoices, escalates stale ones and logs the
// dunning message. It is idempotent: a second run with unchanged data opens no
// case and sends no message.
func (s *Service) Sweep(ctx context.Context, triggeredBy string) (SweepResult, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return SweepResult{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SweepResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	res := SweepResult{RunID: uuid.NewString()}
	if _, err := tx.ExecContext(ctx, `INSERT INTO collection_runs
		(id, tenant_id, run_type, status, triggered_by, started_at)
		VALUES ($1, $2, 'sweep', 'running', $3, CURRENT_TIMESTAMP)`,
		res.RunID, tenant, triggeredBy); err != nil {
		return SweepResult{}, err
	}

	overdue, err := loadOverdueInvoices(ctx, tx, tenant, now)
	if err != nil {
		return SweepResult{}, err
	}
	res.Scanned = len(overdue)

	for _, inv := range overdue {
		if inv.Outstanding == 0 {
			continue
		}
		if err := s.sweepInvoice(ctx, tx, tenant, res.RunID, inv, now, &res); err != nil {
			return SweepResult{}, err
		}
	}

	stats, _ := json.Marshal(res)
	if _, err := tx.ExecContext(ctx, `UPDATE collection_runs
		SET status = 'completed', finished_at = CURRENT_TIMESTAMP,
		    scanned_count = $1, opened_count = $2, messaged_count = $3,
		    error_count = $4, stats_json = $5
		WHERE id = $6 AND tenant_id = $7`,
		res.Scanned, res.Opened, res.Messaged, res.Errors, string(stats), res.RunID, tenant); err != nil {
		return SweepResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SweepResult{}, err
	}
	return res, nil
}

func loadOverdueInvoices(ctx context.Context, tx *sql.Tx, tenant string, now time.Time) ([]overdueInvoice, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.id, i.invoice_number, i.customer_id,
			COALESCE(c.name, ''), c.email, c.phone, i.total, i.paid_amount, i.due_date
		FROM invoices i
		LEFT JOIN customers c ON c.id = i.customer_id AND c.tenant_id = i.tenant_id
		WHERE i.tenant_id = $1 AND i.payment_status <> 'paid'
		  AND i.due_date IS NOT NULL
		  AND i.due_date < CURRENT_TIMESTAMP`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var overdue []overdueInvoice
	for rows.Next() {
		var inv overdueInvoice
		var name, email, phone, due sql.NullString
		var paid sql.NullFloat64
		if err := rows.Scan(&inv.ID, &inv.Number, &inv.CustomerID, &name, &email, &phone,
			&inv.Total, &paid, &due); err != nil {
			return nil, err
		}
		inv.CustomerName = name.String
		inv.Email = strings.TrimSpace(email.String)
		inv.Phone = strings.TrimSpace(phone.String)
		if paid.Valid {
			inv.Paid = paid.Float64
		}
		if t := parseDBTime(due); t != nil {
			inv.Due = *t
		}
		if inv.Due.IsZero() {
			continue
		}
		inv.DaysOverdue = int(now.Sub(inv.Due).Hours() / 24)
		if inv.DaysOverdue < 0 {
			inv.DaysOverdue = 0
		}
		inv.Outstanding = shared.FloatToMoney(inv.Total, "INR").Amount -
			shared.FloatToMoney(inv.Paid, "INR").Amount
		if inv.Outstanding < 0 {
			inv.Outstanding = 0
		}
		overdue = append(overdue, inv)
	}
	return overdue, rows.Err()
}

func (s *Service) sweepInvoice(ctx context.Context, tx *sql.Tx, tenant, runID string, inv overdueInvoice, now time.Time, res *SweepResult) error {
	var (
		caseID     string
		status     string
		priority   string
		promiseDue sql.NullString
	)
	err := tx.QueryRowContext(ctx, `SELECT id, status, priority, promise_due_at
		FROM collection_cases
		WHERE tenant_id = $1 AND invoice_id = $2 AND status IN `+activeStatuses+`
		LIMIT 1`, tenant, inv.ID).Scan(&caseID, &status, &priority, &promiseDue)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return s.openCase(ctx, tx, tenant, runID, inv, now, res)
	case err != nil:
		return err
	}

	stagedStatus, stagedPriority := stageFor(inv.DaysOverdue)
	newStatus := status
	if status == "promised" {
		if pd := parseDBTime(promiseDue); pd != nil && pd.Before(now) {
			newStatus = "escalated"
		}
	} else if statusRank(stagedStatus) > statusRank(status) {
		newStatus = stagedStatus
	}
	newPriority := priority
	if priorityRank(stagedPriority) > priorityRank(priority) {
		newPriority = stagedPriority
	}

	nextAction := now.Add(14 * 24 * time.Hour)
	switch newStatus {
	case "contacting":
		nextAction = now.Add(7 * 24 * time.Hour)
	case "promised":
		if pd := parseDBTime(promiseDue); pd != nil {
			nextAction = *pd
		}
	case "escalated":
		nextAction = now
	}

	upd, err := tx.ExecContext(ctx, `UPDATE collection_cases
		SET outstanding_minor = $1, priority = $2, status = $3, next_action_at = $4,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = $5 AND tenant_id = $6 AND status IN `+activeStatuses,
		inv.Outstanding, newPriority, newStatus, dbTime(nextAction), caseID, tenant)
	if err != nil {
		return err
	}
	if n, _ := upd.RowsAffected(); n == 0 {
		// A concurrent outcome closed the case: never overwrite it.
		return nil
	}

	if newStatus != status && (newStatus == "contacting" || newStatus == "escalated") {
		subject, body := dunningMessage(inv, newStatus)
		messaged, err := s.logMessage(ctx, tx, tenant, caseID, inv, subject, body, now)
		if err != nil {
			res.Errors++
			return err
		}
		if messaged {
			res.Messaged++
		}
		if newStatus == "escalated" {
			res.Escalated++
		}
	}
	return nil
}

func (s *Service) openCase(ctx context.Context, tx *sql.Tx, tenant, runID string, inv overdueInvoice, now time.Time, res *SweepResult) error {
	caseID := uuid.NewString()
	status, priority := stageFor(inv.DaysOverdue)
	nextAction := now.Add(14 * 24 * time.Hour)
	switch status {
	case "contacting":
		nextAction = now.Add(7 * 24 * time.Hour)
	case "escalated":
		nextAction = now
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO collection_cases
		(id, tenant_id, invoice_id, customer_id, run_id, status, priority,
		 outstanding_minor, next_action_at, opened_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT DO NOTHING`,
		caseID, tenant, inv.ID, inv.CustomerID, runID, status, priority,
		inv.Outstanding, dbTime(nextAction))
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		// A concurrent sweep opened the case first; leave it to that run.
		return nil
	}
	res.Opened++
	if status == "escalated" {
		res.Escalated++
	}

	subject, body := dunningMessage(inv, status)
	messaged, err := s.logMessage(ctx, tx, tenant, caseID, inv, subject, body, now)
	if err != nil {
		res.Errors++
		return err
	}
	if messaged {
		res.Messaged++
	}
	return nil
}

// logMessage writes the collection_messages row and queues the real send in
// comm_outbox when the customer has an email address or phone number.
func (s *Service) logMessage(ctx context.Context, tx *sql.Tx, tenant, caseID string, inv overdueInvoice, subject, body string, now time.Time) (bool, error) {
	channel, recipient := "in_app", ""
	switch {
	case inv.Email != "":
		channel, recipient = "email", inv.Email
	case inv.Phone != "":
		channel, recipient = "whatsapp", inv.Phone
	}
	status := "sent"
	var sentAt any
	if recipient != "" {
		status = "queued"
	} else {
		sentAt = dbTime(now)
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO collection_messages
		(id, tenant_id, case_id, direction, channel, status, subject, body, sent_at)
		VALUES ($1, $2, $3, 'outbound', $4, $5, $6, $7, $8)`,
		uuid.NewString(), tenant, caseID, channel, status, subject, body, sentAt); err != nil {
		return false, err
	}

	if recipient == "" {
		return true, nil
	}
	txCtx := repository.WithTxInContext(ctx, tx)
	var err error
	if channel == "email" {
		_, err = comm.EnqueueEmail(txCtx, s.db, tenant, recipient, "collection_reminder", subject, body)
	} else {
		_, err = comm.EnqueueWhatsApp(txCtx, s.db, tenant, recipient, "collection_reminder", body)
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ListCases returns the tenant's cases, most urgent first.
func (s *Service) ListCases(ctx context.Context, f CaseFilter) ([]Case, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	q := caseSelect + ` WHERE c.tenant_id = $1`
	args := []any{tenant}
	if f.Status != "" {
		args = append(args, f.Status)
		q += fmt.Sprintf(" AND c.status = $%d", len(args))
	}
	if f.Priority != "" {
		args = append(args, f.Priority)
		q += fmt.Sprintf(" AND c.priority = $%d", len(args))
	}
	if f.Query != "" {
		args = append(args, "%"+f.Query+"%")
		q += fmt.Sprintf(" AND (i.invoice_number LIKE $%d OR cu.name LIKE $%d)", len(args), len(args))
	}
	args = append(args, limit, f.Offset)
	q += fmt.Sprintf(` ORDER BY CASE c.priority
			WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END,
		c.opened_at DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Case
	for rows.Next() {
		c, err := scanCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const caseSelect = `SELECT c.id, c.tenant_id, c.invoice_id, i.invoice_number,
		COALESCE(c.customer_id, ''), COALESCE(cu.name, ''), COALESCE(c.run_id, ''),
		c.status, c.priority, c.outstanding_minor, c.promised_minor,
		c.promise_due_at, c.next_action_at, c.opened_at, c.updated_at
	FROM collection_cases c
	JOIN invoices i ON i.id = c.invoice_id AND i.tenant_id = c.tenant_id
	LEFT JOIN customers cu ON cu.id = c.customer_id AND cu.tenant_id = c.tenant_id`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCase(sc rowScanner) (Case, error) {
	var (
		c          Case
		customerID sql.NullString
		customerNm sql.NullString
		runID      sql.NullString
		promised   sql.NullInt64
		promiseDue sql.NullString
		nextAction sql.NullString
		opened     sql.NullString
		updated    sql.NullString
	)
	if err := sc.Scan(&c.ID, &c.TenantID, &c.InvoiceID, &c.InvoiceNumber,
		&customerID, &customerNm, &runID, &c.Status, &c.Priority,
		&c.OutstandingMinor, &promised, &promiseDue, &nextAction, &opened, &updated); err != nil {
		return Case{}, err
	}
	c.CustomerID = customerID.String
	c.CustomerName = customerNm.String
	c.RunID = runID.String
	c.OutstandingINR = moneyINR(c.OutstandingMinor)
	if promised.Valid {
		v := promised.Int64
		c.PromisedMinor = &v
		c.PromisedINR = moneyINR(v)
	}
	c.PromiseDueAt = parseDBTime(promiseDue)
	c.NextActionAt = parseDBTime(nextAction)
	c.OpenedAt = timeOrZero(opened)
	c.UpdatedAt = timeOrZero(updated)
	return c, nil
}

// GetCase returns one tenant-scoped case with its messages and outcomes.
func (s *Service) GetCase(ctx context.Context, caseID string) (CaseDetail, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return CaseDetail{}, err
	}
	row := s.db.QueryRowContext(ctx, caseSelect+` WHERE c.id = $1 AND c.tenant_id = $2`, caseID, tenant)
	c, err := scanCase(row)
	if errors.Is(err, sql.ErrNoRows) {
		return CaseDetail{}, ErrCaseNotFound
	}
	if err != nil {
		return CaseDetail{}, err
	}

	detail := CaseDetail{Case: c}
	detail.Messages, err = s.caseMessages(ctx, tenant, caseID)
	if err != nil {
		return CaseDetail{}, err
	}
	detail.Outcomes, err = s.caseOutcomes(ctx, tenant, caseID)
	if err != nil {
		return CaseDetail{}, err
	}
	return detail, nil
}

func (s *Service) caseMessages(ctx context.Context, tenant, caseID string) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, direction, channel, status, subject, body, sent_at, created_at
		FROM collection_messages WHERE tenant_id = $1 AND case_id = $2 ORDER BY created_at DESC`, tenant, caseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Message
	for rows.Next() {
		var (
			m       Message
			sentAt  sql.NullString
			created sql.NullString
		)
		if err := rows.Scan(&m.ID, &m.Direction, &m.Channel, &m.Status, &m.Subject, &m.Body, &sentAt, &created); err != nil {
			return nil, err
		}
		m.SentAt = parseDBTime(sentAt)
		m.CreatedAt = timeOrZero(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Service) caseOutcomes(ctx context.Context, tenant, caseID string) ([]Outcome, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, case_id, outcome, amount_minor, notes, recorded_by, recorded_at
		FROM collection_outcomes WHERE tenant_id = $1 AND case_id = $2 ORDER BY recorded_at DESC`, tenant, caseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Outcome
	for rows.Next() {
		var (
			o          Outcome
			recordedAt sql.NullString
		)
		if err := rows.Scan(&o.ID, &o.CaseID, &o.Outcome, &o.AmountMinor, &o.Notes, &o.RecordedBy, &recordedAt); err != nil {
			return nil, err
		}
		o.AmountINR = moneyINR(o.AmountMinor)
		o.Reward = outcomeReward[o.Outcome]
		o.RecordedAt = timeOrZero(recordedAt)
		out = append(out, o)
	}
	return out, rows.Err()
}

// RecordPromise logs a promise to pay and parks the case until the promise
// date. A promise in the past is rejected: the sweep could never trust it.
func (s *Service) RecordPromise(ctx context.Context, caseID string, amountMinor int64, dueAt time.Time, notes, recordedBy string) (Outcome, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return Outcome{}, err
	}
	if amountMinor <= 0 || dueAt.IsZero() || !dueAt.After(time.Now()) {
		return Outcome{}, ErrInvalidPromise
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Outcome{}, err
	}
	defer func() { _ = tx.Rollback() }()

	status, err := caseStatus(ctx, tx, tenant, caseID)
	if errors.Is(err, sql.ErrNoRows) {
		return Outcome{}, ErrCaseNotFound
	}
	if err != nil {
		return Outcome{}, err
	}
	if isTerminalStatus(status) {
		return Outcome{}, ErrCaseClosed
	}

	promised, err := tx.ExecContext(ctx, `UPDATE collection_cases
		SET status = 'promised', promised_minor = $1, promise_due_at = $2,
		    next_action_at = $2, updated_at = CURRENT_TIMESTAMP
		WHERE id = $3 AND tenant_id = $4 AND status NOT IN `+terminalStatuses,
		amountMinor, dbTime(dueAt), caseID, tenant)
	if err != nil {
		return Outcome{}, err
	}
	if n, _ := promised.RowsAffected(); n == 0 {
		return Outcome{}, ErrCaseClosed
	}
	out, err := insertOutcome(ctx, tx, tenant, caseID, "promise_to_pay", amountMinor, notes, recordedBy)
	if err != nil {
		return Outcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return Outcome{}, err
	}
	return out, nil
}

// RecordOutcome labels a case. Terminal outcomes (paid, written_off, closed)
// close it; the partial unique index guarantees at most one terminal label.
func (s *Service) RecordOutcome(ctx context.Context, caseID, outcome string, amountMinor int64, notes, recordedBy string) (Outcome, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return Outcome{}, err
	}
	if !validOutcomes[outcome] {
		return Outcome{}, ErrInvalidOutcome
	}
	if amountMinor < 0 {
		amountMinor = 0
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Outcome{}, err
	}
	defer func() { _ = tx.Rollback() }()

	status, err := caseStatus(ctx, tx, tenant, caseID)
	if errors.Is(err, sql.ErrNoRows) {
		return Outcome{}, ErrCaseNotFound
	}
	if err != nil {
		return Outcome{}, err
	}
	if isTerminalStatus(status) {
		return Outcome{}, ErrCaseClosed
	}

	out, err := insertOutcome(ctx, tx, tenant, caseID, outcome, amountMinor, notes, recordedBy)
	if err != nil {
		return Outcome{}, err
	}

	newStatus, terminal := caseStatusForOutcome(outcome)
	var res sql.Result
	if terminal {
		res, err = tx.ExecContext(ctx, `UPDATE collection_cases
			SET status = $1, closed_at = CURRENT_TIMESTAMP, next_action_at = NULL,
			    updated_at = CURRENT_TIMESTAMP
			WHERE id = $2 AND tenant_id = $3 AND status NOT IN `+terminalStatuses,
			newStatus, caseID, tenant)
	} else {
		next := time.Now().Add(72 * time.Hour)
		res, err = tx.ExecContext(ctx, `UPDATE collection_cases
			SET status = $1, next_action_at = $2, updated_at = CURRENT_TIMESTAMP
			WHERE id = $3 AND tenant_id = $4 AND status NOT IN `+terminalStatuses,
			newStatus, dbTime(next), caseID, tenant)
	}
	if err != nil {
		return Outcome{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Outcome{}, ErrCaseClosed
	}
	if err := tx.Commit(); err != nil {
		return Outcome{}, err
	}
	return out, nil
}

func caseStatus(ctx context.Context, tx *sql.Tx, tenant, caseID string) (string, error) {
	var status string
	err := tx.QueryRowContext(ctx, `SELECT status FROM collection_cases WHERE id = $1 AND tenant_id = $2`,
		caseID, tenant).Scan(&status)
	return status, err
}

func insertOutcome(ctx context.Context, tx *sql.Tx, tenant, caseID, outcome string, amountMinor int64, notes, recordedBy string) (Outcome, error) {
	o := Outcome{
		ID:          uuid.NewString(),
		CaseID:      caseID,
		Outcome:     outcome,
		AmountMinor: amountMinor,
		AmountINR:   moneyINR(amountMinor),
		Notes:       notes,
		RecordedBy:  recordedBy,
		Reward:      outcomeReward[outcome],
		RecordedAt:  time.Now().UTC(),
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO collection_outcomes
		(id, tenant_id, case_id, outcome, amount_minor, notes, recorded_by, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, CURRENT_TIMESTAMP)`,
		o.ID, tenant, caseID, outcome, amountMinor, notes, recordedBy); err != nil {
		return Outcome{}, err
	}
	return o, nil
}
