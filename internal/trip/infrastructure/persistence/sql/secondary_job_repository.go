package sql

import (
	"context"
	"database/sql"

	"transport-app/internal/repository"
	"transport-app/internal/shared"
	"transport-app/internal/trip/domain"
)

// ListLegsByParent returns a parent's sub-legs ordered by sequence.
func (r *tripRepository) ListLegsByParent(ctx context.Context, parentID string, tenantID shared.TenantID) ([]domain.LegReadModel, error) {
	rows, err := r.getDBTx(ctx).QueryContext(ctx, `
		SELECT t.id, t.trip_number, t.status, t.leg_type, t.leg_sequence,
		       t.driver_id, t.vehicle_id, COALESCE(v.vehicle_number, v.registration_number, ''),
		       COALESCE(rt.source, ''), COALESCE(rt.destination, ''),
		       t.departure_time, t.arrival_time, t.completed_at
		FROM trips t
		LEFT JOIN vehicles v ON v.id = t.vehicle_id
		LEFT JOIN routes rt ON rt.id = t.route_id
		WHERE t.parent_trip_id = $1 AND t.tenant_id = $2
		ORDER BY t.leg_sequence ASC`, parentID, string(tenantID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	legs := make([]domain.LegReadModel, 0)
	for rows.Next() {
		var l domain.LegReadModel
		var driverID, vehicleID sql.NullString
		var arrival, completed sql.NullTime
		if err := rows.Scan(
			&l.ID, &l.TripNumber, &l.Status, &l.LegType, &l.LegSequence,
			&driverID, &vehicleID, &l.VehicleNumber,
			&l.RouteSource, &l.RouteDestination,
			&l.DepartureTime, &arrival, &completed,
		); err != nil {
			return nil, err
		}
		if driverID.Valid {
			l.DriverID = &driverID.String
		}
		if vehicleID.Valid {
			l.VehicleID = &vehicleID.String
		}
		if arrival.Valid {
			l.ArrivalTime = &arrival.Time
		}
		if completed.Valid {
			l.CompletedAt = &completed.Time
		}
		legs = append(legs, l)
	}
	return legs, rows.Err()
}

// MaxLegSequence returns the highest sequence used under a parent.
func (r *tripRepository) MaxLegSequence(ctx context.Context, parentID string, tenantID shared.TenantID) (int, error) {
	var maxSeq int
	err := r.getDBTx(ctx).QueryRowContext(ctx,
		`SELECT COALESCE(MAX(leg_sequence), 0) FROM trips WHERE parent_trip_id = $1 AND tenant_id = $2`,
		parentID, string(tenantID)).Scan(&maxSeq)
	return maxSeq, err
}

// LegSequenceTaken reports whether the parent already has that sequence.
func (r *tripRepository) LegSequenceTaken(ctx context.Context, parentID string, sequence int, tenantID shared.TenantID) (bool, error) {
	var n int
	err := r.getDBTx(ctx).QueryRowContext(ctx,
		`SELECT COUNT(*) FROM trips WHERE parent_trip_id = $1 AND leg_sequence = $2 AND tenant_id = $3`,
		parentID, sequence, string(tenantID)).Scan(&n)
	return n > 0, err
}

// RefreshDailyRollup recomputes every leg-type row for one tenant/date.
// Each trip contributes to exactly one leg_type bucket, so legs never inflate
// the primary job count.
func (r *tripRepository) RefreshDailyRollup(ctx context.Context, tenantID shared.TenantID, date string) error {
	if tx := repository.TxFromContext(ctx); tx != nil {
		return refreshRollup(ctx, tx, tenantID, date)
	}
	tx, err := r.dbConn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := refreshRollup(ctx, tx, tenantID, date); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func refreshRollup(ctx context.Context, q tripDBTx, tenantID shared.TenantID, date string) error {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM secondary_job_daily_rollups WHERE tenant_id = $1 AND rollup_date = $2`,
		string(tenantID), date); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `
INSERT INTO secondary_job_daily_rollups (
    tenant_id, rollup_date, leg_type, job_count, completed_count, distance_km,
    expense_minor, toll_minor, settlement_minor, margin_minor, created_at, updated_at)
SELECT $1, $2, t.leg_type,
    COUNT(*),
    CAST(COALESCE(SUM(CASE WHEN t.status = 'completed' THEN 1 ELSE 0 END), 0) AS INTEGER),
    COALESCE(SUM(CASE
        WHEN t.close_odometer IS NOT NULL AND t.start_odometer IS NOT NULL AND t.close_odometer >= t.start_odometer
        THEN t.close_odometer - t.start_odometer
        ELSE COALESCE(rt.distance, 0) END), 0),
    CAST(COALESCE(SUM((
        SELECT COALESCE(SUM(e.amount), 0) FROM driver_expenses e
        WHERE e.trip_id = t.id
          AND (COALESCE(e.status, '') IN ('approved', 'settled') OR e.approved = 1)
          AND COALESCE(e.expense_type, '') <> 'toll' AND COALESCE(e.category, '') <> 'toll'
    )), 0) * 100 AS INTEGER),
    CAST(COALESCE(SUM((
        SELECT COALESCE(SUM(e.amount), 0) FROM driver_expenses e
        WHERE e.trip_id = t.id
          AND (COALESCE(e.status, '') IN ('approved', 'settled') OR e.approved = 1)
          AND (e.expense_type = 'toll' OR e.category = 'toll')
    )), 0) * 100 AS INTEGER),
    CAST(COALESCE(SUM((
        SELECT COALESCE(SUM(ds.net_payout), 0) FROM driver_settlements ds
        WHERE ds.trip_id = t.id AND COALESCE(ds.status, '') <> 'disputed'
    )), 0) * 100 AS INTEGER),
    CAST(COALESCE(SUM(COALESCE(t.estimated_margin, 0)), 0) * 100 AS INTEGER),
    CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
FROM trips t
LEFT JOIN routes rt ON rt.id = t.route_id
WHERE t.tenant_id = $1
  AND substr(CAST(t.departure_time AS TEXT), 1, 10) = $3
GROUP BY t.leg_type
ON CONFLICT (tenant_id, rollup_date, leg_type) DO UPDATE SET
    job_count = excluded.job_count,
    completed_count = excluded.completed_count,
    distance_km = excluded.distance_km,
    expense_minor = excluded.expense_minor,
    toll_minor = excluded.toll_minor,
    settlement_minor = excluded.settlement_minor,
    margin_minor = excluded.margin_minor,
    updated_at = CURRENT_TIMESTAMP`,
		string(tenantID), date, date)
	return err
}

// ListDailyRollups returns the tenant's rollups for an inclusive date range.
func (r *tripRepository) ListDailyRollups(ctx context.Context, tenantID shared.TenantID, from, to string) ([]domain.DailyRollup, error) {
	rows, err := r.getDBTx(ctx).QueryContext(ctx, `
		SELECT tenant_id, substr(CAST(rollup_date AS TEXT), 1, 10), leg_type,
		       job_count, completed_count, distance_km,
		       expense_minor, toll_minor, settlement_minor, margin_minor
		FROM secondary_job_daily_rollups
		WHERE tenant_id = $1 AND rollup_date >= $2 AND rollup_date <= $3
		ORDER BY rollup_date DESC, leg_type ASC`, string(tenantID), from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	rollups := make([]domain.DailyRollup, 0)
	for rows.Next() {
		var d domain.DailyRollup
		if err := rows.Scan(&d.TenantID, &d.RollupDate, &d.LegType,
			&d.JobCount, &d.CompletedCount, &d.DistanceKM,
			&d.ExpenseMinor, &d.TollMinor, &d.SettlementMinor, &d.MarginMinor); err != nil {
			return nil, err
		}
		rollups = append(rollups, d)
	}
	return rollups, rows.Err()
}

// compile-time capability check.
var _ domain.SecondaryJobRepository = (*tripRepository)(nil)
