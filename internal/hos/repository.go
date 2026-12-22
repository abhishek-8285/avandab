package hos

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"transport-app/internal/repository"
)

// Repository persists duty records and violations. Every statement carries
// tenant_id in its predicate: another tenant's row is indistinguishable from a
// missing one, so handlers can answer 404 without leaking existence.
type Repository struct {
	db *sql.DB
}

// NewRepository builds the HOS store over an opened database.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

func dbTimestamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

const dutyCols = `id, tenant_id, driver_id, status, source, started_at,
	COALESCE(location,''), COALESCE(note,''), COALESCE(created_by,''), created_at`

func scanDuty(sc interface{ Scan(...any) error }) (*DutyRecord, error) {
	var d DutyRecord
	var status, source string
	if err := sc.Scan(&d.ID, &d.TenantID, &d.DriverID, &status, &source, &d.StartedAt,
		&d.Location, &d.Note, &d.CreatedBy, &d.CreatedAt); err != nil {
		return nil, err
	}
	d.Status = DutyStatus(status)
	d.Source = Source(source)
	return &d, nil
}

// InsertDutyRecord appends one status interval, joining the ambient
// transaction when the context carries one.
func (r *Repository) InsertDutyRecord(ctx context.Context, rec DutyRecord) error {
	_, err := repository.ExecTx(ctx, r.db, `INSERT INTO driver_duty_records
			(id, tenant_id, driver_id, status, source, started_at, location, note, created_by, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		rec.ID, rec.TenantID, rec.DriverID, string(rec.Status), string(rec.Source),
		dbTimestamp(rec.StartedAt), rec.Location, rec.Note, rec.CreatedBy, dbTimestamp(rec.CreatedAt))
	return err
}

// LatestDutyRecord returns the current interval for a driver in a tenant.
func (r *Repository) LatestDutyRecord(ctx context.Context, tenantID, driverID string) (*DutyRecord, error) {
	row := repository.QueryRowTx(ctx, r.db,
		`SELECT `+dutyCols+` FROM driver_duty_records
		 WHERE tenant_id = $1 AND driver_id = $2
		 ORDER BY started_at DESC LIMIT 1`, tenantID, driverID)
	rec, err := scanDuty(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return rec, err
}

// DutyRecordsSince returns every driver's records after a cutoff, grouped by
// driver and ordered oldest first.
func (r *Repository) DutyRecordsSince(ctx context.Context, tenantID string, since time.Time) (map[string][]DutyRecord, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+dutyCols+` FROM driver_duty_records
		WHERE tenant_id = $1 AND started_at >= $2
		ORDER BY driver_id, started_at`, tenantID, dbTimestamp(since))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]DutyRecord{}
	for rows.Next() {
		d, err := scanDuty(rows)
		if err != nil {
			return nil, err
		}
		out[d.DriverID] = append(out[d.DriverID], *d)
	}
	return out, rows.Err()
}

// LatestDutyRecords returns the current interval for every driver in a tenant.
func (r *Repository) LatestDutyRecords(ctx context.Context, tenantID string) (map[string]DutyRecord, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+dutyCols+` FROM driver_duty_records d
		WHERE tenant_id = $1
		  AND NOT EXISTS (SELECT 1 FROM driver_duty_records n
		                  WHERE n.tenant_id = d.tenant_id AND n.driver_id = d.driver_id
		                    AND n.started_at > d.started_at)
		ORDER BY driver_id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]DutyRecord{}
	for rows.Next() {
		d, err := scanDuty(rows)
		if err != nil {
			return nil, err
		}
		out[d.DriverID] = *d
	}
	return out, rows.Err()
}

// ListDrivers returns the tenant's active driver master rows.
func (r *Repository) ListDrivers(ctx context.Context, tenantID string) ([]DriverSummary, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, driver_id, first_name || ' ' || last_name, status
		 FROM drivers WHERE tenant_id = $1 AND deactivated_at IS NULL
		 ORDER BY driver_id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DriverSummary
	for rows.Next() {
		var d DriverSummary
		if err := rows.Scan(&d.ID, &d.Code, &d.Name, &d.Status); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DriverExists checks tenant ownership before any duty write.
func (r *Repository) DriverExists(ctx context.Context, tenantID, driverID string) (bool, error) {
	var one int
	err := repository.QueryRowTx(ctx, r.db,
		`SELECT 1 FROM drivers WHERE tenant_id = $1 AND id = $2`, tenantID, driverID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// InsertViolation persists a violation unless the same tenant/dedupe key
// already exists. Reports whether a row was actually created.
func (r *Repository) InsertViolation(ctx context.Context, v Violation) (bool, error) {
	res, err := repository.ExecTx(ctx, r.db, `INSERT INTO hos_violations
			(id, tenant_id, driver_id, rule, severity, detail, window_start, window_end,
			 detected_at, status, dedupe_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (tenant_id, dedupe_key) DO NOTHING`,
		v.ID, v.TenantID, v.DriverID, v.Rule, v.Severity, v.Detail,
		dbTimestamp(v.WindowStart), dbTimestamp(v.WindowEnd), dbTimestamp(v.DetectedAt),
		v.Status, v.DedupeKey)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ListViolations returns recent violations, optionally filtered by status.
func (r *Repository) ListViolations(ctx context.Context, tenantID, status string, limit int) ([]Violation, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, tenant_id, driver_id, rule, severity, detail, window_start, window_end,
		         detected_at, status, dedupe_key
	      FROM hos_violations WHERE tenant_id = $1`
	args := []any{tenantID}
	if status != "" {
		q += ` AND status = $2`
		args = append(args, status)
	}
	q += ` ORDER BY detected_at DESC LIMIT $` + strconv.Itoa(len(args)+1)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Violation
	for rows.Next() {
		var v Violation
		if err := rows.Scan(&v.ID, &v.TenantID, &v.DriverID, &v.Rule, &v.Severity, &v.Detail,
			&v.WindowStart, &v.WindowEnd, &v.DetectedAt, &v.Status, &v.DedupeKey); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// RecentDriverActivity returns each driver/vehicle's latest telemetry frame.
// The latest frame (not a max over the window) is what decides movement:
// a max would keep a vehicle "moving" for hours after it stopped.
func (r *Repository) RecentDriverActivity(ctx context.Context, tenantID string, since time.Time) ([]DriverActivity, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT t.driver_id, s.vehicle_id, s.timestamp, COALESCE(s.speed, 0),
		       CASE WHEN t.status = 'in_transit' THEN 1 ELSE 0 END
		FROM telemetry_snapshots s
		JOIN trips t ON s.trip_id = t.id
		WHERE t.tenant_id = $1 AND s.timestamp > $2
		  AND t.driver_id IS NOT NULL AND t.driver_id != ''
		  AND NOT EXISTS (SELECT 1 FROM telemetry_snapshots n
		                  WHERE n.vehicle_id = s.vehicle_id AND n.timestamp > s.timestamp)`,
		tenantID, dbTimestamp(since))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DriverActivity
	for rows.Next() {
		var a DriverActivity
		var tripActive int
		if err := rows.Scan(&a.DriverID, &a.VehicleID, &a.LastSeen, &a.MaxSpeed, &tripActive); err != nil {
			return nil, err
		}
		a.TripActive = tripActive == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

// ListTenantIDs returns active tenants for the derivation fan-out.
func (r *Repository) ListTenantIDs(ctx context.Context) ([]string, error) {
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
