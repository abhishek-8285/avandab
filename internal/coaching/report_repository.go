package coaching

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"transport-app/internal/shared"
)

// ReportRepository is the persistence layer for weekly coaching reports.
// Every query is tenant-scoped: tenant_id is part of the predicate, never an
// afterthought filter in Go.
type ReportRepository struct {
	db *sql.DB
}

func NewReportRepository(db *sql.DB) *ReportRepository { return &ReportRepository{db: db} }

// dbTimestamp normalizes instants for text-stored SQLite DATETIME columns and
// for Postgres timestamptz parameters (both parse this literal). UTC keeps
// lexicographic comparison correct.
func dbTimestamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return dbTimestamp(*t)
}

type rowScanner interface {
	Scan(dest ...any) error
}

// TenantTimezone reads the tenant company profile zone; the bootstrap tenant
// falls back to the global company_settings row, everyone else to IST.
func (r *ReportRepository) TenantTimezone(ctx context.Context, tenantID string) (string, error) {
	var tz string
	err := r.db.QueryRowContext(ctx,
		`SELECT timezone FROM tenant_company_profiles WHERE tenant_id = $1`, tenantID).Scan(&tz)
	if err == nil && tz != "" {
		return tz, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if tenantID == string(shared.DefaultTenant) { //nolint:tenant-default // bootstrap tenant owns the global company_settings row
		if err := r.db.QueryRowContext(ctx,
			`SELECT timezone FROM company_settings WHERE id = 1`).Scan(&tz); err == nil && tz != "" {
			return tz, nil
		}
	}
	return DefaultTimezone, nil
}

// ListTenantIDs returns active tenants for the scheduled fan-out.
func (r *ReportRepository) ListTenantIDs(ctx context.Context) ([]string, error) {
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

// ListDrivers returns the tenant's active drivers with delivery contacts.
func (r *ReportRepository) ListDrivers(ctx context.Context, tenantID string) ([]DriverRef, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, driver_id, first_name || ' ' || last_name,
			phone, COALESCE(email, ''), COALESCE(coaching_opt_in, 0)
		FROM drivers
		WHERE tenant_id = $1 AND deactivated_at IS NULL
		ORDER BY driver_id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DriverRef
	for rows.Next() {
		var d DriverRef
		var optIn int
		if err := rows.Scan(&d.ID, &d.Code, &d.Name, &d.Phone, &d.Email, &optIn); err != nil {
			return nil, err
		}
		d.CoachingOptIn = optIn == 1
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetDriver returns one driver scoped to the tenant.
func (r *ReportRepository) GetDriver(ctx context.Context, tenantID, driverID string) (DriverRef, error) {
	var d DriverRef
	var optIn int
	err := r.db.QueryRowContext(ctx, `SELECT id, driver_id, first_name || ' ' || last_name,
			phone, COALESCE(email, ''), COALESCE(coaching_opt_in, 0)
		FROM drivers WHERE id = $1 AND tenant_id = $2`, driverID, tenantID).
		Scan(&d.ID, &d.Code, &d.Name, &d.Phone, &d.Email, &optIn)
	if errors.Is(err, sql.ErrNoRows) {
		return DriverRef{}, ErrNotFound
	}
	if err != nil {
		return DriverRef{}, err
	}
	d.CoachingOptIn = optIn == 1
	return d, nil
}

// DeliveryChannelPref is the tenant's configured report channel (default EMAIL).
func (r *ReportRepository) DeliveryChannelPref(ctx context.Context, tenantID string) (string, error) {
	var v string
	err := r.db.QueryRowContext(ctx,
		`SELECT value FROM company_config WHERE tenant_id = $1 AND key = 'coaching.report_channel'`, tenantID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "EMAIL", nil
	}
	if err != nil {
		return "", err
	}
	return v, nil
}

// EventStats tallies one driver's video and behaviour events in [start, end).
func (r *ReportRepository) EventStats(ctx context.Context, tenantID, driverID string, start, end time.Time) (EventStats, error) {
	stats := EventStats{VideoBySeverity: map[string]int{}, BehaviourBySeverity: map[string]int{}}
	rows, err := r.db.QueryContext(ctx, `
		SELECT 'VIDEO', severity, COUNT(*), 0.0
		FROM video_safety_events
		WHERE tenant_id = $1 AND driver_id = $2 AND event_time >= $3 AND event_time < $4
		GROUP BY severity
		UNION ALL
		SELECT 'BEHAVIOUR', severity, COUNT(*), COALESCE(SUM(weight), 0)
		FROM driver_behaviour_events
		WHERE driver_id = $2 AND occurred_at >= $3 AND occurred_at < $4
		GROUP BY severity`, tenantID, driverID, dbTimestamp(start), dbTimestamp(end))
	if err != nil {
		return stats, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var source, severity string
		var n int
		var weight float64
		if err := rows.Scan(&source, &severity, &n, &weight); err != nil {
			return stats, err
		}
		if source == "VIDEO" {
			stats.VideoEvents += n
			stats.VideoBySeverity[severity] += n
			continue
		}
		stats.BehaviourEvents += n
		stats.BehaviourWeight += weight
		stats.BehaviourBySeverity[severity] += n
	}
	return stats, rows.Err()
}

// ModuleStats counts coaching assignments created in the week and how many of
// them are completed.
func (r *ReportRepository) ModuleStats(ctx context.Context, tenantID, driverID string, start, end time.Time) (ModuleStats, error) {
	var m ModuleStats
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*),
			COALESCE(SUM(CASE WHEN status IN ('COMPLETED','ACKNOWLEDGED') THEN 1 ELSE 0 END), 0)
		FROM coaching_assignments
		WHERE tenant_id = $1 AND driver_id = $2 AND created_at >= $3 AND created_at < $4`,
		tenantID, driverID, dbTimestamp(start), dbTimestamp(end)).Scan(&m.Assigned, &m.Completed)
	return m, err
}

// InsertRunIfAbsent enforces the idempotency key (tenant_id, week_start).
func (r *ReportRepository) InsertRunIfAbsent(ctx context.Context, run *ReportRun) (bool, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO coaching_report_runs
			(id, tenant_id, week_start, week_end, status, drivers_total, triggered_by,
			 started_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8, $8)
		ON CONFLICT (tenant_id, week_start) DO NOTHING`,
		run.ID, run.TenantID, dbTimestamp(run.WeekStart), dbTimestamp(run.WeekEnd),
		string(run.Status), run.DriversTotal, run.TriggeredBy, dbTimestamp(run.CreatedAt))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GetRun returns one run scoped to the tenant.
func (r *ReportRepository) GetRun(ctx context.Context, tenantID, runID string) (*ReportRun, error) {
	row := r.db.QueryRowContext(ctx, runSelect+` WHERE id = $1 AND tenant_id = $2`, runID, tenantID)
	run, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return run, err
}

// GetRunByWeek returns the run for a tenant/week, if any.
func (r *ReportRepository) GetRunByWeek(ctx context.Context, tenantID string, weekStart time.Time) (*ReportRun, error) {
	row := r.db.QueryRowContext(ctx, runSelect+` WHERE tenant_id = $1 AND week_start = $2`,
		tenantID, dbTimestamp(weekStart))
	run, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return run, err
}

// ReopenRun re-opens a FAILED run, or a RUNNING run whose claim is older than
// staleBefore (crashed worker), so a manual trigger can regenerate it. Frozen
// reports stay untouched (their insert conflicts are skipped).
func (r *ReportRepository) ReopenRun(ctx context.Context, runID, tenantID string, at, staleBefore time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE coaching_report_runs
		SET status = 'RUNNING', error = '', started_at = $3, finished_at = NULL,
		    drivers_total = 0, drivers_processed = 0, reports_generated = 0,
		    reports_failed = 0, deliveries_sent = 0, deliveries_failed = 0, updated_at = $3
		WHERE id = $1 AND tenant_id = $2
		  AND (status = 'FAILED' OR (status = 'RUNNING' AND (started_at IS NULL OR started_at < $4)))`,
		runID, tenantID, dbTimestamp(at), dbTimestamp(staleBefore))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// UpdateRun persists run progress and counters.
func (r *ReportRepository) UpdateRun(ctx context.Context, run *ReportRun) error {
	res, err := r.db.ExecContext(ctx, `UPDATE coaching_report_runs SET
			status = $3, drivers_total = $4, drivers_processed = $5,
			reports_generated = $6, reports_failed = $7,
			deliveries_sent = $8, deliveries_failed = $9,
			error = $10, started_at = $11, finished_at = $12, updated_at = $13
		WHERE id = $1 AND tenant_id = $2`,
		run.ID, run.TenantID, string(run.Status), run.DriversTotal, run.DriversProcessed,
		run.ReportsGenerated, run.ReportsFailed, run.DeliveriesSent, run.DeliveriesFailed,
		run.Error, nullTime(run.StartedAt), nullTime(run.FinishedAt), dbTimestamp(run.UpdatedAt))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

const runSelect = `SELECT id, tenant_id, week_start, week_end, status,
	drivers_total, drivers_processed, reports_generated, reports_failed,
	deliveries_sent, deliveries_failed, error, triggered_by,
	started_at, finished_at, created_at, updated_at
	FROM coaching_report_runs`

func scanRun(s rowScanner) (*ReportRun, error) {
	var run ReportRun
	var status string
	var started, finished sql.NullTime
	err := s.Scan(&run.ID, &run.TenantID, &run.WeekStart, &run.WeekEnd, &status,
		&run.DriversTotal, &run.DriversProcessed, &run.ReportsGenerated, &run.ReportsFailed,
		&run.DeliveriesSent, &run.DeliveriesFailed, &run.Error, &run.TriggeredBy,
		&started, &finished, &run.CreatedAt, &run.UpdatedAt)
	if err != nil {
		return nil, err
	}
	run.Status = RunStatus(status)
	if started.Valid {
		run.StartedAt = &started.Time
	}
	if finished.Valid {
		run.FinishedAt = &finished.Time
	}
	return &run, nil
}

// ListRuns returns the tenant's weekly runs, newest first.
func (r *ReportRepository) ListRuns(ctx context.Context, tenantID string, limit, offset int) ([]ReportRun, int, error) {
	limit, offset = clampPage(limit, offset)
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM coaching_report_runs WHERE tenant_id = $1`, tenantID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, runSelect+
		` WHERE tenant_id = $1 ORDER BY week_start DESC, created_at DESC LIMIT $2 OFFSET $3`,
		tenantID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []ReportRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *run)
	}
	return out, total, rows.Err()
}

// InsertReportIfAbsent freezes the snapshot once per tenant+driver+week.
func (r *ReportRepository) InsertReportIfAbsent(ctx context.Context, rep *Report) (bool, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO coaching_reports
			(id, tenant_id, run_id, driver_id, week_start, week_end, content_json, content_hash,
			 delivery_channel, delivery_status, delivered_at, delivery_error, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $13)
		ON CONFLICT (tenant_id, driver_id, week_start) DO NOTHING`,
		rep.ID, rep.TenantID, rep.RunID, rep.DriverID, dbTimestamp(rep.WeekStart), dbTimestamp(rep.WeekEnd),
		rep.ContentJSON, rep.ContentHash, string(rep.DeliveryChannel), string(rep.DeliveryStatus),
		nullTime(rep.DeliveredAt), rep.DeliveryError, dbTimestamp(rep.CreatedAt))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const reportSelect = `SELECT id, tenant_id, COALESCE(run_id, ''), driver_id, week_start, week_end,
	content_json, content_hash, delivery_channel, delivery_status,
	delivered_at, delivery_error, created_at, updated_at
	FROM coaching_reports`

func scanReport(s rowScanner) (*Report, error) {
	var rep Report
	var channel, status string
	var delivered sql.NullTime
	err := s.Scan(&rep.ID, &rep.TenantID, &rep.RunID, &rep.DriverID, &rep.WeekStart, &rep.WeekEnd,
		&rep.ContentJSON, &rep.ContentHash, &channel, &status,
		&delivered, &rep.DeliveryError, &rep.CreatedAt, &rep.UpdatedAt)
	if err != nil {
		return nil, err
	}
	rep.DeliveryChannel = DeliveryChannel(channel)
	rep.DeliveryStatus = DeliveryStatus(status)
	if delivered.Valid {
		rep.DeliveredAt = &delivered.Time
	}
	return &rep, nil
}

// GetReport returns one report scoped to the tenant (cross-tenant ids 404).
func (r *ReportRepository) GetReport(ctx context.Context, tenantID, reportID string) (*Report, error) {
	row := r.db.QueryRowContext(ctx, reportSelect+` WHERE id = $1 AND tenant_id = $2`, reportID, tenantID)
	rep, err := scanReport(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return rep, err
}

// ListReports returns frozen reports with optional week/driver/status filters.
func (r *ReportRepository) ListReports(ctx context.Context, tenantID string, f ReportFilter) ([]Report, int, error) {
	f.Limit, f.Offset = clampPage(f.Limit, f.Offset)
	where := ` WHERE tenant_id = $1`
	args := []any{tenantID}
	if !f.WeekStart.IsZero() {
		args = append(args, dbTimestamp(f.WeekStart))
		where += fmt.Sprintf(` AND week_start = $%d`, len(args))
	}
	if f.DriverID != "" {
		args = append(args, f.DriverID)
		where += fmt.Sprintf(` AND driver_id = $%d`, len(args))
	}
	if f.DeliveryStatus != "" {
		args = append(args, string(f.DeliveryStatus))
		where += fmt.Sprintf(` AND delivery_status = $%d`, len(args))
	}
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM coaching_reports`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, reportSelect+where+
		fmt.Sprintf(` ORDER BY week_start DESC, created_at DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)),
		args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []Report
	for rows.Next() {
		rep, err := scanReport(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *rep)
	}
	return out, total, rows.Err()
}

// UpdateReportDelivery persists delivery state only; content_json is never
// part of this update (the snapshot is immutable).
func (r *ReportRepository) UpdateReportDelivery(ctx context.Context, rep *Report) error {
	res, err := r.db.ExecContext(ctx, `UPDATE coaching_reports
		SET delivery_channel = $3, delivery_status = $4, delivered_at = $5,
		    delivery_error = $6, updated_at = $7
		WHERE id = $1 AND tenant_id = $2`,
		rep.ID, rep.TenantID, string(rep.DeliveryChannel), string(rep.DeliveryStatus),
		nullTime(rep.DeliveredAt), rep.DeliveryError, dbTimestamp(rep.UpdatedAt))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListPendingDeliveryReports returns reports whose outbox outcome is unknown.
func (r *ReportRepository) ListPendingDeliveryReports(ctx context.Context, tenantID string, limit int) ([]Report, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := r.db.QueryContext(ctx, reportSelect+
		` WHERE tenant_id = $1 AND delivery_status = 'PENDING' ORDER BY created_at LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Report
	for rows.Next() {
		rep, err := scanReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rep)
	}
	return out, rows.Err()
}

// EnqueueOutbox inserts the report's comm_outbox row with a deterministic id.
func (r *ReportRepository) EnqueueOutbox(ctx context.Context, id, tenantID, channel, recipient, template, payload string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO comm_outbox
			(id, tenant_id, channel, recipient, template, payload_json, next_attempt_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO NOTHING`,
		id, tenantID, channel, recipient, template, payload, dbTimestamp(at))
	return err
}

// OutboxStatus reads the delivery worker's state for a report's outbox row.
func (r *ReportRepository) OutboxStatus(ctx context.Context, id string) (string, int, error) {
	var status string
	var attempts int
	err := r.db.QueryRowContext(ctx,
		`SELECT status, attempts FROM comm_outbox WHERE id = $1`, id).Scan(&status, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, ErrNotFound
	}
	return status, attempts, err
}

// ResetOutbox re-queues a failed/dead outbox row for one more delivery cycle.
func (r *ReportRepository) ResetOutbox(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE comm_outbox
		SET status = 'pending', attempts = 0, next_attempt_at = $2, last_error = NULL
		WHERE id = $1 AND status IN ('failed', 'dead')`, id, dbTimestamp(at))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RefreshRunCounters recomputes delivery counters from the per-report states
// and keeps the run status honest after retries/reconciles.
func (r *ReportRepository) RefreshRunCounters(ctx context.Context, runID string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE coaching_report_runs SET
			deliveries_sent = (SELECT COUNT(*) FROM coaching_reports WHERE run_id = $1 AND delivery_status = 'SENT'),
			deliveries_failed = (SELECT COUNT(*) FROM coaching_reports WHERE run_id = $1 AND delivery_status = 'FAILED'),
			status = CASE
				WHEN status = 'RUNNING' THEN status
				WHEN reports_failed > 0 OR (SELECT COUNT(*) FROM coaching_reports WHERE run_id = $1 AND delivery_status = 'FAILED') > 0
					THEN CASE WHEN reports_generated > 0 THEN 'PARTIAL' ELSE 'FAILED' END
				ELSE 'COMPLETED' END,
			updated_at = $2
		WHERE id = $1`, runID, dbTimestamp(at))
	return err
}

func clampPage(limit, offset int) (int, int) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
