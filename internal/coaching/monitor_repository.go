package coaching

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const monitorWindowSelect = `
	SELECT id, tenant_id, assignment_id, driver_id, module_id,
	       window_start, window_end, pre_event_count, post_event_count,
	       outcome, evaluated_at, created_at, updated_at
	FROM coaching_monitor_windows`

func scanMonitorWindow(row rowScanner) (*MonitorWindow, error) {
	var w MonitorWindow
	var evaluatedAt sql.NullTime
	err := row.Scan(&w.ID, &w.TenantID, &w.AssignmentID, &w.DriverID, &w.ModuleID,
		&w.WindowStart, &w.WindowEnd, &w.PreEventCount, &w.PostEventCount,
		&w.Outcome, &evaluatedAt, &w.CreatedAt, &w.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if evaluatedAt.Valid {
		w.EvaluatedAt = &evaluatedAt.Time
	}
	return &w, nil
}

// InsertMonitorWindow is idempotent on assignment_id (UNIQUE in 00201): a
// re-run returns false instead of duplicating the window.
func (r *SQLRepository) InsertMonitorWindow(ctx context.Context, w *MonitorWindow) (bool, error) {
	if w.Outcome == "" {
		w.Outcome = MonitorPending
	}
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO coaching_monitor_windows
			(id, tenant_id, assignment_id, driver_id, module_id, window_start, window_end,
			 pre_event_count, post_event_count, outcome, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 0, 0, $8, $9, $9)
		ON CONFLICT (assignment_id) DO NOTHING`,
		w.ID, w.TenantID, w.AssignmentID, w.DriverID, w.ModuleID,
		dbTimestamp(w.WindowStart), dbTimestamp(w.WindowEnd), w.Outcome, dbTimestamp(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLRepository) GetMonitorWindow(ctx context.Context, tenantID, id string) (*MonitorWindow, error) {
	return scanMonitorWindow(r.db.QueryRowContext(ctx,
		monitorWindowSelect+` WHERE tenant_id = $1 AND id = $2`, tenantID, id))
}

func (r *SQLRepository) GetMonitorWindowByAssignment(ctx context.Context, tenantID, assignmentID string) (*MonitorWindow, error) {
	return scanMonitorWindow(r.db.QueryRowContext(ctx,
		monitorWindowSelect+` WHERE tenant_id = $1 AND assignment_id = $2`, tenantID, assignmentID))
}

func (r *SQLRepository) ListMonitorWindows(ctx context.Context, tenantID string, f MonitorFilter) ([]MonitorWindow, int, error) {
	conditions := []string{"tenant_id = $1"}
	args := []any{tenantID}
	idx := 2
	add := func(column, value string) {
		if value == "" {
			return
		}
		conditions = append(conditions, fmt.Sprintf("%s = $%d", column, idx))
		args = append(args, value)
		idx++
	}
	add("driver_id", f.DriverID)
	add("module_id", f.ModuleID)
	add("outcome", f.Outcome)
	add("assignment_id", f.AssignmentID)
	where := strings.Join(conditions, " AND ")

	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM coaching_monitor_windows WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	rows, err := r.db.QueryContext(ctx, monitorWindowSelect+
		fmt.Sprintf(` WHERE %s ORDER BY window_end DESC LIMIT $%d OFFSET $%d`, where, idx, idx+1),
		append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var out []MonitorWindow
	for rows.Next() {
		w, err := scanMonitorWindow(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *w)
	}
	return out, total, rows.Err()
}

// ListDueMonitorWindows returns PENDING windows whose post period has elapsed.
func (r *SQLRepository) ListDueMonitorWindows(ctx context.Context, tenantID string, now time.Time) ([]MonitorWindow, error) {
	rows, err := r.db.QueryContext(ctx, monitorWindowSelect+`
		WHERE tenant_id = $1 AND outcome = 'PENDING' AND window_end <= $2
		ORDER BY window_end ASC LIMIT 500`, tenantID, dbTimestamp(now))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []MonitorWindow
	for rows.Next() {
		w, err := scanMonitorWindow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

func (r *SQLRepository) UpdateMonitorWindowResult(ctx context.Context, tenantID, id string, pre, post int, outcome string, evaluatedAt *time.Time, now time.Time) error {
	var evaluated any
	if evaluatedAt != nil {
		evaluated = dbTimestamp(*evaluatedAt)
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_monitor_windows
		SET pre_event_count = $3, post_event_count = $4, outcome = $5,
		    evaluated_at = $6, updated_at = $7
		WHERE tenant_id = $1 AND id = $2`,
		tenantID, id, pre, post, outcome, evaluated, dbTimestamp(now))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountMappedRiskEvents counts the driver's events in [start, end) whose event
// type is mapped to the coaching module, split by source table.
func (r *SQLRepository) CountMappedRiskEvents(ctx context.Context, tenantID, driverID string, start, end time.Time, videoTypes, behaviourTypes []string) (int, error) {
	args := []any{tenantID, driverID, dbTimestamp(start), dbTimestamp(end)}
	sub := func(table string, types []string) string {
		if len(types) == 0 {
			return "0"
		}
		var placeholders []string
		for _, eventType := range types {
			args = append(args, eventType)
			placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
		}
		return fmt.Sprintf(`(SELECT COUNT(*) FROM %s WHERE tenant_id = $1 AND driver_id = $2
			AND event_time >= $3 AND event_time < $4 AND event_type IN (%s))`,
			table, strings.Join(placeholders, ", "))
	}
	videoExpr := sub("video_safety_events", videoTypes)

	behaviourExpr := "0"
	if len(behaviourTypes) > 0 {
		// shortcut: behaviour types match by UPPER(event_type) == mapped enum;
		// add an explicit mapping table when the behaviour enum diverges.
		var placeholders []string
		for _, eventType := range behaviourTypes {
			args = append(args, eventType)
			placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
		}
		behaviourExpr = fmt.Sprintf(`(SELECT COUNT(*) FROM driver_behaviour_events be
			JOIN drivers d ON d.id = be.driver_id AND d.tenant_id = $1
			WHERE be.driver_id = $2 AND be.occurred_at >= $3 AND be.occurred_at < $4
			AND UPPER(be.event_type) IN (%s))`, strings.Join(placeholders, ", "))
	}

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT `+videoExpr+` + `+behaviourExpr, args...).Scan(&total); err != nil {
		return 0, err
	}
	return total, nil
}

// ListCompletedAssignmentsWithoutWindow feeds the nightly backfill so a window
// missed at completion time is created on the next tick.
func (r *SQLRepository) ListCompletedAssignmentsWithoutWindow(ctx context.Context, tenantID string) ([]Assignment, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT a.id, a.tenant_id, a.driver_id, a.module_id, a.status, a.completed_at, a.updated_at
		FROM coaching_assignments a
		WHERE a.tenant_id = $1 AND a.status IN ('COMPLETED', 'ACKNOWLEDGED')
		  AND NOT EXISTS (SELECT 1 FROM coaching_monitor_windows w WHERE w.assignment_id = a.id)
		ORDER BY COALESCE(a.completed_at, a.updated_at) ASC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []Assignment
	for rows.Next() {
		var a Assignment
		var completed sql.NullTime
		if err := rows.Scan(&a.ID, &a.TenantID, &a.DriverID, &a.ModuleID, &a.Status, &completed, &a.UpdatedAt); err != nil {
			return nil, err
		}
		if completed.Valid {
			a.CompletedAt = &completed.Time
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (r *SQLRepository) ListMonitorTenantIDs(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM tenants WHERE status = 'active' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
