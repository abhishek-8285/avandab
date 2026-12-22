package lowfuel

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository is the tenant-scoped SQL layer for the low-fuel latch and ledger.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// DBTime is the UTC literal SQLite DATETIME columns compare lexicographically
// and Postgres accepts for TIMESTAMPTZ.
func DBTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

// Vehicle returns the tank capacity and sensor-fitted flag, or ErrNotFound
// when the vehicle does not belong to the tenant.
func (r *Repository) Vehicle(ctx context.Context, tenantID, vehicleID string) (capacity float64, sensorFitted bool, err error) {
	var fitted int
	err = r.db.QueryRowContext(ctx, `SELECT COALESCE(tank_capacity_litres,0), COALESCE(fuel_sensor_fitted,0)
		FROM vehicles WHERE id = $1 AND tenant_id = $2`, vehicleID, tenantID).Scan(&capacity, &fitted)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, ErrNotFound
	}
	if err != nil {
		return 0, false, fmt.Errorf("load vehicle: %w", err)
	}
	return capacity, fitted == 1, nil
}

// LevelUnit reads the tenant's configured fuel level unit (percent default).
func (r *Repository) LevelUnit(ctx context.Context, tenantID string) string {
	var v string
	if err := r.db.QueryRowContext(ctx, `SELECT value FROM company_config
		WHERE tenant_id = $1 AND key = 'fuel.level_unit'`, tenantID).Scan(&v); err != nil {
		return UnitPercent
	}
	if strings.EqualFold(strings.TrimSpace(v), UnitLitres) {
		return UnitLitres
	}
	return UnitPercent
}

// RuleConfig loads rule_low_fuel and applies the most specific active
// override: entity-scoped beats tenant-wide beats global.
func (r *Repository) RuleConfig(ctx context.Context, tenantID, vehicleID string) (RuleConfig, error) {
	cfg := RuleConfig{ThresholdPct: 20, RearmPct: 25, DebounceSamples: 3, CooldownSeconds: 1800, StormWindowSeconds: 300}

	var threshold, rearm sql.NullFloat64
	var debounce, cooldown, storm sql.NullInt64
	err := r.db.QueryRowContext(ctx, `SELECT threshold, rearm_threshold, debounce_samples,
			cooldown_seconds, storm_window_seconds
		FROM alert_rules WHERE id = 'rule_low_fuel' AND is_active = 1`).
		Scan(&threshold, &rearm, &debounce, &cooldown, &storm)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return cfg, fmt.Errorf("load low fuel rule: %w", err)
	}
	apply := func(th, re sql.NullFloat64, deb, cool sql.NullInt64) {
		if th.Valid {
			cfg.ThresholdPct = th.Float64
		}
		if re.Valid {
			cfg.RearmPct = re.Float64
		}
		if deb.Valid && deb.Int64 > 0 {
			cfg.DebounceSamples = int(deb.Int64)
		}
		if cool.Valid && cool.Int64 > 0 {
			cfg.CooldownSeconds = int(cool.Int64)
		}
	}
	apply(threshold, rearm, debounce, cooldown)
	if storm.Valid {
		cfg.StormWindowSeconds = int(storm.Int64)
	}

	var oThreshold, oRearm sql.NullFloat64
	var oDebounce, oCooldown sql.NullInt64
	err = r.db.QueryRowContext(ctx, `SELECT threshold, rearm_threshold, debounce_samples, cooldown_seconds
		FROM rule_overrides
		WHERE rule_id = 'rule_low_fuel' AND is_active = 1
		  AND (tenant_id = $1 OR tenant_id IS NULL)
		  AND (entity_id = $2 OR entity_id IS NULL)
		ORDER BY CASE WHEN entity_id = $2 THEN 0 ELSE 1 END,
		         CASE WHEN tenant_id = $1 THEN 0 ELSE 1 END
		LIMIT 1`, tenantID, vehicleID).
		Scan(&oThreshold, &oRearm, &oDebounce, &oCooldown)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return cfg, fmt.Errorf("load low fuel override: %w", err)
	}
	apply(oThreshold, oRearm, oDebounce, oCooldown)
	if cfg.RearmPct < cfg.ThresholdPct {
		cfg.RearmPct = cfg.ThresholdPct
	}
	if cfg.DebounceSamples < 1 {
		cfg.DebounceSamples = 1
	}
	return cfg, nil
}

const stateColumns = `vehicle_id, tenant_id, state, smoothed_level_pct, last_level_pct,
	last_level_raw, level_unit, consecutive_below, consecutive_above, below_since,
	active_alert_id, last_evaluated_at, updated_at`

func scanState(row interface{ Scan(...any) error }) (*State, error) {
	var st State
	var smoothed, lastPct, lastRaw sql.NullFloat64
	var unit, alertID sql.NullString
	var belowSince sql.NullTime
	err := row.Scan(&st.VehicleID, &st.TenantID, &st.State, &smoothed, &lastPct, &lastRaw,
		&unit, &st.ConsecutiveBelow, &st.ConsecutiveAbove, &belowSince, &alertID,
		&st.LastEvaluatedAt, &st.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if smoothed.Valid {
		st.SmoothedLevelPct = &smoothed.Float64
	}
	if lastPct.Valid {
		st.LastLevelPct = &lastPct.Float64
	}
	if lastRaw.Valid {
		st.LastLevelRaw = &lastRaw.Float64
	}
	if unit.Valid {
		st.LevelUnit = unit.String
	}
	if belowSince.Valid {
		t := belowSince.Time.UTC()
		st.BelowSince = &t
	}
	if alertID.Valid {
		st.ActiveAlertID = alertID.String
	}
	return &st, nil
}

// GetState returns the latch row or ErrNotFound.
func (r *Repository) GetState(ctx context.Context, tenantID, vehicleID string) (*State, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+stateColumns+` FROM low_fuel_alert_states
		WHERE vehicle_id = $1 AND tenant_id = $2`, vehicleID, tenantID)
	st, err := scanState(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load low fuel state: %w", err)
	}
	return st, nil
}

// ListStates returns the tenant's latch rows, warnings first.
func (r *Repository) ListStates(ctx context.Context, tenantID string, limit int) ([]State, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+stateColumns+` FROM low_fuel_alert_states
		WHERE tenant_id = $1
		ORDER BY CASE state WHEN 'warning' THEN 0 ELSE 1 END, updated_at DESC
		LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("list low fuel states: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []State{}
	for rows.Next() {
		st, err := scanState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *st)
	}
	return out, rows.Err()
}

// UpsertState writes the latch row.
func (r *Repository) UpsertState(ctx context.Context, st *State) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO low_fuel_alert_states
		(vehicle_id, tenant_id, state, smoothed_level_pct, last_level_pct, last_level_raw,
		 level_unit, consecutive_below, consecutive_above, below_since, active_alert_id,
		 last_evaluated_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (vehicle_id) DO UPDATE SET
			tenant_id = excluded.tenant_id, state = excluded.state,
			smoothed_level_pct = excluded.smoothed_level_pct,
			last_level_pct = excluded.last_level_pct,
			last_level_raw = excluded.last_level_raw,
			level_unit = excluded.level_unit,
			consecutive_below = excluded.consecutive_below,
			consecutive_above = excluded.consecutive_above,
			below_since = excluded.below_since,
			active_alert_id = excluded.active_alert_id,
			last_evaluated_at = excluded.last_evaluated_at,
			updated_at = excluded.updated_at`,
		st.VehicleID, st.TenantID, st.State, st.SmoothedLevelPct, st.LastLevelPct,
		st.LastLevelRaw, nullableStr(st.LevelUnit), st.ConsecutiveBelow, st.ConsecutiveAbove,
		st.BelowSince, nullableStr(st.ActiveAlertID), DBTime(st.LastEvaluatedAt), DBTime(st.UpdatedAt))
	if err != nil {
		return fmt.Errorf("upsert low fuel state: %w", err)
	}
	return nil
}

func nullableStr(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

const eventColumns = `id, tenant_id, vehicle_id, alert_id, driver_id, trip_id, event_type,
	fuel_level_pct, smoothed_level_pct, threshold_pct, rearm_pct, tank_capacity_litres,
	estimated_litres, source, latitude, longitude, details, occurred_at, created_at`

func scanEvent(row interface{ Scan(...any) error }) (Event, error) {
	var ev Event
	var alertID, driverID, tripID, source sql.NullString
	var fuelPct, smoothed, rearm, capacity, litres, lat, lng sql.NullFloat64
	var created sql.NullTime
	err := row.Scan(&ev.ID, &ev.TenantID, &ev.VehicleID, &alertID, &driverID, &tripID,
		&ev.EventType, &fuelPct, &smoothed, &ev.ThresholdPct, &rearm, &capacity,
		&litres, &source, &lat, &lng, &ev.Details, &ev.OccurredAt, &created)
	if err != nil {
		return Event{}, err
	}
	ev.AlertID = alertID.String
	ev.DriverID = driverID.String
	ev.TripID = tripID.String
	ev.Source = source.String
	ev.FuelLevelPct = floatPtr(fuelPct)
	ev.SmoothedLevelPct = floatPtr(smoothed)
	ev.RearmPct = floatPtr(rearm)
	ev.TankCapacityLitres = floatPtr(capacity)
	ev.EstimatedLitres = floatPtr(litres)
	ev.Latitude = floatPtr(lat)
	ev.Longitude = floatPtr(lng)
	if created.Valid {
		ev.CreatedAt = created.Time.UTC()
	}
	return ev, nil
}

func floatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

// InsertEvent appends one ledger row.
func (r *Repository) InsertEvent(ctx context.Context, ev *Event) error {
	source := ev.Source
	if source == "" {
		source = SourceTelemetry
	}
	details := ev.Details
	if details == "" {
		details = "{}"
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO low_fuel_alert_events
		(id, tenant_id, vehicle_id, alert_id, driver_id, trip_id, event_type,
		 fuel_level_pct, smoothed_level_pct, threshold_pct, rearm_pct,
		 tank_capacity_litres, estimated_litres, source, latitude, longitude,
		 details, occurred_at, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$18)`,
		ev.ID, ev.TenantID, ev.VehicleID, nullableStr(ev.AlertID), nullableStr(ev.DriverID),
		nullableStr(ev.TripID), ev.EventType, ev.FuelLevelPct, ev.SmoothedLevelPct,
		ev.ThresholdPct, ev.RearmPct, ev.TankCapacityLitres, ev.EstimatedLitres,
		source, ev.Latitude, ev.Longitude, details, DBTime(ev.OccurredAt))
	if err != nil {
		return fmt.Errorf("insert low fuel event: %w", err)
	}
	return nil
}

// ListEvents returns the tenant's ledger, optionally for one vehicle.
func (r *Repository) ListEvents(ctx context.Context, tenantID, vehicleID string, limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT ` + eventColumns + ` FROM low_fuel_alert_events WHERE tenant_id = $1`
	args := []any{tenantID}
	if vehicleID != "" {
		query += ` AND vehicle_id = $2`
		args = append(args, vehicleID)
	}
	query += fmt.Sprintf(` ORDER BY occurred_at DESC, created_at DESC LIMIT $%d`, len(args)+1)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list low fuel events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Event{}
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// RecentFault reports whether a sensor fault was already logged since.
func (r *Repository) RecentFault(ctx context.Context, tenantID, vehicleID string, since time.Time) bool {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM low_fuel_alert_events
		WHERE tenant_id = $1 AND vehicle_id = $2 AND event_type = 'sensor_fault'
		  AND occurred_at >= $3`, tenantID, vehicleID, DBTime(since)).Scan(&n)
	return err == nil && n > 0
}

// FindOpenAlert returns the open canonical alert id for a dedup key.
func (r *Repository) FindOpenAlert(ctx context.Context, tenantID, dedupKey string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx, `SELECT id FROM alerts
		WHERE tenant_id = $1 AND dedup_key = $2
		  AND status IN ('open','acknowledged','escalated')
		ORDER BY created_at DESC LIMIT 1`, tenantID, dedupKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find open low fuel alert: %w", err)
	}
	return id, nil
}

// ResolveAlert closes one alert. Returns false when it was already handled.
func (r *Repository) ResolveAlert(ctx context.Context, tenantID, alertID string, at time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE alerts
		SET status = 'resolved', ack_status = 'resolved', resolved_at = $3, updated_at = $3
		WHERE id = $1 AND tenant_id = $2 AND status IN ('open','acknowledged','escalated')`,
		alertID, tenantID, DBTime(at))
	if err != nil {
		return false, fmt.Errorf("resolve low fuel alert: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ResolveOpenByDedup closes any open alert for the key (used when the latch
// lost its alert id, e.g. after a restart).
func (r *Repository) ResolveOpenByDedup(ctx context.Context, tenantID, dedupKey string, at time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE alerts
		SET status = 'resolved', ack_status = 'resolved', resolved_at = $3, updated_at = $3
		WHERE tenant_id = $1 AND dedup_key = $2 AND status IN ('open','acknowledged','escalated')`,
		tenantID, dedupKey, DBTime(at))
	if err != nil {
		return 0, fmt.Errorf("resolve low fuel alert by dedup: %w", err)
	}
	return res.RowsAffected()
}

// StaleWarningStates returns warning latches not evaluated since cutoff. An
// empty tenantID sweeps every tenant (background job path).
func (r *Repository) StaleWarningStates(ctx context.Context, tenantID string, cutoff time.Time, limit int) ([]State, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	query := `SELECT ` + stateColumns + ` FROM low_fuel_alert_states
		WHERE state = 'warning' AND last_evaluated_at < $1`
	args := []any{DBTime(cutoff)}
	if tenantID != "" {
		query += ` AND tenant_id = $2`
		args = append(args, tenantID)
	}
	query += fmt.Sprintf(` ORDER BY last_evaluated_at LIMIT $%d`, len(args)+1)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list stale low fuel states: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []State{}
	for rows.Next() {
		st, err := scanState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *st)
	}
	return out, rows.Err()
}
