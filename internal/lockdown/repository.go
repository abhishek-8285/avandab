package lockdown

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"transport-app/internal/repository"
)

// Repository is the SQL persistence for lockdown commands, their append-only
// audit and the per-vehicle projection.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// q returns the ambient transaction when the service wrapped the call, else
// the pool (the UoW pattern used across the repo).
func (r *Repository) q(ctx context.Context) sqlExecutor {
	if tx := repository.TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.db
}

type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// VehicleExists is the tenant-scoped FK check before any command is written.
func (r *Repository) VehicleExists(ctx context.Context, tenantID, vehicleID string) (bool, error) {
	var n int
	if err := r.q(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM vehicles
		WHERE id = $1 AND tenant_id = $2`, vehicleID, tenantID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// AlertExists is the tenant-scoped FK check for source_alert_id.
func (r *Repository) AlertExists(ctx context.Context, tenantID, alertID string) (bool, error) {
	var n int
	if err := r.q(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM alerts
		WHERE id = $1 AND tenant_id = $2`, alertID, tenantID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// InFlightCount counts non-terminal commands for a vehicle, across both
// request modes, optionally excluding one command (the lockdown an unlock
// releases). One physical command per vehicle may be live at a time.
func (r *Repository) InFlightCount(ctx context.Context, tenantID, vehicleID, excludeCommandID string) (int, error) {
	var n int
	if err := r.q(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM vehicle_commands
		WHERE tenant_id = $1 AND vehicle_id = $2 AND id != $3
		  AND status IN ('pending', 'transmitted', 'acknowledged')`,
		tenantID, vehicleID, excludeCommandID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// LockVehicle serializes concurrent command requests for one vehicle: the
// no-op update takes the row lock (Postgres) / write lock (SQLite) held until
// the surrounding transaction commits. false means the vehicle is absent.
func (r *Repository) LockVehicle(ctx context.Context, tenantID, vehicleID string) (bool, error) {
	res, err := r.q(ctx).ExecContext(ctx, `UPDATE vehicles SET updated_at = updated_at
		WHERE id = $1 AND tenant_id = $2`, vehicleID, tenantID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// LatestSpeed reads the newest telemetry speed. ok is false when the vehicle
// has no position yet, which callers treat as "cannot prove stationary".
func (r *Repository) LatestSpeed(ctx context.Context, tenantID, vehicleID string) (speed float64, ok bool, err error) {
	var v sql.NullFloat64
	err = r.q(ctx).QueryRowContext(ctx, `SELECT speed FROM vehicle_latest_position
		WHERE vehicle_id = $1 AND tenant_id = $2`, vehicleID, tenantID).Scan(&v)
	if err == sql.ErrNoRows || !v.Valid {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return v.Float64, true, nil
}

func (r *Repository) InsertCommand(ctx context.Context, c Command) error {
	_, err := r.q(ctx).ExecContext(ctx, `
		INSERT INTO vehicle_commands (id, tenant_id, vehicle_id, command_type, parameters_json,
			status, issued_by, created_at, reason_code, source_alert_id, request_mode,
			approval_status, approved_by, approved_at, approval_note, dispatched_at,
			attempt_count, last_attempt_at, device_command_id, result_code,
			override_of_command_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NULLIF($9,''), NULLIF($10,''), NULLIF($11,''),
			NULLIF($12,''), NULLIF($13,''), $14, NULLIF($15,''), $16, $17, $18,
			NULLIF($19,''), NULLIF($20,''), NULLIF($21,''), $22)`,
		c.ID, c.TenantID, c.VehicleID, c.CommandType, c.ParametersJSON, c.Status, c.IssuedBy,
		c.CreatedAt, c.ReasonCode, c.SourceAlertID, c.RequestMode, c.ApprovalStatus,
		c.ApprovedBy, c.ApprovedAt, c.ApprovalNote, c.DispatchedAt, c.AttemptCount,
		c.LastAttemptAt, c.DeviceCommandID, c.ResultCode, c.OverrideOfCommandID, c.ExpiresAt)
	return err
}

func (r *Repository) GetCommand(ctx context.Context, tenantID, commandID string) (*Command, error) {
	row := r.q(ctx).QueryRowContext(ctx, `SELECT `+commandColumns+`
		FROM vehicle_commands WHERE id = $1 AND tenant_id = $2`, commandID, tenantID)
	c, err := scanCommand(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return c, err
}

func (r *Repository) ListCommands(ctx context.Context, tenantID string, limit int) ([]Command, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.q(ctx).QueryContext(ctx, `SELECT `+commandColumns+`
		FROM vehicle_commands WHERE tenant_id = $1 AND request_mode IS NOT NULL
		ORDER BY created_at DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Command
	for rows.Next() {
		c, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ListExpirable returns in-flight commands past their TTL.
func (r *Repository) ListExpirable(ctx context.Context, tenantID string, now time.Time, limit int) ([]Command, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.q(ctx).QueryContext(ctx, `SELECT `+commandColumns+`
		FROM vehicle_commands
		WHERE tenant_id = $1 AND expires_at IS NOT NULL AND expires_at < $2
		  AND status IN ('pending', 'transmitted', 'acknowledged')
		ORDER BY expires_at LIMIT $3`, tenantID, now, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Command
	for rows.Next() {
		c, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// CommandPatch is the sparse SET list for one guarded status transition.
type CommandPatch struct {
	Status          string
	ApprovalStatus  string
	ApprovedBy      string
	ApprovedAt      *time.Time
	ApprovalNote    string
	DispatchedAt    *time.Time
	AcknowledgedAt  *time.Time
	ExecutedAt      *time.Time
	LastAttemptAt   *time.Time
	DeviceCommandID string
	ResultCode      string
	ErrorMessage    string
	BumpAttempt     bool
}

// PatchCommand applies the patch only when the row still has expectedStatus.
// false means another writer moved it first (no transition, no event).
func (r *Repository) PatchCommand(ctx context.Context, tenantID, commandID, expectedStatus string, p CommandPatch) (bool, error) {
	sets := []string{}
	args := []any{commandID, tenantID, expectedStatus}
	add := func(col string, v any) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if p.Status != "" {
		add("status", p.Status)
	}
	if p.ApprovalStatus != "" {
		add("approval_status", p.ApprovalStatus)
	}
	if p.ApprovedBy != "" {
		add("approved_by", p.ApprovedBy)
	}
	if p.ApprovedAt != nil {
		add("approved_at", p.ApprovedAt)
	}
	if p.ApprovalNote != "" {
		add("approval_note", p.ApprovalNote)
	}
	if p.DispatchedAt != nil {
		add("dispatched_at", p.DispatchedAt)
	}
	if p.AcknowledgedAt != nil {
		add("acknowledged_at", p.AcknowledgedAt)
	}
	if p.ExecutedAt != nil {
		add("executed_at", p.ExecutedAt)
	}
	if p.LastAttemptAt != nil {
		add("last_attempt_at", p.LastAttemptAt)
	}
	if p.DeviceCommandID != "" {
		add("device_command_id", p.DeviceCommandID)
	}
	if p.ResultCode != "" {
		add("result_code", p.ResultCode)
	}
	if p.ErrorMessage != "" {
		add("error_message", p.ErrorMessage)
	}
	if p.BumpAttempt {
		sets = append(sets, "attempt_count = COALESCE(attempt_count, 0) + 1")
	}
	if len(sets) == 0 {
		return false, fmt.Errorf("%w: empty command patch", ErrValidation)
	}
	res, err := r.q(ctx).ExecContext(ctx, `UPDATE vehicle_commands SET `+strings.Join(sets, ", ")+
		` WHERE id = $1 AND tenant_id = $2 AND status = $3`, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (r *Repository) AppendEvent(ctx context.Context, e Event, now time.Time) error {
	_, err := r.q(ctx).ExecContext(ctx, `
		INSERT INTO vehicle_command_events (id, tenant_id, command_id, vehicle_id,
			event_type, from_status, to_status, actor, details_json, occurred_at, created_at)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6,''), NULLIF($7,''), $8, $9, $10, $10)`,
		e.ID, e.TenantID, e.CommandID, e.VehicleID, e.EventType, e.FromStatus, e.ToStatus,
		e.Actor, e.DetailsJSON, now)
	return err
}

func (r *Repository) ListEvents(ctx context.Context, tenantID, commandID string) ([]Event, error) {
	rows, err := r.q(ctx).QueryContext(ctx, `
		SELECT id, tenant_id, command_id, vehicle_id, event_type,
		       COALESCE(from_status, ''), COALESCE(to_status, ''), actor,
		       details_json, occurred_at
		FROM vehicle_command_events
		WHERE tenant_id = $1 AND command_id = $2
		ORDER BY occurred_at, created_at`, tenantID, commandID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		var (
			e        Event
			occurred sql.NullString
		)
		if err := rows.Scan(&e.ID, &e.TenantID, &e.CommandID, &e.VehicleID, &e.EventType,
			&e.FromStatus, &e.ToStatus, &e.Actor, &e.DetailsJSON, &occurred); err != nil {
			return nil, err
		}
		if t := parseDBTime(occurred); t != nil {
			e.OccurredAt = *t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *Repository) GetState(ctx context.Context, tenantID, vehicleID string) (*State, error) {
	row := r.q(ctx).QueryRowContext(ctx, `
		SELECT vehicle_id, tenant_id, status, reason, COALESCE(source_alert_id, ''),
		       COALESCE(active_command_id, ''), locked_at, unlocked_at, last_command_at, updated_at
		FROM vehicle_lockdown_states WHERE vehicle_id = $1 AND tenant_id = $2`, vehicleID, tenantID)
	var (
		s                              State
		locked, unlocked, lastCmd, upd sql.NullString
	)
	err := row.Scan(&s.VehicleID, &s.TenantID, &s.Status, &s.Reason, &s.SourceAlertID,
		&s.ActiveCommandID, &locked, &unlocked, &lastCmd, &upd)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	s.LockedAt, s.UnlockedAt, s.LastCommandAt = parseDBTime(locked), parseDBTime(unlocked), parseDBTime(lastCmd)
	if t := parseDBTime(upd); t != nil {
		s.UpdatedAt = *t
	}
	return &s, nil
}

func (r *Repository) UpsertState(ctx context.Context, s State, now time.Time) error {
	_, err := r.q(ctx).ExecContext(ctx, `
		INSERT INTO vehicle_lockdown_states (vehicle_id, tenant_id, status, reason,
			source_alert_id, active_command_id, locked_at, unlocked_at, last_command_at,
			created_at, updated_at)
		VALUES ($1, $2, $3, $4, NULLIF($5,''), NULLIF($6,''), $7, $8, $9, $10, $10)
		ON CONFLICT (vehicle_id) DO UPDATE SET
			status = excluded.status,
			reason = excluded.reason,
			source_alert_id = COALESCE(excluded.source_alert_id, vehicle_lockdown_states.source_alert_id),
			active_command_id = excluded.active_command_id,
			locked_at = COALESCE(excluded.locked_at, vehicle_lockdown_states.locked_at),
			unlocked_at = COALESCE(excluded.unlocked_at, vehicle_lockdown_states.unlocked_at),
			last_command_at = excluded.last_command_at,
			updated_at = excluded.updated_at`,
		s.VehicleID, s.TenantID, s.Status, s.Reason, s.SourceAlertID, s.ActiveCommandID,
		s.LockedAt, s.UnlockedAt, s.LastCommandAt, now)
	return err
}

// ── row plumbing ──────────────────────────────────────────────────────────

const commandColumns = `id, tenant_id, vehicle_id, command_type, parameters_json, status,
	issued_by, COALESCE(approval_status, ''), COALESCE(approved_by, ''), approved_at,
	COALESCE(approval_note, ''), COALESCE(reason_code, ''), COALESCE(source_alert_id, ''),
	COALESCE(request_mode, ''), dispatched_at, COALESCE(attempt_count, 0), last_attempt_at,
	COALESCE(device_command_id, ''), COALESCE(result_code, ''),
	COALESCE(override_of_command_id, ''), expires_at, acknowledged_at, executed_at,
	COALESCE(error_message, ''), created_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanCommand(sc rowScanner) (*Command, error) {
	var (
		c                                     Command
		approvedAt, dispatchedAt, lastAttempt sql.NullString
		expiresAt, acknowledgedAt, executedAt sql.NullString
		createdAt                             sql.NullString
	)
	if err := sc.Scan(&c.ID, &c.TenantID, &c.VehicleID, &c.CommandType, &c.ParametersJSON,
		&c.Status, &c.IssuedBy, &c.ApprovalStatus, &c.ApprovedBy, &approvedAt,
		&c.ApprovalNote, &c.ReasonCode, &c.SourceAlertID, &c.RequestMode, &dispatchedAt,
		&c.AttemptCount, &lastAttempt, &c.DeviceCommandID, &c.ResultCode,
		&c.OverrideOfCommandID, &expiresAt, &acknowledgedAt, &executedAt,
		&c.ErrorMessage, &createdAt); err != nil {
		return nil, err
	}
	c.ApprovedAt = parseDBTime(approvedAt)
	c.DispatchedAt = parseDBTime(dispatchedAt)
	c.LastAttemptAt = parseDBTime(lastAttempt)
	c.ExpiresAt = parseDBTime(expiresAt)
	c.AcknowledgedAt = parseDBTime(acknowledgedAt)
	c.ExecutedAt = parseDBTime(executedAt)
	if t := parseDBTime(createdAt); t != nil {
		c.CreatedAt = *t
	}
	return &c, nil
}

func parseDBTime(ns sql.NullString) *time.Time {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil
	}
	s := strings.TrimSpace(ns.String)
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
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
