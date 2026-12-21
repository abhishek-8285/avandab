package simtracking

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SQLRepository is the data access layer for 00216. All methods are tenant
// scoped; a row from another tenant is indistinguishable from a missing one.
type SQLRepository struct {
	db *sql.DB
}

// NewSQLRepository builds the repository.
func NewSQLRepository(db *sql.DB) *SQLRepository { return &SQLRepository{db: db} }

const deviceColumns = `id, tenant_id, kind, imei, msisdn, iccid, carrier,
	driver_id, vehicle_id, status, activated_at, last_seen_at, created_at, updated_at`

// BindOption is one select-list entry (vehicle/driver binding).
type BindOption struct {
	ID    string
	Label string
}

// VehicleOptions lists bindable vehicles for the tenant.
func (r *SQLRepository) VehicleOptions(ctx context.Context, tenantID string) ([]BindOption, error) {
	return r.options(ctx, `SELECT id, COALESCE(NULLIF(vehicle_number, ''), registration_number, id)
		FROM vehicles WHERE tenant_id = $1 ORDER BY 2 LIMIT 500`, tenantID)
}

// DriverOptions lists bindable drivers for the tenant.
func (r *SQLRepository) DriverOptions(ctx context.Context, tenantID string) ([]BindOption, error) {
	return r.options(ctx, `SELECT id, TRIM(COALESCE(first_name, '') || ' ' || COALESCE(last_name, ''))
		FROM drivers WHERE tenant_id = $1 ORDER BY 2 LIMIT 500`, tenantID)
}

func (r *SQLRepository) options(ctx context.Context, query, tenantID string) ([]BindOption, error) {
	rows, err := r.db.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []BindOption
	for rows.Next() {
		var o BindOption
		if err := rows.Scan(&o.ID, &o.Label); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// CountLatestByTenant counts vehicles with a SIM fallback position.
func (r *SQLRepository) CountLatestByTenant(ctx context.Context, tenantID string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM vehicle_sim_latest_positions WHERE tenant_id = $1`, tenantID).Scan(&n)
	return n, err
}

// InsertDevice persists a new registry row. Unique violations (imei global,
// tenant+msisdn) surface as ErrConflict.
func (r *SQLRepository) InsertDevice(ctx context.Context, d *Device) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO sim_tracking_devices
			(id, tenant_id, kind, imei, msisdn, iccid, carrier, driver_id,
			 vehicle_id, status, activated_at, last_seen_at, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		d.ID, d.TenantID, d.Kind, d.IMEI, d.MSISDN, d.ICCID, d.Carrier,
		d.DriverID, d.VehicleID, d.Status, d.ActivatedAt, d.LastSeenAt,
		d.CreatedAt, d.UpdatedAt)
	if err != nil && isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// UpdateDevice replaces the mutable registry fields of a tenant-owned row.
func (r *SQLRepository) UpdateDevice(ctx context.Context, d *Device) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE sim_tracking_devices SET
			kind = $1, imei = $2, msisdn = $3, iccid = $4, carrier = $5,
			driver_id = $6, vehicle_id = $7, status = $8,
			activated_at = $9, updated_at = $10
		WHERE id = $11 AND tenant_id = $12`,
		d.Kind, d.IMEI, d.MSISDN, d.ICCID, d.Carrier, d.DriverID, d.VehicleID,
		d.Status, d.ActivatedAt, d.UpdatedAt, d.ID, d.TenantID)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	}
	return requireAffected(res)
}

// DeleteDevice removes a registry row (positions cascade).
func (r *SQLRepository) DeleteDevice(ctx context.Context, tenantID, id string) error {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM sim_tracking_devices WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	if err != nil {
		return err
	}
	return requireAffected(res)
}

// GetDevice returns one tenant-owned device or ErrNotFound.
func (r *SQLRepository) GetDevice(ctx context.Context, tenantID, id string) (*Device, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM sim_tracking_devices WHERE id = $1 AND tenant_id = $2`,
		id, tenantID)
	return scanDevice(row)
}

// ListDevices returns the tenant registry, newest first.
func (r *SQLRepository) ListDevices(ctx context.Context, tenantID string) ([]Device, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+deviceColumns+` FROM sim_tracking_devices WHERE tenant_id = $1 ORDER BY created_at DESC, id`,
		tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// FindDeviceByIdentifier resolves a device by id/msisdn/imei/iccid inside the
// tenant. Empty identifiers are ignored by the query.
func (r *SQLRepository) FindDeviceByIdentifier(ctx context.Context, tenantID string, in IngestInput) (*Device, error) {
	deviceID := strings.TrimSpace(in.DeviceID)
	msisdn := strings.TrimSpace(in.MSISDN)
	imei := strings.TrimSpace(in.IMEI)
	iccid := strings.TrimSpace(in.ICCID)
	if deviceID == "" && msisdn == "" && imei == "" && iccid == "" {
		return nil, ErrInvalidInput
	}
	// The tenant predicate is ANDed over the identifier group: an OR across
	// everything would let a matching MSISDN in another tenant resolve.
	row := r.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM sim_tracking_devices
		 WHERE tenant_id = $1
		   AND (($2 <> '' AND id = $2)
		     OR ($3 <> '' AND msisdn = $3)
		     OR ($4 <> '' AND imei = $4)
		     OR ($5 <> '' AND iccid = $5))
		 LIMIT 1`,
		tenantID, deviceID, msisdn, imei, iccid)
	return scanDevice(row)
}

// InsertPosition stores one fix, idempotent on (device_id, provider_msg_id).
// The bool reports whether a row was actually inserted.
func (r *SQLRepository) InsertPosition(ctx context.Context, p *Position) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO sim_positions
			(id, tenant_id, device_id, vehicle_id, driver_id, source, latitude,
			 longitude, accuracy_m, mcc, mnc, lac, cell_id, signal_dbm,
			 provider_msg_id, observed_at, received_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		ON CONFLICT DO NOTHING`,
		p.ID, p.TenantID, p.DeviceID, p.VehicleID, p.DriverID, p.Source,
		p.Latitude, p.Longitude, p.AccuracyM, p.MCC, p.MNC, p.LAC, p.CellID,
		p.SignalDBM, p.ProviderMsgID, p.ObservedAt, p.ReceivedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// TouchDeviceSeen advances last_seen_at (never backwards).
func (r *SQLRepository) TouchDeviceSeen(ctx context.Context, tenantID, id string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE sim_tracking_devices SET last_seen_at = $1, updated_at = $2
		WHERE id = $3 AND tenant_id = $4
		  AND (last_seen_at IS NULL OR last_seen_at < $1)`,
		at, time.Now().UTC(), id, tenantID)
	return err
}

// UpsertLatest stores the newest fix per vehicle. Older fixes are ignored by
// the conflict predicate. The bool reports whether the latest row changed.
func (r *SQLRepository) UpsertLatest(ctx context.Context, p *Position) (bool, error) {
	if p.VehicleID == nil || *p.VehicleID == "" {
		return false, nil
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO vehicle_sim_latest_positions
			(vehicle_id, tenant_id, device_id, source, latitude, longitude,
			 accuracy_m, mcc, mnc, lac, cell_id, signal_dbm, observed_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
		ON CONFLICT (vehicle_id) DO UPDATE SET
			tenant_id = excluded.tenant_id,
			device_id = excluded.device_id,
			source = excluded.source,
			latitude = excluded.latitude,
			longitude = excluded.longitude,
			accuracy_m = excluded.accuracy_m,
			mcc = excluded.mcc,
			mnc = excluded.mnc,
			lac = excluded.lac,
			cell_id = excluded.cell_id,
			signal_dbm = excluded.signal_dbm,
			observed_at = excluded.observed_at,
			updated_at = excluded.updated_at
		WHERE excluded.observed_at >= vehicle_sim_latest_positions.observed_at`,
		*p.VehicleID, p.TenantID, p.DeviceID, p.Source, p.Latitude, p.Longitude,
		p.AccuracyM, p.MCC, p.MNC, p.LAC, p.CellID, p.SignalDBM, p.ObservedAt,
		time.Now().UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// LatestForMap returns the latest SIM fix per vehicle, but only for vehicles
// whose GPS fix is stale (or absent). The GPS timestamp is compared in Go:
// SQLite stores DATETIME as driver-formatted text and a SQL comparison would
// silently mis-order mixed formats.
func (r *SQLRepository) LatestForMap(ctx context.Context, q MapQuery) ([]MapPosition, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT l.vehicle_id,
		       COALESCE(v.vehicle_number, v.registration_number, ''),
		       COALESCE(l.device_id, ''),
		       l.source, l.latitude, l.longitude,
		       COALESCE(l.accuracy_m, 0), l.observed_at, vlp.device_time
		FROM vehicle_sim_latest_positions l
		JOIN vehicles v ON v.id = l.vehicle_id AND v.tenant_id = $1
		LEFT JOIN vehicle_latest_position vlp ON vlp.vehicle_id = l.vehicle_id
		WHERE l.tenant_id = $1
		ORDER BY l.observed_at DESC`, q.TenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	gpsStale := q.GPSStaleAfter
	if gpsStale <= 0 {
		gpsStale = DefaultGPSStaleAfter
	}
	simStale := q.SIMStaleAfter
	if simStale <= 0 {
		simStale = DefaultSIMStaleAfter
	}
	now := q.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var out []MapPosition
	for rows.Next() {
		var m MapPosition
		var gpsAt sql.NullTime
		if err := rows.Scan(&m.VehicleID, &m.VehicleNumber, &m.DeviceID, &m.Source,
			&m.Latitude, &m.Longitude, &m.AccuracyM, &m.ObservedAt, &gpsAt); err != nil {
			return nil, err
		}
		// Fresh GPS wins: only surface the SIM fallback when the GNSS fix is
		// missing or older than the stale window.
		if gpsAt.Valid && now.Sub(gpsAt.Time.UTC()) <= gpsStale {
			continue
		}
		m.LowAccuracy = IsLowAccuracy(m.Source)
		m.AgeSeconds = int64(now.Sub(m.ObservedAt.UTC()).Seconds())
		if m.AgeSeconds < 0 {
			m.AgeSeconds = 0
		}
		m.Stale = now.Sub(m.ObservedAt.UTC()) > simStale
		out = append(out, m)
	}
	return out, rows.Err()
}

// Stale returns the vehicles whose latest SIM fix is older than the window.
func (r *SQLRepository) Stale(ctx context.Context, tenantID string, now time.Time, staleAfter time.Duration) ([]MapPosition, error) {
	if staleAfter <= 0 {
		staleAfter = DefaultSIMStaleAfter
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := now.Add(-staleAfter)
	rows, err := r.db.QueryContext(ctx, `
		SELECT l.vehicle_id,
		       COALESCE(v.vehicle_number, v.registration_number, ''),
		       COALESCE(l.device_id, ''),
		       l.source, l.latitude, l.longitude,
		       COALESCE(l.accuracy_m, 0), l.observed_at
		FROM vehicle_sim_latest_positions l
		JOIN vehicles v ON v.id = l.vehicle_id AND v.tenant_id = $1
		WHERE l.tenant_id = $1 AND l.observed_at < $2
		ORDER BY l.observed_at ASC`, tenantID, cutoff)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []MapPosition
	for rows.Next() {
		var m MapPosition
		if err := rows.Scan(&m.VehicleID, &m.VehicleNumber, &m.DeviceID, &m.Source,
			&m.Latitude, &m.Longitude, &m.AccuracyM, &m.ObservedAt); err != nil {
			return nil, err
		}
		m.LowAccuracy = IsLowAccuracy(m.Source)
		m.AgeSeconds = int64(now.Sub(m.ObservedAt.UTC()).Seconds())
		if m.AgeSeconds < 0 {
			m.AgeSeconds = 0
		}
		m.Stale = true
		out = append(out, m)
	}
	return out, rows.Err()
}

// ICCIDExists reports whether another device already carries this SIM serial.
// 00233 indexes (tenant_id, iccid), so same-tenant races lose at the database
// (InsertDevice maps the violation to ErrConflict). This check stays global:
// a physical SIM serial should not appear in another tenant either, which the
// tenant-scoped index cannot enforce.
func (r *SQLRepository) ICCIDExists(ctx context.Context, iccid, excludeID string) (bool, error) {
	if strings.TrimSpace(iccid) == "" {
		return false, nil
	}
	return r.rowExists(ctx,
		`SELECT 1 FROM sim_tracking_devices WHERE iccid = $1 AND id != $2 LIMIT 1`, iccid, excludeID)
}

// EnsureBinding verifies a vehicle/driver belongs to the tenant before a
// device is bound to it. Empty ids are a no-op.
func (r *SQLRepository) EnsureBinding(ctx context.Context, tenantID, vehicleID, driverID string) error {
	if vehicleID != "" {
		ok, err := r.rowExists(ctx, `SELECT 1 FROM vehicles WHERE id = $1 AND tenant_id = $2`, vehicleID, tenantID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: vehicle", ErrNotFound)
		}
	}
	if driverID != "" {
		ok, err := r.rowExists(ctx, `SELECT 1 FROM drivers WHERE id = $1 AND tenant_id = $2`, driverID, tenantID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: driver", ErrNotFound)
		}
	}
	return nil
}

func (r *SQLRepository) rowExists(ctx context.Context, query string, args ...any) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// scanner is satisfied by *sql.Row and *sql.Rows.
type scanner interface{ Scan(dest ...any) error }

func scanDevice(s scanner) (*Device, error) {
	var d Device
	var imei, msisdn, iccid, driverID, vehicleID sql.NullString
	var activatedAt, lastSeenAt sql.NullTime
	err := s.Scan(&d.ID, &d.TenantID, &d.Kind, &imei, &msisdn, &iccid, &d.Carrier,
		&driverID, &vehicleID, &d.Status, &activatedAt, &lastSeenAt, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.IMEI = nullStringPtr(imei)
	d.MSISDN = nullStringPtr(msisdn)
	d.ICCID = nullStringPtr(iccid)
	d.DriverID = nullStringPtr(driverID)
	d.VehicleID = nullStringPtr(vehicleID)
	if activatedAt.Valid {
		t := activatedAt.Time.UTC()
		d.ActivatedAt = &t
	}
	if lastSeenAt.Valid {
		t := lastSeenAt.Time.UTC()
		d.LastSeenAt = &t
	}
	return &d, nil
}

func nullStringPtr(ns sql.NullString) *string {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	s := ns.String
	return &s
}

func requireAffected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// isUniqueViolation normalizes SQLite and Postgres unique errors.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "unique failed")
}
