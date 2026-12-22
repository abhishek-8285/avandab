package gear

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository is the persistence seam for the gear-usage slice. Every method
// is tenant-scoped: tenant_id is always part of the predicate, never an
// afterthought filter in Go.
type Repository interface {
	VehicleInTenant(ctx context.Context, tenantID, vehicleID string) (bool, error)
	DriverInTenant(ctx context.Context, tenantID, driverID string) (bool, error)
	DriverIdentity(ctx context.Context, tenantID, driverID string) (code, name, tier string, err error)

	GetVehicleProfile(ctx context.Context, tenantID, vehicleID string) (*VehicleProfile, error)
	UpsertVehicleProfile(ctx context.Context, p *VehicleProfile) error
	ListVehicleProfiles(ctx context.Context, tenantID string, limit int) ([]VehicleProfile, error)
	ProfilesForVehicles(ctx context.Context, tenantID string, vehicleIDs []string) (map[string]*VehicleProfile, error)

	InsertShiftWithFlags(ctx context.Context, e *ShiftEvent, flags []*Flag) (bool, error)
	ListRecentShifts(ctx context.Context, tenantID, vehicleID string, since time.Time, limit int) ([]ShiftEvent, error)
	ListShiftsForDriverDay(ctx context.Context, tenantID, driverID string, start, end time.Time) ([]ShiftEvent, error)

	GetFlag(ctx context.Context, tenantID, flagID string) (*Flag, error)
	ListFlags(ctx context.Context, tenantID string, f FlagFilter) ([]FlagView, int, error)
	UpdateFlagStatus(ctx context.Context, f *Flag) error

	UpsertDailyUsage(ctx context.Context, u *DailyUsage) error
	ListDailyUsage(ctx context.Context, tenantID, driverID, fromDate, toDate string, limit, offset int) ([]DailyUsage, error)
	DriverSummaries(ctx context.Context, tenantID, fromDate, toDate string, limit int) ([]DriverGearSummary, error)

	TripStats(ctx context.Context, tenantID string, tripIDs []string) (int, float64, error)
}

// SQLRepository implements Repository over database/sql. Queries use $N
// placeholders, accepted by both modernc SQLite and pgx (same style as the
// videotelematics repository).
type SQLRepository struct {
	db *sql.DB
}

func NewSQLRepository(db *sql.DB) *SQLRepository { return &SQLRepository{db: db} }

// dbTimestamp normalizes a time for text-stored SQLite DATETIME columns and
// for Postgres timestamptz parameters (which parse the same literal). UTC
// everywhere keeps lexicographic comparison correct.
func dbTimestamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func (r *SQLRepository) VehicleInTenant(ctx context.Context, tenantID, vehicleID string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx,
		`SELECT 1 FROM vehicles WHERE id = $1 AND tenant_id = $2`, vehicleID, tenantID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (r *SQLRepository) DriverInTenant(ctx context.Context, tenantID, driverID string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx,
		`SELECT 1 FROM drivers WHERE id = $1 AND tenant_id = $2`, driverID, tenantID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (r *SQLRepository) DriverIdentity(ctx context.Context, tenantID, driverID string) (string, string, string, error) {
	var code, name, tier sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT driver_id, first_name || ' ' || last_name, tier
		FROM drivers WHERE id = $1 AND tenant_id = $2`, driverID, tenantID).Scan(&code, &name, &tier)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrNotFound
	}
	if err != nil {
		return "", "", "", err
	}
	return code.String, name.String, tier.String, nil
}

func (r *SQLRepository) GetVehicleProfile(ctx context.Context, tenantID, vehicleID string) (*VehicleProfile, error) {
	row := r.db.QueryRowContext(ctx, `SELECT
			p.vehicle_id, p.tenant_id, COALESCE(v.vehicle_number, ''),
			p.gear_count, p.top_gear, p.optimal_rpm_min, p.optimal_rpm_max,
			p.over_rev_rpm, p.created_at, p.updated_at
		FROM vehicle_gear_profiles p
		JOIN vehicles v ON v.id = p.vehicle_id AND v.tenant_id = p.tenant_id
		WHERE p.tenant_id = $1 AND p.vehicle_id = $2`, tenantID, vehicleID)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (r *SQLRepository) UpsertVehicleProfile(ctx context.Context, p *VehicleProfile) error {
	now := dbTimestamp(time.Now())
	res, err := r.db.ExecContext(ctx, `INSERT INTO vehicle_gear_profiles
			(vehicle_id, tenant_id, gear_count, top_gear, optimal_rpm_min, optimal_rpm_max, over_rev_rpm, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		ON CONFLICT (vehicle_id) DO UPDATE SET
			gear_count = EXCLUDED.gear_count,
			top_gear = EXCLUDED.top_gear,
			optimal_rpm_min = EXCLUDED.optimal_rpm_min,
			optimal_rpm_max = EXCLUDED.optimal_rpm_max,
			over_rev_rpm = EXCLUDED.over_rev_rpm,
			updated_at = EXCLUDED.updated_at
		WHERE vehicle_gear_profiles.tenant_id = EXCLUDED.tenant_id`,
		p.VehicleID, p.TenantID, p.GearCount, nullInt(p.TopGear),
		nullFloat(p.OptimalRPMMin), nullFloat(p.OptimalRPMMax), nullFloat(p.OverRevRPM), now)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		// The ON CONFLICT ... WHERE tenant guard rejected a foreign-tenant
		// vehicle: report it exactly like a missing row.
		return ErrNotFound
	}
	return nil
}

func (r *SQLRepository) ListVehicleProfiles(ctx context.Context, tenantID string, limit int) ([]VehicleProfile, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT
			p.vehicle_id, p.tenant_id, COALESCE(v.vehicle_number, ''),
			p.gear_count, p.top_gear, p.optimal_rpm_min, p.optimal_rpm_max,
			p.over_rev_rpm, p.created_at, p.updated_at
		FROM vehicle_gear_profiles p
		JOIN vehicles v ON v.id = p.vehicle_id AND v.tenant_id = p.tenant_id
		WHERE p.tenant_id = $1
		ORDER BY v.vehicle_number
		LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VehicleProfile
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r *SQLRepository) ProfilesForVehicles(ctx context.Context, tenantID string, vehicleIDs []string) (map[string]*VehicleProfile, error) {
	out := map[string]*VehicleProfile{}
	ids := uniqueNonEmpty(vehicleIDs)
	if len(ids) == 0 {
		return out, nil
	}
	query := `SELECT
			p.vehicle_id, p.tenant_id, COALESCE(v.vehicle_number, ''),
			p.gear_count, p.top_gear, p.optimal_rpm_min, p.optimal_rpm_max,
			p.over_rev_rpm, p.created_at, p.updated_at
		FROM vehicle_gear_profiles p
		JOIN vehicles v ON v.id = p.vehicle_id AND v.tenant_id = p.tenant_id
		WHERE p.tenant_id = $1 AND p.vehicle_id IN (` + placeholders(2, len(ids)) + `)`
	args := make([]any, 0, len(ids)+1)
	args = append(args, tenantID)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out[p.VehicleID] = p
	}
	return out, rows.Err()
}

// InsertShiftWithFlags persists one shift and its detector flags in a single
// transaction. A provider-msg replay inserts nothing (shift + flags both
// skipped), so a retry after a partial failure cannot leave a shift without
// its flags.
func (r *SQLRepository) InsertShiftWithFlags(ctx context.Context, e *ShiftEvent, flags []*Flag) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var providerMsgID any
	if e.ProviderMsgID != "" {
		providerMsgID = e.ProviderMsgID
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO gear_shift_events
			(id, tenant_id, vehicle_id, driver_id, trip_id, from_gear, to_gear, rpm, speed_kmh,
			 engine_load_pct, source, provider_msg_id, occurred_at, received_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT DO NOTHING`,
		e.ID, e.TenantID, e.VehicleID, nullString(e.DriverID), nullString(e.TripID),
		e.FromGear, e.ToGear, nullFloat(e.RPM), nullFloat(e.SpeedKMH), nullFloat(e.EngineLoadPct),
		string(e.Source), providerMsgID, dbTimestamp(e.OccurredAt), dbTimestamp(e.ReceivedAt))
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return false, nil
	}
	for _, f := range flags {
		if err := insertFlag(ctx, tx, f); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (r *SQLRepository) ListRecentShifts(ctx context.Context, tenantID, vehicleID string, since time.Time, limit int) ([]ShiftEvent, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := r.db.QueryContext(ctx, `SELECT
			id, tenant_id, vehicle_id, driver_id, trip_id, from_gear, to_gear,
			rpm, speed_kmh, engine_load_pct, source, provider_msg_id, occurred_at, received_at
		FROM gear_shift_events
		WHERE tenant_id = $1 AND vehicle_id = $2 AND occurred_at >= $3
		ORDER BY occurred_at DESC
		LIMIT $4`, tenantID, vehicleID, dbTimestamp(since), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ShiftEvent
	for rows.Next() {
		e, err := scanShift(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Callers reason chronologically; the query is DESC for the LIMIT.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (r *SQLRepository) ListShiftsForDriverDay(ctx context.Context, tenantID, driverID string, start, end time.Time) ([]ShiftEvent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT
			id, tenant_id, vehicle_id, driver_id, trip_id, from_gear, to_gear,
			rpm, speed_kmh, engine_load_pct, source, provider_msg_id, occurred_at, received_at
		FROM gear_shift_events
		WHERE tenant_id = $1 AND driver_id = $2 AND occurred_at >= $3 AND occurred_at < $4
		ORDER BY occurred_at`, tenantID, driverID, dbTimestamp(start), dbTimestamp(end))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ShiftEvent
	for rows.Next() {
		e, err := scanShift(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

func insertFlag(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, f *Flag) error {
	_, err := exec.ExecContext(ctx, `INSERT INTO gear_inefficiency_flags
			(id, tenant_id, vehicle_id, driver_id, trip_id, flag_type, severity,
			 predicted_gear, actual_gear, confidence, coaching_status, coached_by, coached_at, notes, detected_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		f.ID, f.TenantID, f.VehicleID, nullString(f.DriverID), nullString(f.TripID),
		string(f.Type), string(f.Severity), nullInt(f.PredictedGear), nullInt(f.ActualGear),
		f.Confidence, string(f.Status), nullString(f.CoachedBy), nullTime(f.CoachedAt),
		f.Notes, dbTimestamp(f.DetectedAt))
	return err
}

func (r *SQLRepository) GetFlag(ctx context.Context, tenantID, flagID string) (*Flag, error) {
	row := r.db.QueryRowContext(ctx, `SELECT
			id, tenant_id, vehicle_id, driver_id, trip_id, flag_type, severity,
			predicted_gear, actual_gear, confidence, coaching_status, coached_by, coached_at, notes, detected_at
		FROM gear_inefficiency_flags
		WHERE tenant_id = $1 AND id = $2`, tenantID, flagID)
	f, err := scanFlag(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

func (r *SQLRepository) ListFlags(ctx context.Context, tenantID string, filter FlagFilter) ([]FlagView, int, error) {
	where := []string{"f.tenant_id = $1"}
	args := []any{tenantID}
	add := func(clause string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(clause, len(args)))
	}
	if filter.Status != "" {
		add("f.coaching_status = $%d", filter.Status)
	}
	if filter.DriverID != "" {
		add("f.driver_id = $%d", filter.DriverID)
	}
	if filter.VehicleID != "" {
		add("f.vehicle_id = $%d", filter.VehicleID)
	}
	if filter.FromDate != "" {
		add("date(f.detected_at) >= $%d", filter.FromDate)
	}
	if filter.ToDate != "" {
		add("date(f.detected_at) <= $%d", filter.ToDate)
	}
	if filter.FromTime != nil {
		add("f.detected_at >= $%d", dbTimestamp(*filter.FromTime))
	}
	if filter.ToTime != nil {
		add("f.detected_at < $%d", dbTimestamp(*filter.ToTime))
	}
	whereSQL := strings.Join(where, " AND ")

	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM gear_inefficiency_flags f WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	args = append(args, limit, offset)
	query := `SELECT
			f.id, f.tenant_id, f.vehicle_id, COALESCE(v.vehicle_number, ''),
			f.driver_id, COALESCE(d.driver_id, ''), COALESCE(d.first_name || ' ' || d.last_name, ''),
			COALESCE(d.tier, ''), d.score,
			f.trip_id, f.flag_type, f.severity, f.predicted_gear, f.actual_gear,
			f.confidence, f.coaching_status, f.coached_by, f.coached_at, f.notes, f.detected_at
		FROM gear_inefficiency_flags f
		LEFT JOIN vehicles v ON v.id = f.vehicle_id AND v.tenant_id = f.tenant_id
		LEFT JOIN drivers d ON d.id = f.driver_id AND d.tenant_id = f.tenant_id
		WHERE ` + whereSQL + `
		ORDER BY f.detected_at DESC
		LIMIT $` + fmt.Sprint(len(args)-1) + ` OFFSET $` + fmt.Sprint(len(args))
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	var out []FlagView
	for rows.Next() {
		var (
			v           FlagView
			vehicleNo   string
			driverID    sql.NullString
			driverCode  sql.NullString
			driverName  sql.NullString
			driverTier  sql.NullString
			driverScore sql.NullFloat64
			tripID      sql.NullString
			flagType    string
			severity    string
			predicted   sql.NullInt64
			actual      sql.NullInt64
			status      string
			coachedBy   sql.NullString
			coachedAt   sql.NullTime
			notes       string
			detectedAt  time.Time
		)
		if err := rows.Scan(&v.ID, &v.TenantID, &v.VehicleID, &vehicleNo,
			&driverID, &driverCode, &driverName, &driverTier, &driverScore,
			&tripID, &flagType, &severity, &predicted, &actual, &v.Confidence,
			&status, &coachedBy, &coachedAt, &notes, &detectedAt); err != nil {
			return nil, 0, err
		}
		v.VehicleNumber = vehicleNo
		v.DriverID = driverID.String
		v.DriverCode = driverCode.String
		v.DriverName = driverName.String
		v.DriverTier = driverTier.String
		if driverScore.Valid {
			score := driverScore.Float64
			v.DriverScore = &score
		}
		v.TripID = tripID.String
		v.Type = FlagType(flagType)
		v.Severity = Severity(severity)
		if predicted.Valid {
			val := int(predicted.Int64)
			v.PredictedGear = &val
		}
		if actual.Valid {
			val := int(actual.Int64)
			v.ActualGear = &val
		}
		v.Status = CoachingStatus(status)
		v.CoachedBy = coachedBy.String
		if coachedAt.Valid {
			at := coachedAt.Time
			v.CoachedAt = &at
		}
		v.Notes = notes
		v.DetectedAt = detectedAt
		v.Escalated = v.Status == StatusAcknowledged && strings.Contains(v.Notes, "[escalated]")
		out = append(out, v)
	}
	return out, total, rows.Err()
}

func (r *SQLRepository) UpdateFlagStatus(ctx context.Context, f *Flag) error {
	res, err := r.db.ExecContext(ctx, `UPDATE gear_inefficiency_flags
		SET coaching_status = $3, severity = $4, notes = $5, coached_by = $6, coached_at = $7
		WHERE id = $1 AND tenant_id = $2`,
		f.ID, f.TenantID, string(f.Status), string(f.Severity), f.Notes,
		nullString(f.CoachedBy), nullTime(f.CoachedAt))
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *SQLRepository) UpsertDailyUsage(ctx context.Context, u *DailyUsage) error {
	now := dbTimestamp(time.Now())
	_, err := r.db.ExecContext(ctx, `INSERT INTO driver_gear_usage_daily
			(id, tenant_id, driver_id, usage_date, trips_count, distance_km, shift_count,
			 upshift_count, downshift_count, gear_hunting_count, over_rev_seconds,
			 idle_in_gear_seconds, optimal_band_pct, inefficiency_score, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		ON CONFLICT (tenant_id, driver_id, usage_date) DO UPDATE SET
			trips_count = EXCLUDED.trips_count,
			distance_km = EXCLUDED.distance_km,
			shift_count = EXCLUDED.shift_count,
			upshift_count = EXCLUDED.upshift_count,
			downshift_count = EXCLUDED.downshift_count,
			gear_hunting_count = EXCLUDED.gear_hunting_count,
			over_rev_seconds = EXCLUDED.over_rev_seconds,
			idle_in_gear_seconds = EXCLUDED.idle_in_gear_seconds,
			optimal_band_pct = EXCLUDED.optimal_band_pct,
			inefficiency_score = EXCLUDED.inefficiency_score,
			updated_at = EXCLUDED.updated_at`,
		u.ID, u.TenantID, u.DriverID, u.UsageDate, u.TripsCount, u.DistanceKM,
		u.ShiftCount, u.UpshiftCount, u.DownshiftCount, u.GearHuntingCount,
		u.OverRevSeconds, u.IdleInGearSeconds, nullFloat(u.OptimalBandPct),
		u.InefficiencyScore, now)
	return err
}

func (r *SQLRepository) ListDailyUsage(ctx context.Context, tenantID, driverID, fromDate, toDate string, limit, offset int) ([]DailyUsage, error) {
	where := []string{"tenant_id = $1"}
	args := []any{tenantID}
	add := func(clause string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(clause, len(args)))
	}
	if driverID != "" {
		add("driver_id = $%d", driverID)
	}
	if fromDate != "" {
		add("usage_date >= $%d", fromDate)
	}
	if toDate != "" {
		add("usage_date <= $%d", toDate)
	}
	if limit <= 0 || limit > 366 {
		limit = 31
	}
	if offset < 0 {
		offset = 0
	}
	args = append(args, limit, offset)
	query := `SELECT id, tenant_id, driver_id, usage_date, trips_count, distance_km,
			shift_count, upshift_count, downshift_count, gear_hunting_count,
			over_rev_seconds, idle_in_gear_seconds, optimal_band_pct, inefficiency_score
		FROM driver_gear_usage_daily
		WHERE ` + strings.Join(where, " AND ") + `
		ORDER BY usage_date DESC
		LIMIT $` + fmt.Sprint(len(args)-1) + ` OFFSET $` + fmt.Sprint(len(args))
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DailyUsage
	for rows.Next() {
		var (
			u         DailyUsage
			usageDate string
			optimal   sql.NullFloat64
		)
		if err := rows.Scan(&u.ID, &u.TenantID, &u.DriverID, &usageDate, &u.TripsCount,
			&u.DistanceKM, &u.ShiftCount, &u.UpshiftCount, &u.DownshiftCount,
			&u.GearHuntingCount, &u.OverRevSeconds, &u.IdleInGearSeconds, &optimal,
			&u.InefficiencyScore); err != nil {
			return nil, err
		}
		u.UsageDate = dateOnly(usageDate)
		if optimal.Valid {
			v := optimal.Float64
			u.OptimalBandPct = &v
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (r *SQLRepository) DriverSummaries(ctx context.Context, tenantID, fromDate, toDate string, limit int) ([]DriverGearSummary, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx, `SELECT
			u.driver_id, COALESCE(d.driver_id, ''), COALESCE(d.first_name || ' ' || d.last_name, ''),
			COALESCE(d.tier, ''), COUNT(*),
			COALESCE(SUM(u.shift_count), 0), COALESCE(SUM(u.upshift_count), 0),
			COALESCE(SUM(u.downshift_count), 0), COALESCE(SUM(u.gear_hunting_count), 0),
			COALESCE(SUM(u.over_rev_seconds), 0), COALESCE(SUM(u.idle_in_gear_seconds), 0),
			COALESCE(AVG(u.optimal_band_pct), 0), COALESCE(AVG(u.inefficiency_score), 0)
		FROM driver_gear_usage_daily u
		JOIN drivers d ON d.id = u.driver_id AND d.tenant_id = u.tenant_id
		WHERE u.tenant_id = $1 AND u.usage_date >= $2 AND u.usage_date <= $3
		GROUP BY u.driver_id, d.driver_id, d.first_name, d.last_name, d.tier
		ORDER BY COALESCE(AVG(u.inefficiency_score), 0) DESC
		LIMIT $4`, tenantID, fromDate, toDate, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DriverGearSummary
	for rows.Next() {
		var s DriverGearSummary
		if err := rows.Scan(&s.DriverID, &s.DriverCode, &s.DriverName, &s.DriverTier,
			&s.Days, &s.ShiftCount, &s.UpshiftCount, &s.DownshiftCount,
			&s.GearHuntingCount, &s.OverRevSeconds, &s.IdleInGearSeconds,
			&s.AvgOptimalBandPct, &s.AvgIneffScore); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *SQLRepository) TripStats(ctx context.Context, tenantID string, tripIDs []string) (int, float64, error) {
	ids := uniqueNonEmpty(tripIDs)
	if len(ids) == 0 {
		return 0, 0, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, tenantID)
	for _, id := range ids {
		args = append(args, id)
	}
	query := `SELECT COUNT(DISTINCT id), COALESCE(SUM(
			CASE WHEN start_odometer IS NOT NULL AND close_odometer IS NOT NULL AND close_odometer >= start_odometer
			     THEN close_odometer - start_odometer ELSE 0 END), 0)
		FROM trips
		WHERE tenant_id = $1 AND id IN (` + placeholders(2, len(ids)) + `)`
	var count int
	var distance float64
	if err := r.db.QueryRowContext(ctx, query, args...).Scan(&count, &distance); err != nil {
		return 0, 0, err
	}
	return count, distance, nil
}

// ---- scanning helpers ----

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProfile(s rowScanner) (*VehicleProfile, error) {
	var (
		p       VehicleProfile
		topGear sql.NullInt64
		optMin  sql.NullFloat64
		optMax  sql.NullFloat64
		overRev sql.NullFloat64
		created time.Time
		updated time.Time
	)
	if err := s.Scan(&p.VehicleID, &p.TenantID, &p.VehicleNumber, &p.GearCount,
		&topGear, &optMin, &optMax, &overRev, &created, &updated); err != nil {
		return nil, err
	}
	if topGear.Valid {
		v := int(topGear.Int64)
		p.TopGear = &v
	}
	if optMin.Valid {
		v := optMin.Float64
		p.OptimalRPMMin = &v
	}
	if optMax.Valid {
		v := optMax.Float64
		p.OptimalRPMMax = &v
	}
	if overRev.Valid {
		v := overRev.Float64
		p.OverRevRPM = &v
	}
	p.CreatedAt, p.UpdatedAt = created, updated
	return &p, nil
}

func scanShift(s rowScanner) (*ShiftEvent, error) {
	var (
		e           ShiftEvent
		driverID    sql.NullString
		tripID      sql.NullString
		rpm         sql.NullFloat64
		speed       sql.NullFloat64
		load        sql.NullFloat64
		source      string
		providerMsg sql.NullString
		occurredAt  time.Time
		receivedAt  time.Time
	)
	if err := s.Scan(&e.ID, &e.TenantID, &e.VehicleID, &driverID, &tripID,
		&e.FromGear, &e.ToGear, &rpm, &speed, &load, &source, &providerMsg,
		&occurredAt, &receivedAt); err != nil {
		return nil, err
	}
	e.DriverID = driverID.String
	e.TripID = tripID.String
	if rpm.Valid {
		v := rpm.Float64
		e.RPM = &v
	}
	if speed.Valid {
		v := speed.Float64
		e.SpeedKMH = &v
	}
	if load.Valid {
		v := load.Float64
		e.EngineLoadPct = &v
	}
	e.Source = Source(source)
	e.ProviderMsgID = providerMsg.String
	e.OccurredAt, e.ReceivedAt = occurredAt, receivedAt
	return &e, nil
}

func scanFlag(s rowScanner) (*Flag, error) {
	var (
		f          Flag
		driverID   sql.NullString
		tripID     sql.NullString
		flagType   string
		severity   string
		predicted  sql.NullInt64
		actual     sql.NullInt64
		status     string
		coachedBy  sql.NullString
		coachedAt  sql.NullTime
		detectedAt time.Time
	)
	if err := s.Scan(&f.ID, &f.TenantID, &f.VehicleID, &driverID, &tripID,
		&flagType, &severity, &predicted, &actual, &f.Confidence, &status,
		&coachedBy, &coachedAt, &f.Notes, &detectedAt); err != nil {
		return nil, err
	}
	f.DriverID = driverID.String
	f.TripID = tripID.String
	f.Type = FlagType(flagType)
	f.Severity = Severity(severity)
	if predicted.Valid {
		v := int(predicted.Int64)
		f.PredictedGear = &v
	}
	if actual.Valid {
		v := int(actual.Int64)
		f.ActualGear = &v
	}
	f.Status = CoachingStatus(status)
	f.CoachedBy = coachedBy.String
	if coachedAt.Valid {
		v := coachedAt.Time
		f.CoachedAt = &v
	}
	f.DetectedAt = detectedAt
	return &f, nil
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullFloat(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullTime(v *time.Time) any {
	if v == nil {
		return nil
	}
	return dbTimestamp(*v)
}

func placeholders(start, n int) string {
	parts := make([]string, n)
	for i := 0; i < n; i++ {
		parts[i] = fmt.Sprintf("$%d", start+i)
	}
	return strings.Join(parts, ",")
}

func uniqueNonEmpty(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// dateOnly keeps the YYYY-MM-DD prefix whether the driver returned a DATE as
// text or a timestamp.
func dateOnly(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}
