package epod

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"transport-app/internal/shared"
)

// Repository owns every SQL statement for the ePOD exception tables. Handlers
// and the agent tool only ever go through Service, never raw SQL.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

const exceptionColumns = `id, tenant_id, trip_id, stop_id, exception_type, severity,
	status, assigned_to, evidence_json, dedupe_key, pod_sha256, signature_sha256,
	sla_hours, due_at, escalated_at, resolution_action, resolution_reason,
	resolved_by, resolved_at, created_at, updated_at`

// StopContext is the POD-relevant slice of one trip stop.
type StopContext struct {
	StopLat        *float64
	StopLng        *float64
	OTPRequired    bool
	ActualArrival  *time.Time
	PlannedArrival *time.Time
}

func (r *Repository) StopContext(ctx context.Context, tenantID, tripID, stopID string) (*StopContext, error) {
	var (
		lat, lng        sql.NullFloat64
		otpRequired     int
		actual, planned sql.NullString
	)
	err := r.db.QueryRowContext(ctx, `SELECT latitude, longitude, otp_required,
			actual_arrival, planned_arrival
		FROM trip_stops WHERE tenant_id = $1 AND trip_id = $2 AND id = $3`,
		tenantID, tripID, stopID).Scan(&lat, &lng, &otpRequired, &actual, &planned)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sc := &StopContext{OTPRequired: otpRequired == 1}
	if lat.Valid {
		sc.StopLat = &lat.Float64
	}
	if lng.Valid {
		sc.StopLng = &lng.Float64
	}
	sc.ActualArrival = parseDBTime(actual)
	sc.PlannedArrival = parseDBTime(planned)
	return sc, nil
}

// PriorPODExists reports whether the stop already carried a verified POD.
func (r *Repository) PriorPODExists(ctx context.Context, tenantID, tripID, stopID string) (bool, error) {
	var exists int
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM trip_stops
		WHERE tenant_id = $1 AND trip_id = $2 AND id = $3 AND pod_verified_at IS NOT NULL)`,
		tenantID, tripID, stopID).Scan(&exists)
	return exists == 1, err
}

// ExistingHashes returns POD/signature content hashes already seen on a stop,
// so a re-used photo is flagged across submissions, not just within one.
func (r *Repository) ExistingHashes(ctx context.Context, tenantID, stopID string) (pod, signature []string, err error) {
	rows, err := r.db.QueryContext(ctx, `SELECT pod_sha256, signature_sha256
		FROM epod_exceptions WHERE tenant_id = $1 AND stop_id = $2
		  AND (pod_sha256 <> '' OR signature_sha256 <> '')`, tenantID, stopID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p, s string
		if err := rows.Scan(&p, &s); err != nil {
			return nil, nil, err
		}
		if p != "" {
			pod = append(pod, p)
		}
		if s != "" {
			signature = append(signature, s)
		}
	}
	return pod, signature, rows.Err()
}

// InsertExceptionAudited inserts unless a live exception with the same dedupe
// key exists, and records the "detected" audit row in the same transaction.
// Reports whether a row was actually created.
func (r *Repository) InsertExceptionAudited(ctx context.Context, e *Exception, actor string, now time.Time) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `INSERT INTO epod_exceptions (
			id, tenant_id, trip_id, stop_id, exception_type, severity, status,
			assigned_to, evidence_json, dedupe_key, pod_sha256, signature_sha256,
			sla_hours, due_at, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
		ON CONFLICT DO NOTHING`,
		e.ID, e.TenantID, e.TripID, e.StopID, e.Type, e.Severity, e.Status,
		e.AssignedTo, e.EvidenceJSON, e.DedupeKey, e.PODSHA256, e.SignatureSHA256,
		e.SLAHours, timeOrNil(e.DueAt), dbTime(e.CreatedAt), dbTime(e.UpdatedAt))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if err := insertAction(ctx, tx, e.TenantID, e.ID, ActionDetected, "", actor, now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (r *Repository) Get(ctx context.Context, tenantID, id string) (*Exception, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+exceptionColumns+`
		FROM epod_exceptions WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	e, err := scanException(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (r *Repository) List(ctx context.Context, tenantID string, f Filter) ([]Exception, error) {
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
	q := `SELECT ` + exceptionColumns + ` FROM epod_exceptions WHERE tenant_id = $1`
	args := []any{tenantID}
	add := func(clause string, v any) {
		args = append(args, v)
		q += fmt.Sprintf(clause, len(args))
	}
	if f.Status != "" {
		add(" AND status = $%d", f.Status)
	}
	if f.Severity != "" {
		add(" AND severity = $%d", f.Severity)
	}
	if f.AssignedTo != "" {
		add(" AND assigned_to = $%d", f.AssignedTo)
	}
	if f.TripID != "" {
		add(" AND trip_id = $%d", f.TripID)
	}
	args = append(args, limit, f.Offset)
	q += fmt.Sprintf(` ORDER BY CASE severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1
		WHEN 'medium' THEN 2 ELSE 3 END, created_at DESC LIMIT $%d OFFSET $%d`,
		len(args)-1, len(args))

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Exception
	for rows.Next() {
		e, err := scanException(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AcknowledgeAudited moves open -> acknowledged with its audit row. False when
// the row is no longer open.
func (r *Repository) AcknowledgeAudited(ctx context.Context, tenantID, id, actor string, now time.Time) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE epod_exceptions
		SET status = 'acknowledged', updated_at = $3
		WHERE tenant_id = $1 AND id = $2 AND status = 'open'`,
		tenantID, id, dbTime(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if err := insertAction(ctx, tx, tenantID, id, ActionAcknowledged, "", actor, now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ResolveAudited applies a resolution decision to a live exception and writes
// the matching audit row atomically. A stale read can never overwrite a
// terminal row because the predicate is in the UPDATE.
func (r *Repository) ResolveAudited(ctx context.Context, tenantID, id, status, action, reason, actor string,
	now time.Time, terminal bool) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var resolvedAt any
	if terminal {
		resolvedAt = dbTime(now)
	}
	res, err := tx.ExecContext(ctx, `UPDATE epod_exceptions
		SET status = $3, resolution_action = $4, resolution_reason = $5,
		    resolved_by = $6, resolved_at = $7, updated_at = $8
		WHERE tenant_id = $1 AND id = $2 AND status IN ('open','acknowledged')`,
		tenantID, id, status, action, reason, actor, resolvedAt, dbTime(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if err := insertAction(ctx, tx, tenantID, id, action, reason, actor, now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (r *Repository) RecordAction(ctx context.Context, tenantID, exceptionID, action, reason, actor string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO epod_exception_actions
		(id, tenant_id, exception_id, action, reason, actor, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		newID(), tenantID, exceptionID, action, reason, actor, dbTime(now))
	return err
}

func insertAction(ctx context.Context, tx *sql.Tx, tenantID, exceptionID, action, reason, actor string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO epod_exception_actions
		(id, tenant_id, exception_id, action, reason, actor, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		newID(), tenantID, exceptionID, action, reason, actor, dbTime(now))
	return err
}

func (r *Repository) Actions(ctx context.Context, tenantID, exceptionID string) ([]Action, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, exception_id, action, reason, actor, created_at
		FROM epod_exception_actions WHERE tenant_id = $1 AND exception_id = $2
		ORDER BY created_at, id`, tenantID, exceptionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Action
	for rows.Next() {
		var (
			a       Action
			created sql.NullString
		)
		if err := rows.Scan(&a.ID, &a.ExceptionID, &a.Action, &a.Reason, &a.Actor, &created); err != nil {
			return nil, err
		}
		if t := parseDBTime(created); t != nil {
			a.CreatedAt = *t
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListOverdue returns live exceptions whose SLA due date has passed and that
// have not been escalated yet.
func (r *Repository) ListOverdue(ctx context.Context, tenantID string, now time.Time) ([]Exception, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+exceptionColumns+`
		FROM epod_exceptions
		WHERE tenant_id = $1 AND status IN ('open','acknowledged')
		  AND due_at IS NOT NULL AND due_at <= $2 AND escalated_at IS NULL
		ORDER BY due_at`, tenantID, dbTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Exception
	for rows.Next() {
		e, err := scanException(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *Repository) MarkEscalatedAudited(ctx context.Context, tenantID, id string, now time.Time) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE epod_exceptions SET escalated_at = $3, updated_at = $3
		WHERE tenant_id = $1 AND id = $2 AND escalated_at IS NULL`, tenantID, id, dbTime(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if err := insertAction(ctx, tx, tenantID, id, ActionEscalated, "SLA breached", "system", now); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

type rowScanner interface{ Scan(dest ...any) error }

func scanException(sc rowScanner) (Exception, error) {
	var (
		e        Exception
		due      sql.NullString
		escal    sql.NullString
		resolved sql.NullString
		created  sql.NullString
		updated  sql.NullString
	)
	err := sc.Scan(&e.ID, &e.TenantID, &e.TripID, &e.StopID, &e.Type, &e.Severity,
		&e.Status, &e.AssignedTo, &e.EvidenceJSON, &e.DedupeKey, &e.PODSHA256,
		&e.SignatureSHA256, &e.SLAHours, &due, &escal, &e.ResolutionAction,
		&e.ResolutionReason, &e.ResolvedBy, &resolved, &created, &updated)
	if err != nil {
		return Exception{}, err
	}
	e.DueAt = parseDBTime(due)
	e.EscalatedAt = parseDBTime(escal)
	e.ResolvedAt = parseDBTime(resolved)
	if t := parseDBTime(created); t != nil {
		e.CreatedAt = *t
	}
	if t := parseDBTime(updated); t != nil {
		e.UpdatedAt = *t
	}
	return e, nil
}

// tenantFrom mirrors the collection module: the tenant rides on the context,
// never on an id supplied by the caller.
func tenantFrom(ctx context.Context) (string, error) {
	t, err := shared.RequireTenantID(ctx)
	if err != nil {
		return "", ErrTenantRequired
	}
	return string(t), nil
}

func dbTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func timeOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return dbTime(*t)
}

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
