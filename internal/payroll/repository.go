package payroll

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Repository is the tenant-scoped SQL store for payroll. Every query filters by
// tenant_id: a row from another tenant resolves as ErrNotFound, never returned.
type Repository struct {
	db *sql.DB
}

// NewRepository constructs a payroll repository.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// DriverRef is a driver option for the payroll UI.
type DriverRef struct {
	ID   string
	Name string
}

// GetDriver returns the driver's display name, or ErrNotFound when the driver
// does not belong to the tenant.
func (r *Repository) GetDriver(ctx context.Context, tenantID, driverID string) (string, error) {
	var name string
	err := r.db.QueryRowContext(ctx, `
		SELECT TRIM(COALESCE(first_name,'') || ' ' || COALESCE(last_name,''))
		FROM drivers WHERE tenant_id = $1 AND id = $2`, tenantID, driverID).Scan(&name)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	return name, nil
}

// ListDrivers lists driver options for the tenant (UI selectors only).
func (r *Repository) ListDrivers(ctx context.Context, tenantID string) ([]DriverRef, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, TRIM(COALESCE(first_name,'') || ' ' || COALESCE(last_name,''))
		FROM drivers WHERE tenant_id = $1 ORDER BY first_name, last_name LIMIT 1000`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DriverRef
	for rows.Next() {
		var d DriverRef
		if err := rows.Scan(&d.ID, &d.Name); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// UpsertAttendance writes one day, replacing an existing manual/app mark for
// the same (tenant, driver, date) - the UNIQUE key is the idempotency guard.
func (r *Repository) UpsertAttendance(ctx context.Context, a *Attendance) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO driver_attendance
		    (id, tenant_id, driver_id, attendance_date, status, source, notes, recorded_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT (tenant_id, driver_id, attendance_date) DO UPDATE SET
		    status = excluded.status, source = excluded.source, notes = excluded.notes,
		    recorded_by = excluded.recorded_by, updated_at = CURRENT_TIMESTAMP`,
		a.ID, a.TenantID, a.DriverID, a.Date, string(a.Status), string(a.Source), a.Notes, a.RecordedBy)
	return err
}

// GetAttendance returns one day's mark, or ErrNotFound.
func (r *Repository) GetAttendance(ctx context.Context, tenantID, driverID, date string) (*Attendance, error) {
	var a Attendance
	var status, source string
	err := r.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, driver_id, attendance_date, status, source, notes, recorded_by, created_at, updated_at
		FROM driver_attendance WHERE tenant_id = $1 AND driver_id = $2 AND attendance_date = $3`,
		tenantID, driverID, date).
		Scan(&a.ID, &a.TenantID, &a.DriverID, &a.Date, &status, &source, &a.Notes, &a.RecordedBy, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.Status, a.Source = AttendanceStatus(status), AttendanceSource(source)
	return &a, nil
}

// ListAttendance returns the month's marks for one driver, oldest first.
func (r *Repository) ListAttendance(ctx context.Context, tenantID, driverID, period string) ([]Attendance, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, driver_id, attendance_date, status, source, notes, recorded_by, created_at, updated_at
		FROM driver_attendance
		WHERE tenant_id = $1 AND driver_id = $2 AND substr(attendance_date, 1, 7) = $3
		ORDER BY attendance_date`, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Attendance
	for rows.Next() {
		var a Attendance
		var status, source string
		if err := rows.Scan(&a.ID, &a.TenantID, &a.DriverID, &a.Date, &status, &source, &a.Notes, &a.RecordedBy, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		a.Status, a.Source = AttendanceStatus(status), AttendanceSource(source)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListTripProjections reads the driver's trips for the month. Km prefers the
// odometer delta and falls back to the route distance; the tripsheet never
// writes trips.
func (r *Repository) ListTripProjections(ctx context.Context, tenantID, driverID, period string) ([]TripProjection, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT t.id, t.trip_number, t.departure_time, t.status,
		       COALESCE(NULLIF(t.close_odometer - t.start_odometer, 0), rt.distance, 0)
		FROM trips t
		LEFT JOIN routes rt ON rt.id = t.route_id
		WHERE t.tenant_id = $1 AND t.driver_id = $2
		  AND substr(CAST(t.departure_time AS TEXT), 1, 7) = $3
		  AND t.status NOT IN ('cancelled', 'draft')
		ORDER BY t.departure_time`, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TripProjection
	for rows.Next() {
		var p TripProjection
		if err := rows.Scan(&p.TripID, &p.TripNumber, &p.Departure, &p.Status, &p.Km); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreateAdjustment appends one bonus/deduction line.
func (r *Repository) CreateAdjustment(ctx context.Context, a *TripsheetAdjustment) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO payroll_tripsheet_adjustments
		    (id, tenant_id, driver_id, period, kind, amount, reason, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, CURRENT_TIMESTAMP)`,
		a.ID, a.TenantID, a.DriverID, a.Period, a.Kind, a.Amount, a.Reason, a.CreatedBy)
	return err
}

// ListAdjustments returns the month's adjustment lines for one driver.
func (r *Repository) ListAdjustments(ctx context.Context, tenantID, driverID, period string) ([]TripsheetAdjustment, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, driver_id, period, kind, amount, reason, created_by, created_at
		FROM payroll_tripsheet_adjustments
		WHERE tenant_id = $1 AND driver_id = $2 AND period = $3
		ORDER BY created_at`, tenantID, driverID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TripsheetAdjustment
	for rows.Next() {
		var a TripsheetAdjustment
		if err := rows.Scan(&a.ID, &a.TenantID, &a.DriverID, &a.Period, &a.Kind, &a.Amount, &a.Reason, &a.CreatedBy, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// UpsertBudget writes one tenant/period/category budget line.
func (r *Repository) UpsertBudget(ctx context.Context, b *Budget) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO payroll_budgets (id, tenant_id, period, category, amount, notes, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT (tenant_id, period, category) DO UPDATE SET
		    amount = excluded.amount, notes = excluded.notes, updated_at = CURRENT_TIMESTAMP`,
		b.ID, b.TenantID, b.Period, b.Category, b.Amount, b.Notes, b.CreatedBy)
	return err
}

// GetBudget returns one budget line, or ErrNotFound.
func (r *Repository) GetBudget(ctx context.Context, tenantID, period, category string) (*Budget, error) {
	var b Budget
	err := r.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, period, category, amount, notes, created_by, created_at, updated_at
		FROM payroll_budgets WHERE tenant_id = $1 AND period = $2 AND category = $3`,
		tenantID, period, category).
		Scan(&b.ID, &b.TenantID, &b.Period, &b.Category, &b.Amount, &b.Notes, &b.CreatedBy, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &b, nil
}

// ListBudgets returns the period's budget lines ordered by category.
func (r *Repository) ListBudgets(ctx context.Context, tenantID, period string) ([]Budget, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, period, category, amount, notes, created_by, created_at, updated_at
		FROM payroll_budgets WHERE tenant_id = $1 AND period = $2 ORDER BY category`, tenantID, period)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Budget
	for rows.Next() {
		var b Budget
		if err := rows.Scan(&b.ID, &b.TenantID, &b.Period, &b.Category, &b.Amount, &b.Notes, &b.CreatedBy, &b.CreatedAt, &b.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// BudgetActuals computes the actual spend per budget category for a period:
// approved/paid salary runs, fuel issues, maintenance job cards and approved
// non-fuel driver expenses. Unmapped categories report zero.
func (r *Repository) BudgetActuals(ctx context.Context, tenantID, period string) (map[string]float64, error) {
	out := map[string]float64{
		BudgetDriverSalary: 0, BudgetFuel: 0, BudgetMaintenance: 0, BudgetKharcha: 0, BudgetOther: 0,
	}
	queries := []struct {
		category string
		query    string
	}{
		{BudgetDriverSalary, `SELECT COALESCE(SUM(net_amount), 0) FROM payroll_salary_runs
			WHERE tenant_id = $1 AND period = $2 AND status IN ('approved', 'paid')`},
		{BudgetFuel, `SELECT COALESCE(SUM(total_cost), 0) FROM fuel_issues
			WHERE tenant_id = $1 AND substr(CAST(issued_at AS TEXT), 1, 7) = $2`},
		{BudgetMaintenance, `SELECT COALESCE(SUM(COALESCE(cost_actual, cost_estimate, 0)), 0) FROM work_orders
			WHERE tenant_id = $1 AND status <> 'cancelled'
			  AND substr(CAST(COALESCE(closed_at, created_at) AS TEXT), 1, 7) = $2`},
		{BudgetKharcha, `SELECT COALESCE(SUM(amount), 0) FROM driver_expenses
			WHERE tenant_id = $1 AND status = 'approved' AND category <> 'fuel'
			  AND substr(CAST(created_at AS TEXT), 1, 7) = $2`},
	}
	for _, q := range queries {
		var v float64
		if err := r.db.QueryRowContext(ctx, q.query, tenantID, period).Scan(&v); err != nil {
			return nil, fmt.Errorf("budget actual %s: %w", q.category, err)
		}
		out[q.category] = Round2(v)
	}
	return out, nil
}

// UpsertStructure writes the per-driver (or default, driver_id ”) structure.
func (r *Repository) UpsertStructure(ctx context.Context, s *SalaryStructure) error {
	active := 0
	if s.IsActive {
		active = 1
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO payroll_salary_structures
		    (id, tenant_id, driver_id, base_monthly, per_day, per_km, currency, effective_from, is_active, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT (tenant_id, driver_id) DO UPDATE SET
		    base_monthly = excluded.base_monthly, per_day = excluded.per_day, per_km = excluded.per_km,
		    currency = excluded.currency, effective_from = excluded.effective_from,
		    is_active = excluded.is_active, updated_at = CURRENT_TIMESTAMP`,
		s.ID, s.TenantID, s.DriverID, s.BaseMonthly, s.PerDay, s.PerKm, s.Currency, s.EffectiveFrom, active, s.CreatedBy)
	return err
}

func scanStructure(row interface{ Scan(...any) error }) (*SalaryStructure, error) {
	var s SalaryStructure
	var active int
	if err := row.Scan(&s.ID, &s.TenantID, &s.DriverID, &s.BaseMonthly, &s.PerDay, &s.PerKm,
		&s.Currency, &s.EffectiveFrom, &active, &s.CreatedBy, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	s.IsActive = active == 1
	return &s, nil
}

const structureColumns = `id, tenant_id, driver_id, base_monthly, per_day, per_km, currency, effective_from, is_active, created_by, created_at, updated_at`

// GetStructure returns the exact structure for driverID (” = tenant
// default), or ErrNotFound.
func (r *Repository) GetStructure(ctx context.Context, tenantID, driverID string) (*SalaryStructure, error) {
	s, err := scanStructure(r.db.QueryRowContext(ctx, `
		SELECT `+structureColumns+` FROM payroll_salary_structures
		WHERE tenant_id = $1 AND driver_id = $2 AND is_active = 1`, tenantID, driverID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return s, nil
}

// GetEffectiveStructure prefers the driver's own active structure and falls
// back to the tenant default (driver_id ”).
func (r *Repository) GetEffectiveStructure(ctx context.Context, tenantID, driverID string) (*SalaryStructure, error) {
	s, err := scanStructure(r.db.QueryRowContext(ctx, `
		SELECT `+structureColumns+` FROM payroll_salary_structures
		WHERE tenant_id = $1 AND is_active = 1 AND driver_id IN ($2, '')
		ORDER BY CASE WHEN driver_id = $2 THEN 0 ELSE 1 END
		LIMIT 1`, tenantID, driverID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return s, nil
}

// SumOutstandingAdvances totals approved advance requests not yet attached to a
// settlement for the month. Driver expenses of category 'advance' are already
// deducted per trip by the settlement flow, so they are intentionally excluded
// here to avoid double deduction.
func (r *Repository) SumOutstandingAdvances(ctx context.Context, tenantID, driverID, period string) (float64, error) {
	var total float64
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(amount), 0) FROM driver_advance_requests
		WHERE tenant_id = $1 AND driver_id = $2 AND status = 'approved' AND settlement_id IS NULL
		  AND substr(CAST(requested_at AS TEXT), 1, 7) = $3`, tenantID, driverID, period).Scan(&total)
	if err != nil {
		return 0, err
	}
	return Round2(total), nil
}

const runColumns = `pr.id, pr.tenant_id, pr.driver_id, pr.period, pr.structure_id,
	pr.base_amount, pr.per_day_amount, pr.per_km_amount, pr.days_in_month, pr.payable_days,
	pr.total_km, pr.bonus_amount, pr.penalties_deducted, pr.advances_deducted,
	pr.gross_amount, pr.total_deductions, pr.net_amount, pr.status, pr.created_by,
	pr.submitted_at, pr.approved_by, pr.approved_at, pr.rejected_by, pr.rejected_at,
	pr.reject_reason, pr.payout_instruction_id, pr.paid_at, pr.payslip_json, pr.created_at, pr.updated_at`

func scanRun(scanner interface{ Scan(...any) error }) (*SalaryRun, error) {
	var run SalaryRun
	var status string
	var submittedAt, approvedAt, rejectedAt, paidAt sql.NullTime
	err := scanner.Scan(
		&run.ID, &run.TenantID, &run.DriverID, &run.Period, &run.StructureID,
		&run.BaseAmount, &run.PerDayAmount, &run.PerKmAmount, &run.DaysInMonth, &run.PayableDays,
		&run.TotalKm, &run.BonusAmount, &run.PenaltiesDeducted, &run.AdvancesDeducted,
		&run.GrossAmount, &run.TotalDeductions, &run.NetAmount, &status, &run.CreatedBy,
		&submittedAt, &run.ApprovedBy, &approvedAt, &run.RejectedBy, &rejectedAt,
		&run.RejectReason, &run.PayoutInstructionID, &paidAt, &run.PayslipJSON, &run.CreatedAt, &run.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	run.Status = SalaryRunStatus(status)
	if submittedAt.Valid {
		run.SubmittedAt = &submittedAt.Time
	}
	if approvedAt.Valid {
		run.ApprovedAt = &approvedAt.Time
	}
	if rejectedAt.Valid {
		run.RejectedAt = &rejectedAt.Time
	}
	if paidAt.Valid {
		run.PaidAt = &paidAt.Time
	}
	return &run, nil
}

// CreateRun inserts the run header and its payslip lines atomically.
func (r *Repository) CreateRun(ctx context.Context, run *SalaryRun, lines []SalaryLine) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO payroll_salary_runs
		    (id, tenant_id, driver_id, period, structure_id, base_amount, per_day_amount,
		     per_km_amount, days_in_month, payable_days, total_km, bonus_amount,
		     penalties_deducted, advances_deducted, gross_amount, total_deductions,
		     net_amount, status, created_by, payslip_json, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
		run.ID, run.TenantID, run.DriverID, run.Period, run.StructureID, run.BaseAmount,
		run.PerDayAmount, run.PerKmAmount, run.DaysInMonth, run.PayableDays, run.TotalKm,
		run.BonusAmount, run.PenaltiesDeducted, run.AdvancesDeducted, run.GrossAmount,
		run.TotalDeductions, run.NetAmount, string(run.Status), run.CreatedBy, run.PayslipJSON); err != nil {
		return err
	}
	for _, line := range lines {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO payroll_salary_lines (id, tenant_id, run_id, line_type, component, label, amount, ref_id, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,CURRENT_TIMESTAMP)`,
			line.ID, line.TenantID, line.RunID, line.LineType, line.Component, line.Label, line.Amount, line.RefID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetRun returns one run with its lines, tenant-scoped.
func (r *Repository) GetRun(ctx context.Context, tenantID, runID string) (*SalaryRun, error) {
	run, err := scanRun(r.db.QueryRowContext(ctx, `
		SELECT `+runColumns+` FROM payroll_salary_runs pr
		WHERE pr.tenant_id = $1 AND pr.id = $2`, tenantID, runID))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := r.loadLines(ctx, run); err != nil {
		return nil, err
	}
	if err := r.loadDriverName(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

// GetRunByDriverPeriod returns the unique run for driver+period, or ErrNotFound.
func (r *Repository) GetRunByDriverPeriod(ctx context.Context, tenantID, driverID, period string) (*SalaryRun, error) {
	run, err := scanRun(r.db.QueryRowContext(ctx, `
		SELECT `+runColumns+` FROM payroll_salary_runs pr
		WHERE pr.tenant_id = $1 AND pr.driver_id = $2 AND pr.period = $3`, tenantID, driverID, period))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if err := r.loadLines(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

func (r *Repository) loadLines(ctx context.Context, run *SalaryRun) error {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, run_id, line_type, component, label, amount, ref_id, created_at
		FROM payroll_salary_lines WHERE tenant_id = $1 AND run_id = $2 ORDER BY created_at, id`, run.TenantID, run.ID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var l SalaryLine
		if err := rows.Scan(&l.ID, &l.TenantID, &l.RunID, &l.LineType, &l.Component, &l.Label, &l.Amount, &l.RefID, &l.CreatedAt); err != nil {
			return err
		}
		run.Lines = append(run.Lines, l)
	}
	return rows.Err()
}

func (r *Repository) loadDriverName(ctx context.Context, run *SalaryRun) error {
	return r.db.QueryRowContext(ctx, `
		SELECT TRIM(COALESCE(first_name,'') || ' ' || COALESCE(last_name,''))
		FROM drivers WHERE tenant_id = $1 AND id = $2`, run.TenantID, run.DriverID).Scan(&run.DriverName)
}

// ListRuns lists runs for a period (all periods when period is empty), newest
// first. Lines are omitted; the detail endpoint loads them.
func (r *Repository) ListRuns(ctx context.Context, tenantID, period, status string) ([]SalaryRun, error) {
	conditions := []string{"pr.tenant_id = $1"}
	args := []interface{}{tenantID}
	if period != "" {
		args = append(args, period)
		conditions = append(conditions, fmt.Sprintf("pr.period = $%d", len(args)))
	}
	if status != "" {
		args = append(args, status)
		conditions = append(conditions, fmt.Sprintf("pr.status = $%d", len(args)))
	}
	query := `SELECT ` + runColumns + ` FROM payroll_salary_runs pr WHERE ` +
		strings.Join(conditions, " AND ") + ` ORDER BY pr.period DESC, pr.created_at DESC LIMIT 500`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SalaryRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *run)
	}
	return out, rows.Err()
}

// SubmitRun moves draft -> pending_approval. changed is false when the run was
// already submitted or decided (CAS).
func (r *Repository) SubmitRun(ctx context.Context, tenantID, runID string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE payroll_salary_runs
		SET status = 'pending_approval', submitted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $1 AND id = $2 AND status = 'draft'`, tenantID, runID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ApproveRun moves pending_approval -> approved (CAS on the pending state).
func (r *Repository) ApproveRun(ctx context.Context, tenantID, runID, approverID string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE payroll_salary_runs
		SET status = 'approved', approved_by = $3, approved_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $1 AND id = $2 AND status = 'pending_approval'`, tenantID, runID, approverID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RejectRun moves pending_approval -> rejected (CAS on the pending state).
func (r *Repository) RejectRun(ctx context.Context, tenantID, runID, approverID, reason string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE payroll_salary_runs
		SET status = 'rejected', rejected_by = $3, rejected_at = CURRENT_TIMESTAMP,
		    reject_reason = $4, updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $1 AND id = $2 AND status = 'pending_approval'`, tenantID, runID, approverID, reason)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetRunPayout stamps the payout instruction exactly once (empty -> id).
func (r *Repository) SetRunPayout(ctx context.Context, tenantID, runID, payoutID string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE payroll_salary_runs
		SET payout_instruction_id = $3, updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $1 AND id = $2 AND payout_instruction_id = ''`, tenantID, runID, payoutID)
	return err
}

// MarkRunPaid closes an approved run after the rail settled it.
func (r *Repository) MarkRunPaid(ctx context.Context, tenantID, runID string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE payroll_salary_runs
		SET status = 'paid', paid_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $1 AND id = $2 AND status = 'approved'`, tenantID, runID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
