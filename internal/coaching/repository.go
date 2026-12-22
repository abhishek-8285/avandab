package coaching

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// AssignmentFilter narrows the console assignment list.
type AssignmentFilter struct {
	Status   string
	DriverID string
	ModuleID string
	Limit    int
	Offset   int
}

// Repository is the persistence seam for coaching. Every method that serves an
// authenticated caller takes tenantID and puts it in the SQL predicate; the
// public token path is keyed by the globally unique token hash.
type Repository interface {
	GetModule(ctx context.Context, tenantID, moduleID string) (*Module, error)
	ListModules(ctx context.Context, tenantID string) ([]Module, error)
	GetLocalization(ctx context.Context, tenantID, moduleID, locale string) (*Localization, error)
	RegisterUploadedFile(ctx context.Context, tenantID, moduleID, name, originalName, relPath, mime string, size int64) error

	GetDriver(ctx context.Context, tenantID, driverID string) (*Driver, error)
	ListDrivers(ctx context.Context, tenantID string) ([]Driver, error)
	SetDriverOptIn(ctx context.Context, tenantID, driverID string, optIn bool, at time.Time) error

	// Module library authoring (00197/00199). Every method is tenant-scoped.
	GetModuleByCode(ctx context.Context, tenantID, code string) (*Module, error)
	ListLibraryModules(ctx context.Context, tenantID string, f ModuleFilter) ([]Module, error)
	InsertModule(ctx context.Context, m *Module, createdBy string, now time.Time) error
	UpdateModule(ctx context.Context, m *Module, now time.Time) error
	SetModuleStatus(ctx context.Context, tenantID, moduleID, status string, now time.Time) (bool, error)
	ListLocalizations(ctx context.Context, tenantID, moduleID string) ([]Localization, error)
	UpsertLocalization(ctx context.Context, tenantID, moduleID string, in LocalizationInput, now time.Time) error
	DeleteLocalization(ctx context.Context, tenantID, moduleID, locale string) (bool, error)
	ListRiskEvents(ctx context.Context, tenantID, moduleID string) ([]ModuleRiskEvent, error)
	InsertRiskEvent(ctx context.Context, tenantID, moduleID, source, eventType string) (bool, error)
	DeleteRiskEvent(ctx context.Context, tenantID, moduleID, source, eventType string) (bool, error)
	ListAssets(ctx context.Context, tenantID, moduleID string) ([]ModuleAsset, error)
	InsertAsset(ctx context.Context, a *ModuleAsset) (bool, error)
	DeleteAsset(ctx context.Context, tenantID, moduleID, assetID string) (bool, error)

	InsertAssignment(ctx context.Context, a *Assignment) (bool, error)
	GetAssignment(ctx context.Context, tenantID, assignmentID string) (*AssignmentView, error)
	ListAssignments(ctx context.Context, tenantID string, f AssignmentFilter) ([]AssignmentView, error)
	MarkAssignmentInProgress(ctx context.Context, tenantID, assignmentID string, now time.Time) (bool, error)
	RecordQuizResult(ctx context.Context, tenantID, assignmentID string, score int, passed bool, now time.Time) (bool, error)
	AcknowledgeAssignment(ctx context.Context, tenantID, assignmentID string, now time.Time) (bool, error)
	ExpireOverdueAssignments(ctx context.Context, tenantID string, now time.Time) (int, error)
	CancelOpenAssignments(ctx context.Context, tenantID, driverID string, now time.Time) (int, error)

	// Post-coaching monitoring (00201): one window per completed assignment.
	InsertMonitorWindow(ctx context.Context, w *MonitorWindow) (bool, error)
	GetMonitorWindow(ctx context.Context, tenantID, id string) (*MonitorWindow, error)
	GetMonitorWindowByAssignment(ctx context.Context, tenantID, assignmentID string) (*MonitorWindow, error)
	ListMonitorWindows(ctx context.Context, tenantID string, f MonitorFilter) ([]MonitorWindow, int, error)
	ListDueMonitorWindows(ctx context.Context, tenantID string, now time.Time) ([]MonitorWindow, error)
	UpdateMonitorWindowResult(ctx context.Context, tenantID, id string, pre, post int, outcome string, evaluatedAt *time.Time, now time.Time) error
	CountMappedRiskEvents(ctx context.Context, tenantID, driverID string, start, end time.Time, videoTypes, behaviourTypes []string) (int, error)
	ListCompletedAssignmentsWithoutWindow(ctx context.Context, tenantID string) ([]Assignment, error)
	ListActiveTenantIDs(ctx context.Context) ([]string, error)

	// Auto-coaching trigger (00235): risk events without an assignment yet,
	// reverse module mapping and the throttle counters.
	ListUnprocessedRiskEvents(ctx context.Context, tenantID string, since, until time.Time, limit int) ([]RiskEvent, error)
	ListModulesForRiskEvent(ctx context.Context, tenantID, source, eventType string) ([]ModuleRiskEvent, error)
	CountRecentAutoAssignments(ctx context.Context, tenantID, driverID string, since time.Time) (int, error)
	CountEventTypeAssignmentsSince(ctx context.Context, tenantID, driverID, source, eventType string, since time.Time) (int, error)

	InsertInvitation(ctx context.Context, inv *Invitation) error
	InvitationByHash(ctx context.Context, tokenHash string) (*Invitation, error)
	InvitationByID(ctx context.Context, tenantID, invitationID string) (*Invitation, error)
	ListInvitations(ctx context.Context, tenantID, assignmentID string) ([]Invitation, error)
	MarkInvitationSent(ctx context.Context, tenantID, invitationID, providerMessageID string, at time.Time) error
	MarkInvitationFailed(ctx context.Context, tenantID, invitationID, reason string) error
	RevokeInvitation(ctx context.Context, tenantID, invitationID string) (string, error)
	RevokeActiveInvitations(ctx context.Context, tenantID, assignmentID string) (int, error)
	ExpireInvitations(ctx context.Context, tenantID string, now time.Time) (int, error)
	MarkInvitationConsumed(ctx context.Context, tokenHash string, now time.Time) error
}

// SQLRepository implements Repository over database/sql using $N placeholders
// accepted by both modernc SQLite and pgx.
type SQLRepository struct {
	db *sql.DB
}

func NewSQLRepository(db *sql.DB) *SQLRepository { return &SQLRepository{db: db} }

// dbTimestamp normalizes a time for text-stored SQLite DATETIME columns and
// Postgres timestamptz parameters. UTC keeps lexicographic comparison correct.
func dbTimestamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func nullTime(t *time.Time) sql.NullTime {
	if t == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: t.UTC(), Valid: true}
}

func timePtr(n sql.NullTime) *time.Time {
	if !n.Valid {
		return nil
	}
	t := n.Time
	return &t
}

// nullString keeps optional text columns NULL instead of an empty string so
// partial unique indexes (trigger_event_id) ignore manual assignments.
func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

// ---- modules ----

func (r *SQLRepository) GetModule(ctx context.Context, tenantID, moduleID string) (*Module, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, code, title, description, category, source,
		       default_locale, duration_seconds, content_json, quiz_pass_percent,
		       acknowledgement_required, status
		FROM coaching_modules WHERE tenant_id = $1 AND id = $2`, tenantID, moduleID)
	m, err := scanModule(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (r *SQLRepository) ListModules(ctx context.Context, tenantID string) ([]Module, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, code, title, description, category, source,
		       default_locale, duration_seconds, content_json, quiz_pass_percent,
		       acknowledgement_required, status
		FROM coaching_modules WHERE tenant_id = $1 ORDER BY title, code`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Module
	for rows.Next() {
		m, err := scanModule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanModule(row rowScanner) (*Module, error) {
	var m Module
	var ack int
	err := row.Scan(&m.ID, &m.TenantID, &m.Code, &m.Title, &m.Description, &m.Category,
		&m.Source, &m.DefaultLocale, &m.DurationSeconds, &m.ContentJSON,
		&m.QuizPassPercent, &ack, &m.Status)
	if err != nil {
		return nil, err
	}
	m.AcknowledgementRequired = ack == 1
	return &m, nil
}

func (r *SQLRepository) GetLocalization(ctx context.Context, tenantID, moduleID, locale string) (*Localization, error) {
	var l Localization
	err := r.db.QueryRowContext(ctx, `
		SELECT module_id, locale, title, description, content_json
		FROM coaching_module_localizations
		WHERE tenant_id = $1 AND module_id = $2 AND locale = $3`,
		tenantID, moduleID, locale).Scan(&l.ModuleID, &l.Locale, &l.Title, &l.Description, &l.ContentJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// ---- drivers ----

func (r *SQLRepository) GetDriver(ctx context.Context, tenantID, driverID string) (*Driver, error) {
	var d Driver
	var optIn int
	var optInAt sql.NullTime
	err := r.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, driver_id, first_name || ' ' || last_name, phone,
		       COALESCE(email, ''), COALESCE(preferred_language, 'en'),
		       coaching_opt_in, coaching_opt_in_at
		FROM drivers WHERE id = $1 AND tenant_id = $2`, driverID, tenantID).
		Scan(&d.ID, &d.TenantID, &d.Code, &d.Name, &d.Phone, &d.Email,
			&d.PreferredLocale, &optIn, &optInAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.CoachingOptIn = optIn == 1
	d.CoachingOptInAt = timePtr(optInAt)
	return &d, nil
}

func (r *SQLRepository) ListDrivers(ctx context.Context, tenantID string) ([]Driver, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, driver_id, first_name || ' ' || last_name, phone,
		       COALESCE(email, ''), COALESCE(preferred_language, 'en'),
		       coaching_opt_in, coaching_opt_in_at
		FROM drivers WHERE tenant_id = $1 ORDER BY first_name, last_name LIMIT 500`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Driver
	for rows.Next() {
		var d Driver
		var optIn int
		var optInAt sql.NullTime
		if err := rows.Scan(&d.ID, &d.TenantID, &d.Code, &d.Name, &d.Phone, &d.Email,
			&d.PreferredLocale, &optIn, &optInAt); err != nil {
			return nil, err
		}
		d.CoachingOptIn = optIn == 1
		d.CoachingOptInAt = timePtr(optInAt)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *SQLRepository) SetDriverOptIn(ctx context.Context, tenantID, driverID string, optIn bool, at time.Time) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE drivers SET coaching_opt_in = $3, coaching_opt_in_at = $4, updated_at = $4
		WHERE id = $1 AND tenant_id = $2`,
		driverID, tenantID, boolInt(optIn), dbTimestamp(at))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- assignments ----

func (r *SQLRepository) InsertAssignment(ctx context.Context, a *Assignment) (bool, error) {
	// One open assignment per driver+module, enforced atomically by the
	// INSERT ... WHERE NOT EXISTS predicate (no read-then-write race).
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO coaching_assignments
			(id, tenant_id, driver_id, module_id, source, trigger_event_id, content_json,
			 content_hash, status, due_at, created_by, created_at, updated_at)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, 'ASSIGNED', $9, $10, $11, $11
		WHERE NOT EXISTS (
			SELECT 1 FROM coaching_assignments
			WHERE tenant_id = $2 AND driver_id = $3 AND module_id = $4
			  AND status IN ('ASSIGNED','IN_PROGRESS'))
		ON CONFLICT DO NOTHING`,
		a.ID, a.TenantID, a.DriverID, a.ModuleID, a.Source, nullString(a.TriggerEventID),
		a.ContentJSON, a.ContentHash, nullTime(a.DueAt), a.CreatedBy, dbTimestamp(a.CreatedAt))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const assignmentSelect = `
	SELECT a.id, a.tenant_id, a.driver_id, a.module_id, a.source, a.trigger_event_id,
	       a.content_json, a.content_hash, a.status, a.quiz_score, a.due_at,
	       a.acknowledged_at, a.completed_at, a.created_by, a.created_at, a.updated_at,
	       COALESCE(d.first_name || ' ' || d.last_name, ''), COALESCE(d.phone, ''),
	       COALESCE(m.title, ''), COALESCE(m.code, ''), COALESCE(w.outcome, '')
	FROM coaching_assignments a
	LEFT JOIN drivers d ON d.id = a.driver_id AND d.tenant_id = a.tenant_id
	LEFT JOIN coaching_modules m ON m.id = a.module_id AND m.tenant_id = a.tenant_id
	LEFT JOIN coaching_monitor_windows w ON w.assignment_id = a.id AND w.tenant_id = a.tenant_id`

func scanAssignment(row rowScanner) (*AssignmentView, error) {
	var v AssignmentView
	var quiz sql.NullInt64
	var due, ack, done sql.NullTime
	var trigger sql.NullString
	err := row.Scan(&v.ID, &v.TenantID, &v.DriverID, &v.ModuleID, &v.Source, &trigger,
		&v.ContentJSON, &v.ContentHash, &v.Status, &quiz, &due, &ack, &done,
		&v.CreatedBy, &v.CreatedAt, &v.UpdatedAt,
		&v.DriverName, &v.DriverPhone, &v.ModuleTitle, &v.ModuleCode, &v.MonitorOutcome)
	if err != nil {
		return nil, err
	}
	if quiz.Valid {
		n := int(quiz.Int64)
		v.QuizScore = &n
	}
	if trigger.Valid {
		v.TriggerEventID = trigger.String
	}
	v.DueAt = timePtr(due)
	v.AcknowledgedAt = timePtr(ack)
	v.CompletedAt = timePtr(done)
	return &v, nil
}

func (r *SQLRepository) GetAssignment(ctx context.Context, tenantID, assignmentID string) (*AssignmentView, error) {
	v, err := scanAssignment(r.db.QueryRowContext(ctx,
		assignmentSelect+` WHERE a.tenant_id = $1 AND a.id = $2`, tenantID, assignmentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

func (r *SQLRepository) ListAssignments(ctx context.Context, tenantID string, f AssignmentFilter) ([]AssignmentView, error) {
	q := assignmentSelect + ` WHERE a.tenant_id = $1`
	args := []any{tenantID}
	if f.Status != "" {
		q += fmt.Sprintf(` AND a.status = $%d`, len(args)+1)
		args = append(args, f.Status)
	}
	if f.DriverID != "" {
		q += fmt.Sprintf(` AND a.driver_id = $%d`, len(args)+1)
		args = append(args, f.DriverID)
	}
	if f.ModuleID != "" {
		q += fmt.Sprintf(` AND a.module_id = $%d`, len(args)+1)
		args = append(args, f.ModuleID)
	}
	q += ` ORDER BY a.created_at DESC`
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	q += fmt.Sprintf(` LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	args = append(args, limit, max(f.Offset, 0))

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []AssignmentView
	for rows.Next() {
		v, err := scanAssignment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

func (r *SQLRepository) MarkAssignmentInProgress(ctx context.Context, tenantID, assignmentID string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_assignments SET status = 'IN_PROGRESS', updated_at = $3
		WHERE tenant_id = $1 AND id = $2 AND status = 'ASSIGNED'`,
		tenantID, assignmentID, dbTimestamp(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLRepository) RecordQuizResult(ctx context.Context, tenantID, assignmentID string, score int, passed bool, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_assignments
		SET quiz_score = $3,
		    status = CASE WHEN $4 THEN 'COMPLETED' ELSE 'IN_PROGRESS' END,
		    completed_at = CASE WHEN $4 THEN $5 ELSE completed_at END,
		    updated_at = $5
		WHERE tenant_id = $1 AND id = $2 AND status IN ('ASSIGNED','IN_PROGRESS')`,
		tenantID, assignmentID, score, passed, dbTimestamp(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLRepository) AcknowledgeAssignment(ctx context.Context, tenantID, assignmentID string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_assignments
		SET status = 'ACKNOWLEDGED', acknowledged_at = COALESCE(acknowledged_at, $3), updated_at = $3
		WHERE tenant_id = $1 AND id = $2 AND status IN ('COMPLETED','ACKNOWLEDGED')`,
		tenantID, assignmentID, dbTimestamp(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLRepository) ExpireOverdueAssignments(ctx context.Context, tenantID string, now time.Time) (int, error) {
	ts := dbTimestamp(now)
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_assignments SET status = 'EXPIRED', updated_at = $2
		WHERE tenant_id = $1 AND status IN ('ASSIGNED','IN_PROGRESS')
		  AND due_at IS NOT NULL AND due_at < $2`, tenantID, ts)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := r.db.ExecContext(ctx, `
		UPDATE coaching_invitations SET delivery_status = 'EXPIRED'
		WHERE tenant_id = $1 AND delivery_status IN ('PENDING','SENT')
		  AND assignment_id IN (
			SELECT id FROM coaching_assignments WHERE tenant_id = $1 AND status = 'EXPIRED')`,
		tenantID); err != nil {
		return int(n), err
	}
	return int(n), nil
}

func (r *SQLRepository) CancelOpenAssignments(ctx context.Context, tenantID, driverID string, now time.Time) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	ts := dbTimestamp(now)
	res, err := tx.ExecContext(ctx, `
		UPDATE coaching_assignments SET status = 'CANCELLED', updated_at = $3
		WHERE tenant_id = $1 AND driver_id = $2 AND status IN ('ASSIGNED','IN_PROGRESS')`,
		tenantID, driverID, ts)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `
		UPDATE coaching_invitations SET delivery_status = 'REVOKED'
		WHERE tenant_id = $1 AND driver_id = $2 AND delivery_status IN ('PENDING','SENT')`,
		tenantID, driverID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(n), nil
}

// ---- invitations ----

func (r *SQLRepository) InsertInvitation(ctx context.Context, inv *Invitation) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO coaching_invitations
			(id, tenant_id, assignment_id, driver_id, token_hash, channel, expires_at,
			 delivery_status, provider_message_id, sent_at, consumed_at, last_error, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		inv.ID, inv.TenantID, inv.AssignmentID, inv.DriverID, inv.TokenHash, inv.Channel,
		dbTimestamp(inv.ExpiresAt), inv.DeliveryStatus, inv.ProviderMessageID,
		nullTime(inv.SentAt), nullTime(inv.ConsumedAt), inv.LastError, dbTimestamp(inv.CreatedAt))
	return err
}

func (r *SQLRepository) InvitationByHash(ctx context.Context, tokenHash string) (*Invitation, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, assignment_id, driver_id, token_hash, channel, expires_at,
		       delivery_status, provider_message_id, sent_at, consumed_at, last_error, created_at
		FROM coaching_invitations WHERE token_hash = $1`, tokenHash)
	inv, err := scanInvitation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return inv, err
}

func (r *SQLRepository) InvitationByID(ctx context.Context, tenantID, invitationID string) (*Invitation, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, assignment_id, driver_id, token_hash, channel, expires_at,
		       delivery_status, provider_message_id, sent_at, consumed_at, last_error, created_at
		FROM coaching_invitations WHERE tenant_id = $1 AND id = $2`, tenantID, invitationID)
	inv, err := scanInvitation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return inv, err
}

func (r *SQLRepository) ListInvitations(ctx context.Context, tenantID, assignmentID string) ([]Invitation, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, assignment_id, driver_id, token_hash, channel, expires_at,
		       delivery_status, provider_message_id, sent_at, consumed_at, last_error, created_at
		FROM coaching_invitations
		WHERE tenant_id = $1 AND assignment_id = $2 ORDER BY created_at DESC`, tenantID, assignmentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Invitation
	for rows.Next() {
		inv, err := scanInvitation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *inv)
	}
	return out, rows.Err()
}

func scanInvitation(row rowScanner) (*Invitation, error) {
	var inv Invitation
	var sent, consumed sql.NullTime
	err := row.Scan(&inv.ID, &inv.TenantID, &inv.AssignmentID, &inv.DriverID,
		&inv.TokenHash, &inv.Channel, &inv.ExpiresAt, &inv.DeliveryStatus,
		&inv.ProviderMessageID, &sent, &consumed, &inv.LastError, &inv.CreatedAt)
	if err != nil {
		return nil, err
	}
	inv.SentAt = timePtr(sent)
	inv.ConsumedAt = timePtr(consumed)
	return &inv, nil
}

func (r *SQLRepository) MarkInvitationSent(ctx context.Context, tenantID, invitationID, providerMessageID string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE coaching_invitations
		SET delivery_status = 'SENT', provider_message_id = $3, sent_at = $4, last_error = ''
		WHERE tenant_id = $1 AND id = $2`, tenantID, invitationID, providerMessageID, dbTimestamp(at))
	return err
}

func (r *SQLRepository) MarkInvitationFailed(ctx context.Context, tenantID, invitationID, reason string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE coaching_invitations SET delivery_status = 'FAILED', last_error = $3
		WHERE tenant_id = $1 AND id = $2`, tenantID, invitationID, reason)
	return err
}

// RevokeInvitation revokes one invitation and returns its assignment id so the
// handler can redirect back to the detail page.
func (r *SQLRepository) RevokeInvitation(ctx context.Context, tenantID, invitationID string) (string, error) {
	var assignmentID string
	err := r.db.QueryRowContext(ctx, `
		SELECT assignment_id FROM coaching_invitations WHERE tenant_id = $1 AND id = $2`,
		tenantID, invitationID).Scan(&assignmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if _, err := r.db.ExecContext(ctx, `
		UPDATE coaching_invitations SET delivery_status = 'REVOKED'
		WHERE tenant_id = $1 AND id = $2 AND delivery_status IN ('PENDING','SENT')`,
		tenantID, invitationID); err != nil {
		return "", err
	}
	return assignmentID, nil
}

func (r *SQLRepository) RevokeActiveInvitations(ctx context.Context, tenantID, assignmentID string) (int, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_invitations SET delivery_status = 'REVOKED'
		WHERE tenant_id = $1 AND assignment_id = $2 AND delivery_status IN ('PENDING','SENT')`,
		tenantID, assignmentID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (r *SQLRepository) ExpireInvitations(ctx context.Context, tenantID string, now time.Time) (int, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_invitations SET delivery_status = 'EXPIRED'
		WHERE tenant_id = $1 AND delivery_status IN ('PENDING','SENT') AND expires_at < $2`,
		tenantID, dbTimestamp(now))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// MarkInvitationConsumed records the first public view without invalidating the
// link: invitations are multi-use until they expire.
func (r *SQLRepository) MarkInvitationConsumed(ctx context.Context, tokenHash string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE coaching_invitations SET consumed_at = COALESCE(consumed_at, $2)
		WHERE token_hash = $1`, tokenHash, dbTimestamp(now))
	return err
}
