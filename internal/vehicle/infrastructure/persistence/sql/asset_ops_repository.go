package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"transport-app/internal/repository"
	"transport-app/internal/vehicle/domain/assetops"
)

// AssetOpsRepository persists the asset-class satellites introduced by
// migrations 00217 (trailers) and 00218 (machinery). Raw SQL on purpose: the
// satellites are narrow and sqlc-generated queries do not cover them.
type AssetOpsRepository struct {
	dbConn *sql.DB
}

// NewAssetOpsRepository creates the satellite repository.
func NewAssetOpsRepository(dbConn *sql.DB) *AssetOpsRepository {
	return &AssetOpsRepository{dbConn: dbConn}
}

type assetOpsDB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (r *AssetOpsRepository) db(ctx context.Context) assetOpsDB {
	if tx := repository.TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.dbConn
}

func (r *AssetOpsRepository) withTx(ctx context.Context, fn func(context.Context) error) error {
	if repository.TxFromContext(ctx) != nil {
		return fn(ctx)
	}
	tx, err := r.dbConn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(repository.WithTxInContext(ctx, tx)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (r *AssetOpsRepository) UpsertProfile(ctx context.Context, p assetops.Profile) error {
	res, err := r.db(ctx).ExecContext(ctx, `
		INSERT INTO vehicle_ops_profiles (vehicle_id, tenant_id, asset_class, asset_subtype, engine_hours, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT(vehicle_id) DO UPDATE SET
			asset_class = excluded.asset_class,
			asset_subtype = excluded.asset_subtype,
			engine_hours = excluded.engine_hours,
			updated_at = CURRENT_TIMESTAMP
		WHERE vehicle_ops_profiles.tenant_id = excluded.tenant_id`,
		p.VehicleID, p.TenantID, string(p.AssetClass), nullString(p.AssetSubtype), p.EngineHours)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("asset profile %s belongs to another tenant", p.VehicleID)
	}
	return nil
}

func (r *AssetOpsRepository) GetProfile(ctx context.Context, tenantID, vehicleID string) (assetops.Profile, error) {
	var p assetops.Profile
	var class, subtype string
	err := r.db(ctx).QueryRowContext(ctx, `
		SELECT vehicle_id, tenant_id, asset_class, COALESCE(asset_subtype, ''), engine_hours
		FROM vehicle_ops_profiles
		WHERE vehicle_id = $1 AND tenant_id = $2`, vehicleID, tenantID).
		Scan(&p.VehicleID, &p.TenantID, &class, &subtype, &p.EngineHours)
	if err != nil {
		return assetops.Profile{}, err
	}
	p.AssetClass = assetops.AssetClass(class)
	p.AssetSubtype = subtype
	return p, nil
}

func (r *AssetOpsRepository) ListByClass(ctx context.Context, tenantID string, class assetops.AssetClass, limit, offset int) ([]assetops.AssetSummary, int64, error) {
	rows, err := r.db(ctx).QueryContext(ctx, `
		SELECT v.id, v.registration_number, v.vehicle_number, v.status, v.odometer,
		       p.asset_class, COALESCE(p.asset_subtype, ''), p.engine_hours
		FROM vehicle_ops_profiles p
		JOIN vehicles v ON v.id = p.vehicle_id AND v.tenant_id = p.tenant_id
		WHERE p.tenant_id = $1 AND p.asset_class = $2
		ORDER BY v.registration_number
		LIMIT $3 OFFSET $4`, tenantID, string(class), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]assetops.AssetSummary, 0)
	for rows.Next() {
		var a assetops.AssetSummary
		var c string
		if err := rows.Scan(&a.ID, &a.RegistrationNumber, &a.VehicleNumber, &a.Status,
			&a.Odometer, &c, &a.AssetSubtype, &a.EngineHours); err != nil {
			return nil, 0, err
		}
		a.AssetClass = assetops.AssetClass(c)
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	var total int64
	err = r.db(ctx).QueryRowContext(ctx, `
		SELECT COUNT(*) FROM vehicle_ops_profiles p
		JOIN vehicles v ON v.id = p.vehicle_id AND v.tenant_id = p.tenant_id
		WHERE p.tenant_id = $1 AND p.asset_class = $2`, tenantID, string(class)).Scan(&total)
	return out, total, err
}

func (r *AssetOpsRepository) VehicleOdometer(ctx context.Context, tenantID, vehicleID string) (float64, error) {
	var odo float64
	err := r.db(ctx).QueryRowContext(ctx,
		`SELECT odometer FROM vehicles WHERE id = $1 AND tenant_id = $2`, vehicleID, tenantID).Scan(&odo)
	return odo, err
}

func (r *AssetOpsRepository) SetVehicleOdometer(ctx context.Context, tenantID, vehicleID string, odo float64) error {
	_, err := r.db(ctx).ExecContext(ctx,
		`UPDATE vehicles SET odometer = $1 WHERE id = $2 AND tenant_id = $3`, odo, vehicleID, tenantID)
	return err
}

const couplingColumns = `id, tenant_id, trailer_id, prime_mover_id, status, coupled_at, uncoupled_at,
	prime_mover_odometer_km, trailer_odometer_km, uncoupled_odometer_km, remarks`

func scanCoupling(row interface{ Scan(...any) error }) (assetops.Coupling, error) {
	var c assetops.Coupling
	var uncoupled sql.NullTime
	var primeOdo, trailerOdo, uncoupledOdo sql.NullFloat64
	if err := row.Scan(&c.ID, &c.TenantID, &c.TrailerID, &c.PrimeMoverID, &c.Status, &c.CoupledAt,
		&uncoupled, &primeOdo, &trailerOdo, &uncoupledOdo, &c.Remarks); err != nil {
		return assetops.Coupling{}, err
	}
	if uncoupled.Valid {
		c.UncoupledAt = &uncoupled.Time
	}
	if primeOdo.Valid {
		c.PrimeMoverOdometerKM = &primeOdo.Float64
	}
	if trailerOdo.Valid {
		c.TrailerOdometerKM = &trailerOdo.Float64
	}
	if uncoupledOdo.Valid {
		c.UncoupledOdometerKM = &uncoupledOdo.Float64
	}
	return c, nil
}

func (r *AssetOpsRepository) ActiveCouplingByTrailer(ctx context.Context, tenantID, trailerID string) (*assetops.Coupling, error) {
	row := r.db(ctx).QueryRowContext(ctx, `SELECT `+couplingColumns+` FROM trailer_couplings
		WHERE tenant_id = $1 AND trailer_id = $2 AND status = 'coupled'`, tenantID, trailerID)
	c, err := scanCoupling(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *AssetOpsRepository) ActiveCouplingByTractor(ctx context.Context, tenantID, tractorID string) (*assetops.Coupling, error) {
	row := r.db(ctx).QueryRowContext(ctx, `SELECT `+couplingColumns+` FROM trailer_couplings
		WHERE tenant_id = $1 AND prime_mover_id = $2 AND status = 'coupled'`, tenantID, tractorID)
	c, err := scanCoupling(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *AssetOpsRepository) InsertCoupling(ctx context.Context, c assetops.Coupling) error {
	_, err := r.db(ctx).ExecContext(ctx, `
		INSERT INTO trailer_couplings (id, tenant_id, trailer_id, prime_mover_id, status,
			coupled_at, prime_mover_odometer_km, trailer_odometer_km, remarks, created_at, updated_at)
		VALUES ($1,$2,$3,$4,'coupled',$5,$6,$7,$8,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
		c.ID, c.TenantID, c.TrailerID, c.PrimeMoverID, c.CoupledAt,
		nullFloat(c.PrimeMoverOdometerKM), nullFloat(c.TrailerOdometerKM), c.Remarks)
	if err != nil && isUniqueViolation(err) {
		return assetops.ErrAlreadyCoupled
	}
	return err
}

func (r *AssetOpsRepository) Uncouple(ctx context.Context, tenantID, couplingID string, at time.Time, uncoupledOdo, trailerOdo float64) error {
	return r.withTx(ctx, func(ctx context.Context) error {
		res, err := r.db(ctx).ExecContext(ctx, `
			UPDATE trailer_couplings
			SET status = 'uncoupled', uncoupled_at = $1, uncoupled_odometer_km = $2, updated_at = $1
			WHERE id = $3 AND tenant_id = $4 AND status = 'coupled'`,
			at, uncoupledOdo, couplingID, tenantID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return assetops.ErrNotCoupled
		}
		_, err = r.db(ctx).ExecContext(ctx, `
			UPDATE vehicles SET odometer = $1
			WHERE tenant_id = $2 AND id = (SELECT trailer_id FROM trailer_couplings WHERE id = $3)`,
			trailerOdo, tenantID, couplingID)
		return err
	})
}

func (r *AssetOpsRepository) ListCouplings(ctx context.Context, tenantID, trailerID string, limit int) ([]assetops.Coupling, error) {
	rows, err := r.db(ctx).QueryContext(ctx, `SELECT `+couplingColumns+` FROM trailer_couplings
		WHERE tenant_id = $1 AND trailer_id = $2 ORDER BY coupled_at DESC LIMIT $3`, tenantID, trailerID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]assetops.Coupling, 0)
	for rows.Next() {
		c, err := scanCoupling(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *AssetOpsRepository) ActiveSite(ctx context.Context, tenantID, machineID string) (*assetops.SiteAssignment, error) {
	var a assetops.SiteAssignment
	var facility, assignedBy sql.NullString
	err := r.db(ctx).QueryRowContext(ctx, `
		SELECT id, tenant_id, machine_id, facility_id, site_label, active_from, active_to, assigned_by, notes
		FROM equipment_site_assignments
		WHERE tenant_id = $1 AND machine_id = $2 AND active_to IS NULL
		ORDER BY active_from DESC LIMIT 1`, tenantID, machineID).
		Scan(&a.ID, &a.TenantID, &a.MachineID, &facility, &a.SiteLabel, &a.ActiveFrom, &a.ActiveTo, &assignedBy, &a.Notes)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.FacilityID = facility.String
	a.AssignedBy = assignedBy.String
	return &a, nil
}

func (r *AssetOpsRepository) AssignSite(ctx context.Context, a assetops.SiteAssignment) error {
	return r.withTx(ctx, func(ctx context.Context) error {
		if _, err := r.db(ctx).ExecContext(ctx, `
			UPDATE equipment_site_assignments SET active_to = $1
			WHERE tenant_id = $2 AND machine_id = $3 AND active_to IS NULL`,
			a.ActiveFrom, a.TenantID, a.MachineID); err != nil {
			return err
		}
		_, err := r.db(ctx).ExecContext(ctx, `
			INSERT INTO equipment_site_assignments (id, tenant_id, machine_id, facility_id, site_label,
				active_from, assigned_by, notes, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,CURRENT_TIMESTAMP)`,
			a.ID, a.TenantID, a.MachineID, nullString(a.FacilityID), a.SiteLabel,
			a.ActiveFrom, nullString(a.AssignedBy), a.Notes)
		return err
	})
}

func (r *AssetOpsRepository) OpenSession(ctx context.Context, tenantID, machineID string) (*assetops.EngineSession, error) {
	var s assetops.EngineSession
	var driver, facility sql.NullString
	err := r.db(ctx).QueryRowContext(ctx, `
		SELECT id, tenant_id, machine_id, driver_id, facility_id, engine_on_at, engine_off_at,
		       engine_hours, idle_hours, fuel_consumed_litres, source
		FROM engine_runtime_sessions
		WHERE tenant_id = $1 AND machine_id = $2 AND engine_off_at IS NULL`, tenantID, machineID).
		Scan(&s.ID, &s.TenantID, &s.MachineID, &driver, &facility, &s.EngineOnAt, &s.EngineOffAt,
			&s.EngineHours, &s.IdleHours, &s.FuelLitres, &s.Source)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.DriverID = driver.String
	s.FacilityID = facility.String
	return &s, nil
}

func (r *AssetOpsRepository) InsertSession(ctx context.Context, s assetops.EngineSession) error {
	_, err := r.db(ctx).ExecContext(ctx, `
		INSERT INTO engine_runtime_sessions (id, tenant_id, machine_id, driver_id, facility_id,
			engine_on_at, source, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
		s.ID, s.TenantID, s.MachineID, nullString(s.DriverID), nullString(s.FacilityID), s.EngineOnAt, s.Source)
	if err != nil && isUniqueViolation(err) {
		return assetops.ErrSessionOpen
	}
	return err
}

func (r *AssetOpsRepository) CloseSession(ctx context.Context, tenantID, sessionID, machineID string, at time.Time, engineHours, idleHours, fuelLitres, newMeter float64) error {
	return r.withTx(ctx, func(ctx context.Context) error {
		res, err := r.db(ctx).ExecContext(ctx, `
			UPDATE engine_runtime_sessions
			SET engine_off_at = $1, engine_hours = $2, idle_hours = $3, fuel_consumed_litres = $4, updated_at = CURRENT_TIMESTAMP
			WHERE id = $5 AND tenant_id = $6 AND engine_off_at IS NULL`,
			at, engineHours, idleHours, fuelLitres, sessionID, tenantID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return assetops.ErrNoOpenSession
		}
		// The meter only moves forward, even if a stale caller arrives late.
		_, err = r.db(ctx).ExecContext(ctx, `
			UPDATE vehicle_ops_profiles SET engine_hours = CASE WHEN $1 > engine_hours THEN $1 ELSE engine_hours END, updated_at = CURRENT_TIMESTAMP
			WHERE vehicle_id = $2 AND tenant_id = $3`, newMeter, machineID, tenantID)
		return err
	})
}

func (r *AssetOpsRepository) ListSessions(ctx context.Context, tenantID, machineID string, limit int) ([]assetops.EngineSession, error) {
	rows, err := r.db(ctx).QueryContext(ctx, `
		SELECT id, tenant_id, machine_id, driver_id, facility_id, engine_on_at, engine_off_at,
		       engine_hours, idle_hours, fuel_consumed_litres, source
		FROM engine_runtime_sessions
		WHERE tenant_id = $1 AND machine_id = $2 ORDER BY engine_on_at DESC LIMIT $3`, tenantID, machineID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]assetops.EngineSession, 0)
	for rows.Next() {
		var s assetops.EngineSession
		var driver, facility sql.NullString
		if err := rows.Scan(&s.ID, &s.TenantID, &s.MachineID, &driver, &facility, &s.EngineOnAt, &s.EngineOffAt,
			&s.EngineHours, &s.IdleHours, &s.FuelLitres, &s.Source); err != nil {
			return nil, err
		}
		s.DriverID = driver.String
		s.FacilityID = facility.String
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *AssetOpsRepository) HourPlans(ctx context.Context, tenantID, machineID string) ([]assetops.HourPlan, error) {
	rows, err := r.db(ctx).QueryContext(ctx, `
		SELECT id, plan_number, service_type, cycle_interval_hours, last_scheduled_hours,
		       next_due_hours, COALESCE(call_horizon_percent, 100)
		FROM maintenance_plans
		WHERE tenant_id = $1 AND vehicle_id = $2 AND status = 'active' AND cycle_interval_hours IS NOT NULL`,
		tenantID, machineID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]assetops.HourPlan, 0)
	for rows.Next() {
		var p assetops.HourPlan
		var last, next sql.NullFloat64
		if err := rows.Scan(&p.ID, &p.PlanNumber, &p.ServiceType, &p.CycleIntervalHours, &last, &next, &p.CallHorizonPercent); err != nil {
			return nil, err
		}
		if last.Valid {
			p.LastScheduledHours = &last.Float64
		}
		if next.Valid {
			p.NextDueHours = &next.Float64
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *AssetOpsRepository) UpdatePlanNextDue(ctx context.Context, tenantID, planID string, nextDue float64) error {
	_, err := r.db(ctx).ExecContext(ctx,
		`UPDATE maintenance_plans SET next_due_hours = $1, updated_at = CURRENT_TIMESTAMP WHERE id = $2 AND tenant_id = $3`,
		nextDue, planID, tenantID)
	return err
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullFloat(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// isUniqueViolation maps SQLite's partial unique index failures onto the
// domain conflict so handlers can answer 409 instead of 500.
func isUniqueViolation(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "UNIQUE constraint failed") ||
		strings.Contains(err.Error(), "constraint failed: UNIQUE"))
}
