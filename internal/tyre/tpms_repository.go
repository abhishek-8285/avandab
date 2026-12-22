package tyre

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TPMSStore is the persistence seam for TPMS ingest, projection and specs.
// SQLRepository implements it; every read/write is tenant-scoped.
type TPMSStore interface {
	GetByID(ctx context.Context, tenantID, id string) (*Tyre, error)
	FindMountedTyreID(ctx context.Context, tenantID, vehicleID, axlePosition string) (string, error)
	InsertReading(ctx context.Context, r *TPMSReading) (bool, error)
	UpsertLatest(ctx context.Context, r *TPMSReading) error
	LatestBefore(ctx context.Context, tenantID, sensorID string, at time.Time) (*TPMSReading, error)
	ListLatestReadings(ctx context.Context, tenantID, vehicleID string) ([]TPMSReading, error)
	ListTyreReadings(ctx context.Context, tenantID, tyreID string, limit int) ([]TPMSReading, error)
	ListPressureSpecs(ctx context.Context, tenantID string) ([]TyrePressureSpec, error)
	GetPressureSpec(ctx context.Context, tenantID, tyreID, sensorID string) (*TyrePressureSpec, error)
	UpsertPressureSpec(ctx context.Context, s *TyrePressureSpec) error
	ListSensorTenants(ctx context.Context) ([]string, error)
}

const tpmsReadingColumns = `id, tenant_id, sensor_id, COALESCE(tyre_id, ''), COALESCE(vehicle_id, ''),
	axle_position, pressure_kpa, temp_c, battery_pct, observed_at, received_at`

const tpmsReadingColumnsPrefixed = `rd.id, rd.tenant_id, rd.sensor_id, COALESCE(rd.tyre_id, ''),
	COALESCE(rd.vehicle_id, ''), rd.axle_position, rd.pressure_kpa, rd.temp_c,
	rd.battery_pct, rd.observed_at, rd.received_at`

func scanTPMSReading(sc scannable) (TPMSReading, error) {
	var r TPMSReading
	var battery sql.NullInt64
	if err := sc.Scan(&r.ID, &r.TenantID, &r.SensorID, &r.TyreID, &r.VehicleID,
		&r.AxlePosition, &r.PressureKPA, &r.TempC, &battery, &r.ObservedAt, &r.ReceivedAt); err != nil {
		return TPMSReading{}, err
	}
	if battery.Valid {
		v := int(battery.Int64)
		r.BatteryPct = &v
	}
	return r, nil
}

func (r *SQLRepository) FindMountedTyreID(ctx context.Context, tenantID, vehicleID, axlePosition string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx, `SELECT id FROM tyres
		WHERE tenant_id = $1 AND vehicle_id = $2 AND status = 'MOUNTED'
		  AND UPPER(axle_position) = UPPER($3) LIMIT 1`,
		tenantID, vehicleID, axlePosition).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find mounted tyre: %w", err)
	}
	return id, nil
}

func (r *SQLRepository) InsertReading(ctx context.Context, rd *TPMSReading) (bool, error) {
	res, err := r.db.ExecContext(ctx, `INSERT INTO tpms_readings
		(id, tenant_id, sensor_id, tyre_id, vehicle_id, axle_position,
		 pressure_kpa, temp_c, battery_pct, observed_at, received_at)
		VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''),$6,$7,$8,$9,$10,$11)
		ON CONFLICT (tenant_id, sensor_id, observed_at) DO NOTHING`,
		rd.ID, rd.TenantID, rd.SensorID, rd.TyreID, rd.VehicleID, rd.AxlePosition,
		rd.PressureKPA, rd.TempC, rd.BatteryPct, rd.ObservedAt, rd.ReceivedAt)
	if err != nil {
		return false, fmt.Errorf("insert tpms reading: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (r *SQLRepository) UpsertLatest(ctx context.Context, rd *TPMSReading) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO tpms_latest_readings
		(tenant_id, sensor_id, reading_id, observed_at, updated_at)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (tenant_id, sensor_id) DO UPDATE SET
			reading_id = excluded.reading_id, observed_at = excluded.observed_at,
			updated_at = excluded.updated_at
		WHERE excluded.observed_at > tpms_latest_readings.observed_at`,
		rd.TenantID, rd.SensorID, rd.ID, rd.ObservedAt, rd.ReceivedAt)
	if err != nil {
		return fmt.Errorf("project tpms latest: %w", err)
	}
	return nil
}

func (r *SQLRepository) LatestBefore(ctx context.Context, tenantID, sensorID string, at time.Time) (*TPMSReading, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+tpmsReadingColumns+` FROM tpms_readings
		WHERE tenant_id = $1 AND sensor_id = $2 AND observed_at < $3
		ORDER BY observed_at DESC LIMIT 1`, tenantID, sensorID, at)
	rd, err := scanTPMSReading(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load previous tpms reading: %w", err)
	}
	return &rd, nil
}

func (r *SQLRepository) ListLatestReadings(ctx context.Context, tenantID, vehicleID string) ([]TPMSReading, error) {
	query := `SELECT ` + tpmsReadingColumnsPrefixed + `
		FROM tpms_latest_readings l
		JOIN tpms_readings rd ON rd.id = l.reading_id
		WHERE l.tenant_id = $1`
	args := []any{tenantID}
	if strings.TrimSpace(vehicleID) != "" {
		args = append(args, vehicleID)
		query += ` AND rd.vehicle_id = $2`
	}
	query += ` ORDER BY rd.observed_at DESC`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list latest tpms readings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []TPMSReading{}
	for rows.Next() {
		rd, err := scanTPMSReading(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rd)
	}
	return out, rows.Err()
}

func (r *SQLRepository) ListTyreReadings(ctx context.Context, tenantID, tyreID string, limit int) ([]TPMSReading, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+tpmsReadingColumns+` FROM tpms_readings
		WHERE tenant_id = $1 AND tyre_id = $2
		ORDER BY observed_at DESC LIMIT $3`, tenantID, tyreID, limit)
	if err != nil {
		return nil, fmt.Errorf("list tyre tpms readings: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []TPMSReading{}
	for rows.Next() {
		rd, err := scanTPMSReading(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rd)
	}
	return out, rows.Err()
}

const pressureSpecColumns = `tyre_id, tenant_id, COALESCE(sensor_id, ''),
	recommended_kpa, min_kpa, max_temp_c, offline_after_seconds, created_at, updated_at`

func scanPressureSpec(sc scannable) (TyrePressureSpec, error) {
	var s TyrePressureSpec
	var minKPA sql.NullFloat64
	if err := sc.Scan(&s.TyreID, &s.TenantID, &s.SensorID, &s.RecommendedKPA,
		&minKPA, &s.MaxTempC, &s.OfflineAfterSeconds, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return TyrePressureSpec{}, err
	}
	if minKPA.Valid {
		v := minKPA.Float64
		s.MinKPA = &v
	}
	return s, nil
}

func (r *SQLRepository) GetPressureSpec(ctx context.Context, tenantID, tyreID, sensorID string) (*TyrePressureSpec, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+pressureSpecColumns+` FROM tyre_pressure_specs
		WHERE tenant_id = $1 AND (tyre_id = NULLIF($2,'') OR
			(NULLIF($3,'') IS NOT NULL AND sensor_id = $3))
		ORDER BY CASE WHEN tyre_id = NULLIF($2,'') THEN 0 ELSE 1 END
		LIMIT 1`, tenantID, tyreID, sensorID)
	spec, err := scanPressureSpec(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load pressure spec: %w", err)
	}
	return &spec, nil
}

func (r *SQLRepository) UpsertPressureSpec(ctx context.Context, s *TyrePressureSpec) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO tyre_pressure_specs
		(tyre_id, tenant_id, sensor_id, recommended_kpa, min_kpa, max_temp_c,
		 offline_after_seconds, created_at, updated_at)
		VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8,$8)
		ON CONFLICT (tyre_id) DO UPDATE SET
			sensor_id = excluded.sensor_id, recommended_kpa = excluded.recommended_kpa,
			min_kpa = excluded.min_kpa, max_temp_c = excluded.max_temp_c,
			offline_after_seconds = excluded.offline_after_seconds,
			updated_at = excluded.updated_at`,
		s.TyreID, s.TenantID, s.SensorID, s.RecommendedKPA, s.MinKPA, s.MaxTempC,
		s.OfflineAfterSeconds, s.UpdatedAt)
	if err != nil {
		return fmt.Errorf("upsert pressure spec: %w", err)
	}
	return nil
}

func (r *SQLRepository) ListPressureSpecs(ctx context.Context, tenantID string) ([]TyrePressureSpec, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+pressureSpecColumns+` FROM tyre_pressure_specs
		WHERE tenant_id = $1 ORDER BY tyre_id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list pressure specs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []TyrePressureSpec{}
	for rows.Next() {
		spec, err := scanPressureSpec(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, rows.Err()
}

// ListSensorTenants is the global sweep input for the offline worker; it is
// deliberately not request-scoped (the worker runs with global scope).
func (r *SQLRepository) ListSensorTenants(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT tenant_id FROM tpms_latest_readings ORDER BY tenant_id`)
	if err != nil {
		return nil, fmt.Errorf("list tpms tenants: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
