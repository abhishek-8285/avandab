package sql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	appdb "transport-app/internal/database"
	"transport-app/internal/geofence/domain"
	"transport-app/internal/repository"
)

// SuggestionRepository implements domain.SuggestionRepository. It owns every
// SQL statement behind auto-geofencing and the unknown-POI stoppage report;
// handlers only see domain types.
type SuggestionRepository struct {
	db *sql.DB
}

// NewSuggestionRepository constructs a SuggestionRepository.
func NewSuggestionRepository(db *sql.DB) *SuggestionRepository {
	return &SuggestionRepository{db: db}
}

func (r *SuggestionRepository) dbFromContext(ctx context.Context) interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
} {
	if tx := repository.TxFromContext(ctx); tx != nil {
		return tx
	}
	return r.db
}

// stopDefaults keeps a zero-valued StopQuery safe: callers that forget to set
// a knob still get a bounded scan instead of an unbounded table read.
const (
	defaultStopSpeedKMH = 5.0
	defaultStopGap      = 30 * time.Minute
	defaultStopDriftM   = 200.0
	defaultStopLimit    = 200000
)

// ListStopRuns reads historical fixes for the tenant/vehicle/window and folds
// them into dwell runs. A run starts at the first low-speed fix, ends when the
// vehicle moves again (or fixes stop arriving for longer than MaxGap), and
// keeps the mean position of its stopped fixes.
//
// shortcut: the scan is capped by Limit (default 200k fixes) and has no
// pagination; a very large fleet/date range is analysed on its most recent
// fixes first. Upgrade to keyset pagination when the report needs full history.
func (r *SuggestionRepository) ListStopRuns(ctx context.Context, q domain.StopQuery) ([]domain.StopRun, error) {
	speed := q.MaxSpeedKMH
	if speed <= 0 {
		speed = defaultStopSpeedKMH
	}
	gap := q.MaxGap
	if gap <= 0 {
		gap = defaultStopGap
	}
	drift := q.MaxDriftM
	if drift <= 0 {
		drift = defaultStopDriftM
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultStopLimit
	}

	query := `SELECT vehicle_id, latitude, longitude, COALESCE(speed, 0), device_time
	          FROM telemetry_positions
	          WHERE tenant_id = ? AND vehicle_id IS NOT NULL
	            AND latitude IS NOT NULL AND longitude IS NOT NULL
	            AND device_time >= ? AND device_time <= ?`
	args := []any{q.TenantID, q.From.UTC().Format("2006-01-02 15:04:05"), q.To.UTC().Format("2006-01-02 15:04:05")}
	if q.VehicleID != "" {
		query += ` AND vehicle_id = ?`
		args = append(args, q.VehicleID)
	}
	query += ` ORDER BY vehicle_id, device_time LIMIT ?`
	args = append(args, limit)

	rebound, err := appdb.Rebind(query)
	if err != nil {
		return nil, err
	}
	rows, err := r.dbFromContext(ctx).QueryContext(ctx, rebound, args...)
	if err != nil {
		return nil, fmt.Errorf("list stop fixes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type runAcc struct {
		vehicle string
		sumLat  float64
		sumLng  float64
		count   int
		start   time.Time
		end     time.Time
	}
	var runs []domain.StopRun
	var cur *runAcc
	flush := func() {
		if cur == nil || cur.count == 0 {
			cur = nil
			return
		}
		runs = append(runs, domain.StopRun{
			VehicleID:  cur.vehicle,
			Lat:        cur.sumLat / float64(cur.count),
			Lng:        cur.sumLng / float64(cur.count),
			StartedAt:  cur.start,
			EndedAt:    cur.end,
			PointCount: cur.count,
		})
		cur = nil
	}

	for rows.Next() {
		var vehicle sql.NullString
		var lat, lng, spd float64
		var ts time.Time
		if err := rows.Scan(&vehicle, &lat, &lng, &spd, &ts); err != nil {
			return nil, err
		}
		if !vehicle.Valid || vehicle.String == "" {
			continue
		}
		ts = ts.UTC()
		moving := spd > speed
		if moving {
			// Movement closes the dwell at the moment the vehicle left, but
			// only when the fix is close enough in time to be the same run.
			if cur != nil {
				if cur.vehicle == vehicle.String && ts.After(cur.end) && ts.Sub(cur.end) <= gap {
					cur.end = ts
				}
				flush()
			}
			continue
		}
		if cur != nil && cur.vehicle != vehicle.String {
			flush()
		}
		if cur != nil {
			tooFarAhead := ts.Sub(cur.end) > gap
			if tooFarAhead || domain.Haversine(cur.sumLat/float64(cur.count), cur.sumLng/float64(cur.count), lat, lng) > drift {
				flush()
			}
		}
		if cur == nil {
			cur = &runAcc{vehicle: vehicle.String, start: ts, end: ts}
		}
		cur.sumLat += lat
		cur.sumLng += lng
		cur.count++
		cur.end = ts
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	flush()
	return runs, nil
}

const suggestionCols = `id, tenant_id, name, kind, shape, center_lat, center_lng,
	radius_m, stop_count, dwell_seconds, vehicle_count, sample_vehicle_ids,
	first_seen, last_seen, status, geofence_id, reviewed_by, reviewed_at,
	created_at, updated_at`

// ListSuggestions returns the tenant's suggestions for one status
// ("" = every status), newest first.
func (r *SuggestionRepository) ListSuggestions(ctx context.Context, tenantID, status string) ([]domain.GeofenceSuggestion, error) {
	query := `SELECT ` + suggestionCols + ` FROM geofence_suggestions WHERE tenant_id = ?`
	args := []any{tenantID}
	if status != "" {
		query += ` AND status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC, id`
	rows, err := r.dbFromContext(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list geofence suggestions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.GeofenceSuggestion
	for rows.Next() {
		s, err := scanSuggestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// FindSuggestion returns one suggestion by id, tenant-scoped.
func (r *SuggestionRepository) FindSuggestion(ctx context.Context, tenantID, id string) (*domain.GeofenceSuggestion, error) {
	row := r.dbFromContext(ctx).QueryRowContext(ctx,
		`SELECT `+suggestionCols+` FROM geofence_suggestions WHERE id = ? AND tenant_id = ?`,
		id, tenantID)
	s, err := scanSuggestion(row)
	if err != nil {
		return nil, fmt.Errorf("find geofence suggestion: %w", err)
	}
	return &s, nil
}

// InsertSuggestion persists a pending candidate.
func (r *SuggestionRepository) InsertSuggestion(ctx context.Context, s domain.GeofenceSuggestion) error {
	_, err := r.dbFromContext(ctx).ExecContext(ctx,
		`INSERT INTO geofence_suggestions
		 (id, tenant_id, name, kind, shape, center_lat, center_lng, radius_m,
		  stop_count, dwell_seconds, vehicle_count, sample_vehicle_ids,
		  first_seen, last_seen, status)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		s.ID, s.TenantID, s.Name, s.Kind, s.Shape, s.CenterLat, s.CenterLng, s.RadiusM,
		s.StopCount, s.DwellSeconds, s.VehicleCount, s.SampleVehicleIDs,
		nullTime(s.FirstSeen), nullTime(s.LastSeen), s.Status)
	if err != nil {
		return fmt.Errorf("insert geofence suggestion: %w", err)
	}
	return nil
}

// MarkSuggestion transitions a pending suggestion. The pending predicate is
// in the UPDATE so two reviewers cannot both approve and create two zones.
func (r *SuggestionRepository) MarkSuggestion(ctx context.Context, tenantID, id, status string, geofenceID, reviewedBy *string, at time.Time) (bool, error) {
	res, err := r.dbFromContext(ctx).ExecContext(ctx,
		`UPDATE geofence_suggestions
		 SET status = $1, geofence_id = $2, reviewed_by = $3, reviewed_at = $4,
		     updated_at = CURRENT_TIMESTAMP
		 WHERE id = $5 AND tenant_id = $6 AND status = 'pending'`,
		status, geofenceID, reviewedBy, at.UTC(), id, tenantID)
	if err != nil {
		return false, fmt.Errorf("mark geofence suggestion: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

type suggestionScanner interface{ Scan(dest ...any) error }

func scanSuggestion(sc suggestionScanner) (domain.GeofenceSuggestion, error) {
	var s domain.GeofenceSuggestion
	var firstSeen, lastSeen, reviewedAt sql.NullTime
	var geofenceID, reviewedBy sql.NullString
	if err := sc.Scan(
		&s.ID, &s.TenantID, &s.Name, &s.Kind, &s.Shape, &s.CenterLat, &s.CenterLng,
		&s.RadiusM, &s.StopCount, &s.DwellSeconds, &s.VehicleCount, &s.SampleVehicleIDs,
		&firstSeen, &lastSeen, &s.Status, &geofenceID, &reviewedBy, &reviewedAt,
		&s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		return s, err
	}
	if firstSeen.Valid {
		s.FirstSeen = &firstSeen.Time
	}
	if lastSeen.Valid {
		s.LastSeen = &lastSeen.Time
	}
	if geofenceID.Valid {
		s.GeofenceID = &geofenceID.String
	}
	if reviewedBy.Valid {
		s.ReviewedBy = &reviewedBy.String
	}
	if reviewedAt.Valid {
		s.ReviewedAt = &reviewedAt.Time
	}
	return s, nil
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}
