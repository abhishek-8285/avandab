package sql

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/maintenance/domain"
)

// Risk-signal gathering and persistence for the heuristic predictive model.
// Every query is tenant-scoped (vehicle ownership is checked first); DTC and
// schedule rows are reached through the vehicle, never globally.

// GatherRiskSignals collects one vehicle's model inputs. It returns (nil, nil)
// when the vehicle is not owned by the tenant (handlers map that to 404).
func (r *MaintenanceRepository) GatherRiskSignals(ctx context.Context, tenantID, vehicleID string, now time.Time) (*domain.RiskSignals, error) {
	if tenantID == "" || vehicleID == "" {
		return nil, nil
	}
	var owned int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM vehicles WHERE id = $1 AND tenant_id = $2`, vehicleID, tenantID).Scan(&owned); err != nil {
		return nil, err
	}
	if owned == 0 {
		return nil, nil
	}

	sig := &domain.RiskSignals{}
	window30 := now.AddDate(0, 0, -30)
	window90 := now.AddDate(0, 0, -90)

	// 1. DTCs in the last 30 days (resolved or not: the fault happened).
	rows, err := r.db.QueryContext(ctx, `
		SELECT dtc_code, severity, occurred_at FROM dtc_events
		WHERE vehicle_id = $1 AND occurred_at >= $2
		ORDER BY occurred_at DESC LIMIT 200`, vehicleID, window30)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var code, severity string
		var at time.Time
		if err := rows.Scan(&code, &severity, &at); err != nil {
			continue
		}
		sig.DTCs = append(sig.DTCs, domain.DTCSignal{
			Code:     code,
			Severity: severity,
			AgeDays:  math.Max(0, now.Sub(at.UTC()).Hours()/24),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. Last service: maintenance record first, then a done job card.
	latestOdo, _ := r.GetLatestOdometer(ctx, vehicleID)
	var performedAt sql.NullTime
	var serviceOdo sql.NullFloat64
	err = r.db.QueryRowContext(ctx, `
		SELECT performed_at, odometer_km FROM maintenance_records
		WHERE vehicle_id = $1 ORDER BY performed_at DESC LIMIT 1`, vehicleID).Scan(&performedAt, &serviceOdo)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if !performedAt.Valid {
		var closedAt sql.NullTime
		err = r.db.QueryRowContext(ctx, `
			SELECT closed_at FROM work_orders
			WHERE vehicle_id = $1 AND status = 'done' AND closed_at IS NOT NULL
			ORDER BY closed_at DESC LIMIT 1`, vehicleID).Scan(&closedAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		performedAt = closedAt
	}
	if performedAt.Valid {
		sig.HasServiceHistory = true
		sig.DaysSinceService = math.Max(0, now.Sub(performedAt.Time.UTC()).Hours()/24)
		if serviceOdo.Valid && latestOdo > serviceOdo.Float64 {
			sig.KMSinceService = latestOdo - serviceOdo.Float64
		}
	}

	// 3. Overdue plans (same thresholds as the PM worker) + due flag.
	schedules, err := r.ListActiveSchedulesForTenant(ctx, vehicleID, tenantID)
	if err != nil {
		return nil, err
	}
	for _, s := range schedules {
		if scheduleOverdue(s, latestOdo, now) {
			sig.OverdueSchedules++
		}
	}
	var due sql.NullString
	if err := r.db.QueryRowContext(ctx,
		`SELECT maintenance_due FROM vehicles WHERE id = $1`, vehicleID).Scan(&due); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	sig.MaintenanceDue = due.Valid && due.String != ""

	// 4. Harsh-driving safety events, 30 days.
	if err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM driver_behaviour_events
		WHERE vehicle_id = $1 AND occurred_at >= $2
		  AND event_type IN ('speeding','harsh_braking','harsh_accel')`,
		vehicleID, window30).Scan(&sig.HarshEvents30d); err != nil {
		return nil, err
	}

	// 5. Idle ratio over ignition-on snapshots (needs a minimum sample).
	var totalSamples, idleSamples sql.NullInt64
	if err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*), SUM(CASE WHEN speed IS NULL OR speed <= 5 THEN 1 ELSE 0 END)
		FROM telemetry_snapshots
		WHERE vehicle_id = $1 AND timestamp >= $2 AND ignition = 1`,
		vehicleID, window30).Scan(&totalSamples, &idleSamples); err != nil {
		return nil, err
	}
	if totalSamples.Int64 >= 10 {
		sig.HasIdleData = true
		sig.IdleRatio = float64(idleSamples.Int64) / float64(totalSamples.Int64)
	}

	// 6. Tyre CPKM: this vehicle versus the tenant fleet average.
	var vehCost, vehKM, fleetCost, fleetKM sql.NullFloat64
	if err := r.db.QueryRowContext(ctx, `
		SELECT SUM(purchase_cost + total_retread_cost - scrap_recovery_amount), SUM(total_km_run)
		FROM tyres WHERE tenant_id = $1 AND vehicle_id = $2`, tenantID, vehicleID).Scan(&vehCost, &vehKM); err != nil {
		return nil, err
	}
	if vehKM.Float64 > 0 {
		sig.VehicleCPKM = vehCost.Float64 / vehKM.Float64 * 1000
	}
	if err := r.db.QueryRowContext(ctx, `
		SELECT SUM(purchase_cost + total_retread_cost - scrap_recovery_amount), SUM(total_km_run)
		FROM tyres WHERE tenant_id = $1`, tenantID).Scan(&fleetCost, &fleetKM); err != nil {
		return nil, err
	}
	if fleetKM.Float64 > 0 {
		sig.FleetCPKM = fleetCost.Float64 / fleetKM.Float64 * 1000
	}

	// 7. Fuel-efficiency trend: completed trips with both odometer ends.
	tripRows, err := r.db.QueryContext(ctx, `
		SELECT close_odometer, start_odometer, fuel_consumed_liters, completed_at, updated_at
		FROM trips
		WHERE vehicle_id = $1 AND tenant_id = $2
		  AND close_odometer IS NOT NULL AND start_odometer IS NOT NULL
		  AND close_odometer > start_odometer AND fuel_consumed_liters > 0
		  AND updated_at >= $3`, vehicleID, tenantID, window90)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tripRows.Close() }()
	var recentKM, recentL, priorKM, priorL float64
	for tripRows.Next() {
		var closeOdo, startOdo, litres float64
		var completedAt sql.NullTime
		var updatedAt time.Time
		if err := tripRows.Scan(&closeOdo, &startOdo, &litres, &completedAt, &updatedAt); err != nil {
			continue
		}
		ts := updatedAt
		if completedAt.Valid {
			ts = completedAt.Time
		}
		km := closeOdo - startOdo
		if now.Sub(ts.UTC()) <= 30*24*time.Hour {
			recentKM += km
			recentL += litres
		} else {
			priorKM += km
			priorL += litres
		}
	}
	if err := tripRows.Err(); err != nil {
		return nil, err
	}
	if recentL > 0 && priorL > 0 {
		sig.HasFuelData = true
		sig.RecentKMPL = recentKM / recentL
		sig.PriorKMPL = priorKM / priorL
	}

	// 8. Breakdown history, 90 days.
	if err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM ops_alerts
		WHERE tenant_id = $1 AND entity_id = $2 AND alert_type = 'vehicle_breakdown'
		  AND created_at >= $3`, tenantID, vehicleID, window90).Scan(&sig.Breakdowns90d); err != nil {
		return nil, err
	}

	return sig, nil
}

// scheduleOverdue mirrors the PM worker's due test for one schedule.
func scheduleOverdue(s domain.Schedule, latestOdo float64, now time.Time) bool {
	if s.DueKM != nil && latestOdo >= *s.DueKM {
		return true
	}
	if s.IntervalKM != nil && *s.IntervalKM > 0 {
		lastKM := 0.0
		if s.LastDoneKM != nil {
			lastKM = *s.LastDoneKM
		}
		if latestOdo >= lastKM+*s.IntervalKM {
			return true
		}
	}
	if s.DueAt != nil && !now.Before(*s.DueAt) {
		return true
	}
	if s.IntervalDays != nil && *s.IntervalDays > 0 {
		lastAt := s.CreatedAt
		if s.LastDoneAt != nil {
			lastAt = *s.LastDoneAt
		}
		if now.After(lastAt.Add(time.Duration(*s.IntervalDays) * 24 * time.Hour)) {
			return true
		}
	}
	return false
}

// UpsertRiskScore stores one vehicle's latest score (one row per vehicle).
func (r *MaintenanceRepository) UpsertRiskScore(ctx context.Context, s domain.RiskScore) error {
	if s.TenantID == "" || s.VehicleID == "" {
		return errors.New("maintenance: risk score needs tenant and vehicle")
	}
	if s.ID == "" {
		s.ID = uuid.NewString()
	}
	factors, err := json.Marshal(s.Factors)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO vehicle_risk_scores (id, tenant_id, vehicle_id, score, band, factors, recommended_action, computed_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (tenant_id, vehicle_id) DO UPDATE SET
			score = excluded.score, band = excluded.band, factors = excluded.factors,
			recommended_action = excluded.recommended_action, computed_at = excluded.computed_at`,
		s.ID, s.TenantID, s.VehicleID, s.Score, s.Band, string(factors), s.RecommendedAction, s.ComputedAt.UTC())
	return err
}

const riskScoreColumns = `id, tenant_id, vehicle_id, score, band, factors, recommended_action, computed_at`

func scanRiskScore(row interface{ Scan(...any) error }) (*domain.RiskScore, error) {
	var s domain.RiskScore
	var factors string
	if err := row.Scan(&s.ID, &s.TenantID, &s.VehicleID, &s.Score, &s.Band, &factors, &s.RecommendedAction, &s.ComputedAt); err != nil {
		return nil, err
	}
	if factors != "" {
		if err := json.Unmarshal([]byte(factors), &s.Factors); err != nil {
			s.Factors = nil
		}
	}
	return &s, nil
}

// ListRiskScores returns the tenant's scores, worst first, optionally one band.
func (r *MaintenanceRepository) ListRiskScores(ctx context.Context, tenantID, band string, limit int) ([]domain.RiskScore, error) {
	if tenantID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT ` + riskScoreColumns + ` FROM vehicle_risk_scores WHERE tenant_id = $1`
	args := []any{tenantID}
	if band != "" {
		query += ` AND band = $2`
		args = append(args, band)
	}
	query += ` ORDER BY score DESC, computed_at DESC LIMIT ` + strconv.Itoa(limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.RiskScore
	for rows.Next() {
		s, err := scanRiskScore(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// GetRiskScore returns one vehicle's score for the tenant (nil when absent).
func (r *MaintenanceRepository) GetRiskScore(ctx context.Context, tenantID, vehicleID string) (*domain.RiskScore, error) {
	if tenantID == "" || vehicleID == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx,
		`SELECT `+riskScoreColumns+` FROM vehicle_risk_scores WHERE tenant_id = $1 AND vehicle_id = $2`, tenantID, vehicleID)
	s, err := scanRiskScore(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return s, nil
}

// RiskVehicleRef identifies one vehicle for the global recompute sweep.
type RiskVehicleRef struct {
	ID       string
	TenantID string
}

// ListRiskVehicles returns every vehicle (id + owning tenant) for the
// leader-elected global sweep. Explicitly cross-tenant by design: the sweep
// attributes each row from the DB, never from a request.
func (r *MaintenanceRepository) ListRiskVehicles(ctx context.Context) ([]RiskVehicleRef, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, tenant_id FROM vehicles ORDER BY tenant_id, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []RiskVehicleRef
	for rows.Next() {
		var v RiskVehicleRef
		if err := rows.Scan(&v.ID, &v.TenantID); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// EnsurePredictiveDraftWorkOrder creates at most one open predictive card per
// vehicle. The card is a draft in the operational sense: status 'open',
// unassigned, no vendor and no cost approval - a human decides the spend.
func (r *MaintenanceRepository) EnsurePredictiveDraftWorkOrder(ctx context.Context, tenantID, vehicleID, title, description string, dueAt time.Time) (bool, error) {
	if tenantID == "" || vehicleID == "" || title == "" {
		return false, nil
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO work_orders (id, tenant_id, vehicle_id, title, description, assignee, vendor, status, due_at)
		SELECT $1, $2, $3, $4, $5, '', '', 'open', $6
		WHERE NOT EXISTS (
			SELECT 1 FROM work_orders
			WHERE tenant_id = $2 AND vehicle_id = $3
			  AND status NOT IN ('done','cancelled')
			  AND title LIKE 'Predictive risk%')`,
		uuid.NewString(), tenantID, vehicleID, title, description, dueAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
