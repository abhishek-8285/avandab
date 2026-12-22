package cargolock

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	geofencedomain "transport-app/internal/geofence/domain"
)

// Repository is the SQL persistence of cargo locks, events and geofence rules.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

func (r *Repository) CreateDevice(ctx context.Context, d Device, pinHash string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO cargo_lock_devices (id, tenant_id, serial_number, lock_type, vehicle_id,
			container_ref, pin_hash, status, battery_pct, firmware_version, last_seen_at,
			created_at, updated_at)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7, $8, $9, $10, $11, $11, $11)`,
		d.ID, d.TenantID, d.SerialNumber, d.LockType, d.VehicleID, d.ContainerRef,
		pinHash, d.Status, d.BatteryPct, d.FirmwareVersion, d.CreatedAt)
	return err
}

func (r *Repository) GetDevice(ctx context.Context, tenantID, lockID string) (*Device, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+deviceColumns+`
		FROM cargo_lock_devices WHERE id = $1 AND tenant_id = $2`, lockID, tenantID)
	d, err := scanDevice(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return d, err
}

func (r *Repository) ListDevices(ctx context.Context, tenantID string, limit int) ([]Device, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+deviceColumns+`
		FROM cargo_lock_devices WHERE tenant_id = $1
		ORDER BY created_at DESC LIMIT $2`, tenantID, limit)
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

func (r *Repository) UpdateDeviceStatus(ctx context.Context, tenantID, lockID, status string, lastSeen *time.Time, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE cargo_lock_devices
		SET status = $3, last_seen_at = COALESCE($4, last_seen_at), updated_at = $5
		WHERE id = $1 AND tenant_id = $2`, lockID, tenantID, status, lastSeen, now)
	return err
}

func (r *Repository) SetDevicePIN(ctx context.Context, tenantID, lockID, pinHash string, now time.Time) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE cargo_lock_devices SET pin_hash = $3, updated_at = $4
		WHERE id = $1 AND tenant_id = $2`, lockID, tenantID, pinHash, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// InsertEvent writes one ledger row. The id is deterministic for device
// events, so ON CONFLICT DO NOTHING makes ingest idempotent; the bool reports
// whether a new row was written.
func (r *Repository) InsertEvent(ctx context.Context, e Event, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO cargo_lock_events (id, tenant_id, lock_id, vehicle_id, event_type, source,
			pin_verified, latitude, longitude, geofence_id, details, occurred_at, created_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, $7, $8, $9, NULLIF($10, ''), $11, $12, $13)
		ON CONFLICT (id) DO NOTHING`,
		e.ID, e.TenantID, e.LockID, e.VehicleID, e.EventType, e.Source,
		boolInt(e.PINVerified), e.Latitude, e.Longitude, e.GeofenceID, e.Details,
		e.OccurredAt, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func (r *Repository) ListEvents(ctx context.Context, tenantID, lockID string, limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+eventColumns+`
		FROM cargo_lock_events WHERE tenant_id = $1 AND lock_id = $2
		ORDER BY occurred_at DESC, created_at DESC LIMIT $3`, tenantID, lockID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func (r *Repository) CreateRule(ctx context.Context, rule UnlockRule, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO cargo_lock_unlock_rules (id, tenant_id, lock_id, geofence_id, action,
			require_pin, max_speed_kmh, enabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9)
		ON CONFLICT (lock_id, geofence_id) DO UPDATE SET
			action = excluded.action, require_pin = excluded.require_pin,
			max_speed_kmh = excluded.max_speed_kmh, enabled = excluded.enabled,
			updated_at = excluded.updated_at`,
		rule.ID, rule.TenantID, rule.LockID, rule.GeofenceID, rule.Action,
		boolInt(rule.RequirePIN), rule.MaxSpeedKMH, boolInt(rule.Enabled), now)
	return err
}

func (r *Repository) ListRules(ctx context.Context, tenantID, lockID string) ([]UnlockRule, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, lock_id, geofence_id, action, require_pin, max_speed_kmh,
		       enabled, created_at, updated_at
		FROM cargo_lock_unlock_rules
		WHERE tenant_id = $1 AND lock_id = $2 ORDER BY created_at`, tenantID, lockID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []UnlockRule
	for rows.Next() {
		var (
			u                UnlockRule
			pin, enabled     int
			maxSpeed         sql.NullFloat64
			created, updated sql.NullString
		)
		if err := rows.Scan(&u.ID, &u.TenantID, &u.LockID, &u.GeofenceID, &u.Action,
			&pin, &maxSpeed, &enabled, &created, &updated); err != nil {
			return nil, err
		}
		u.RequirePIN = pin == 1
		u.Enabled = enabled == 1
		if maxSpeed.Valid {
			v := maxSpeed.Float64
			u.MaxSpeedKMH = &v
		}
		if t := parseDBTime(created); t != nil {
			u.CreatedAt = *t
		}
		if t := parseDBTime(updated); t != nil {
			u.UpdatedAt = *t
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// RuleGeofences returns the active geofences referenced by enabled rules of
// one lock, keyed by geofence id, for point-in-zone evaluation.
func (r *Repository) RuleGeofences(ctx context.Context, tenantID, lockID string) (map[string]geofencedomain.Geofence, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT g.id, g.name, g.shape, g.center_lat, g.center_lng, g.radius_m, g.polygon
		FROM geofences g
		JOIN cargo_lock_unlock_rules u ON u.geofence_id = g.id
		WHERE u.tenant_id = $1 AND u.lock_id = $2 AND u.enabled = 1 AND g.is_active = 1`,
		tenantID, lockID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]geofencedomain.Geofence{}
	for rows.Next() {
		var (
			g                            geofencedomain.Geofence
			name                         string
			centerLat, centerLng, radius sql.NullFloat64
			polygon                      sql.NullString
		)
		if err := rows.Scan(&g.ID, &name, &g.Shape, &centerLat, &centerLng, &radius, &polygon); err != nil {
			return nil, err
		}
		g.Name = name
		g.CenterLat, g.CenterLng, g.RadiusM = centerLat.Float64, centerLng.Float64, radius.Float64
		if polygon.Valid && polygon.String != "" {
			pts, err := geofencedomain.PolygonFromJSON(polygon.String)
			if err != nil {
				return nil, fmt.Errorf("geofence %s: %w", g.ID, err)
			}
			g.Polygon = pts
		}
		out[g.ID] = g
	}
	return out, rows.Err()
}

// GeofenceExists reports whether the id is a tenant-owned zone (rule FK UX).
func (r *Repository) GeofenceExists(ctx context.Context, tenantID, geofenceID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM geofences
		WHERE id = $1 AND tenant_id = $2`, geofenceID, tenantID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// ── row plumbing ──────────────────────────────────────────────────────────

const deviceColumns = `id, tenant_id, serial_number, lock_type, COALESCE(vehicle_id, ''),
	container_ref, pin_hash, status, battery_pct, firmware_version, last_seen_at,
	created_at, updated_at`

const eventColumns = `id, tenant_id, lock_id, COALESCE(vehicle_id, ''), event_type, source,
	pin_verified, latitude, longitude, COALESCE(geofence_id, ''), details, occurred_at, created_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanDevice(sc rowScanner) (*Device, error) {
	var (
		d                 Device
		battery           sql.NullInt64
		lastSeen, created sql.NullString
		updated           sql.NullString
	)
	if err := sc.Scan(&d.ID, &d.TenantID, &d.SerialNumber, &d.LockType, &d.VehicleID,
		&d.ContainerRef, &d.pinHash, &d.Status, &battery, &d.FirmwareVersion,
		&lastSeen, &created, &updated); err != nil {
		return nil, err
	}
	d.HasPIN = strings.TrimSpace(d.pinHash) != ""
	if battery.Valid {
		v := int(battery.Int64)
		d.BatteryPct = &v
	}
	d.LastSeenAt = parseDBTime(lastSeen)
	if t := parseDBTime(created); t != nil {
		d.CreatedAt = *t
	}
	if t := parseDBTime(updated); t != nil {
		d.UpdatedAt = *t
	}
	return &d, nil
}

func scanEvent(sc rowScanner) (*Event, error) {
	var (
		e                 Event
		pinVerified       int
		lat, lng          sql.NullFloat64
		occurred, created sql.NullString
	)
	if err := sc.Scan(&e.ID, &e.TenantID, &e.LockID, &e.VehicleID, &e.EventType, &e.Source,
		&pinVerified, &lat, &lng, &e.GeofenceID, &e.Details, &occurred, &created); err != nil {
		return nil, err
	}
	e.PINVerified = pinVerified == 1
	if lat.Valid {
		v := lat.Float64
		e.Latitude = &v
	}
	if lng.Valid {
		v := lng.Float64
		e.Longitude = &v
	}
	if t := parseDBTime(occurred); t != nil {
		e.OccurredAt = *t
	}
	if t := parseDBTime(created); t != nil {
		e.CreatedAt = *t
	}
	return &e, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// parseDBTime accepts the RFC3339 and SQLite datetime spellings used across
// the repo's DATETIME columns.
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
