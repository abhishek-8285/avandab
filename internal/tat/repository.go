package tat

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Repository owns the TAT read queries. Handlers never build SQL.
type Repository struct {
	db *sql.DB
}

// NewRepository wires the repository against the database.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// asTime accepts what the two drivers return for an aggregated DATETIME:
// time.Time on PG, text on SQLite.
func asTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x.UTC(), true
	case string:
		return parseDBTime(x)
	case []byte:
		return parseDBTime(string(x))
	default:
		return time.Time{}, false
	}
}

func parseDBTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999-07:00",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// LoadHistory reads closed yard visits and completed trip stops for one
// tenant inside the lookback window. excludeVisitID keeps a visit that just
// closed out of its own prediction.
func (r *Repository) LoadHistory(ctx context.Context, tenantID string, since time.Time, excludeVisitID string) (History, error) {
	var h History
	if r.db == nil {
		return h, nil
	}

	yardQuery := `
		SELECT v.id, v.facility_id, v.purpose, v.entered_at, v.exited_at,
		       COALESCE(veh.vehicle_type, ''),
		       a.assigned_at, a.released_at
		FROM yard_visits v
		JOIN vehicles veh ON veh.id = v.vehicle_id
		LEFT JOIN (
			SELECT visit_id, MIN(assigned_at) AS assigned_at, MAX(released_at) AS released_at
			FROM yard_slot_assignments
			WHERE visit_id IS NOT NULL
			GROUP BY visit_id
		) a ON a.visit_id = v.id
		WHERE v.tenant_id = $1 AND v.status = 'CLOSED' AND v.exited_at IS NOT NULL
		  AND v.entered_at >= $2`
	args := []any{tenantID, since}
	if excludeVisitID != "" {
		yardQuery += ` AND v.id <> $3`
		args = append(args, excludeVisitID)
	}
	yardQuery += ` ORDER BY v.entered_at DESC LIMIT 5000`

	rows, err := r.db.QueryContext(ctx, yardQuery, args...)
	if err != nil {
		return h, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, facilityID, purpose, vehicleType string
		var enteredAt, exitedAt sql.NullTime
		var assignedRaw, releasedRaw any
		if err := rows.Scan(&id, &facilityID, &purpose, &enteredAt, &exitedAt,
			&vehicleType, &assignedRaw, &releasedRaw); err != nil {
			return h, err
		}
		if !enteredAt.Valid || !exitedAt.Valid {
			continue
		}
		assignedAt, hasAssigned := asTime(assignedRaw)
		releasedAt, hasReleased := asTime(releasedRaw)
		minutes := exitedAt.Time.Sub(enteredAt.Time).Minutes()
		if minutes <= 0 {
			continue
		}
		s := Sample{
			Source:      SourceYard,
			FacilityID:  facilityID,
			StopType:    NormalizeStopType(purpose),
			HourBucket:  HourOf(enteredAt.Time),
			VehicleType: vehicleType,
			Minutes:     minutes,
		}
		if hasAssigned && assignedAt.After(enteredAt.Time) {
			s.WaitingMinutes = assignedAt.Sub(enteredAt.Time).Minutes()
			s.HasWaiting = true
			if hasReleased && releasedAt.After(assignedAt) {
				s.ServiceMinutes = releasedAt.Sub(assignedAt).Minutes()
				s.HasService = true
				if gate := minutes - s.WaitingMinutes - s.ServiceMinutes; gate >= 0 {
					s.GateMinutes = gate
					s.HasGate = true
				}
			}
		}
		h.Samples = append(h.Samples, s)
	}
	if err := rows.Err(); err != nil {
		return h, err
	}

	stopRows, err := r.db.QueryContext(ctx, `
		SELECT ts.stop_type, ts.actual_arrival, ts.actual_departure,
		       COALESCE(veh.vehicle_type, ''), COALESCE(t.gate_facility_id, '')
		FROM trip_stops ts
		JOIN trips t ON t.id = ts.trip_id AND t.tenant_id = ts.tenant_id
		LEFT JOIN vehicles veh ON veh.id = t.vehicle_id
		WHERE ts.tenant_id = $1
		  AND ts.actual_arrival IS NOT NULL AND ts.actual_departure IS NOT NULL
		  AND ts.actual_arrival >= $2
		ORDER BY ts.actual_arrival DESC LIMIT 5000`, tenantID, since)
	if err != nil {
		return h, err
	}
	defer func() { _ = stopRows.Close() }()
	for stopRows.Next() {
		var stopType, vehicleType, facilityID string
		var arrivedAt, departedAt sql.NullTime
		if err := stopRows.Scan(&stopType, &arrivedAt, &departedAt, &vehicleType, &facilityID); err != nil {
			return h, err
		}
		if !arrivedAt.Valid || !departedAt.Valid {
			continue
		}
		minutes := departedAt.Time.Sub(arrivedAt.Time).Minutes()
		if minutes <= 0 {
			continue
		}
		h.Samples = append(h.Samples, Sample{
			Source:         SourceStop,
			FacilityID:     facilityID,
			StopType:       NormalizeStopType(stopType),
			HourBucket:     HourOf(arrivedAt.Time),
			VehicleType:    vehicleType,
			Minutes:        minutes,
			ServiceMinutes: minutes,
			HasService:     true,
		})
	}
	return h, stopRows.Err()
}

// LoadTripContext reads the trip header and its stops, tenant-scoped.
func (r *Repository) LoadTripContext(ctx context.Context, tenantID, tripID string) (TripContext, error) {
	var tc TripContext
	if r.db == nil {
		return tc, ErrNotFound
	}
	tc.TripID = tripID
	var facilityID, vehicleType sql.NullString
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(t.gate_facility_id, ''), COALESCE(v.vehicle_type, '')
		FROM trips t
		LEFT JOIN vehicles v ON v.id = t.vehicle_id
		WHERE t.id = $1 AND t.tenant_id = $2`, tripID, tenantID).Scan(&facilityID, &vehicleType)
	if errors.Is(err, sql.ErrNoRows) {
		return tc, ErrNotFound
	}
	if err != nil {
		return tc, err
	}
	tc.FacilityID = facilityID.String
	tc.VehicleType = vehicleType.String

	rows, err := r.db.QueryContext(ctx, `
		SELECT id, stop_sequence, stop_type, status, planned_arrival, actual_arrival
		FROM trip_stops
		WHERE trip_id = $1 AND tenant_id = $2
		ORDER BY stop_sequence ASC`, tripID, tenantID)
	if err != nil {
		return tc, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var st TripStop
		var planned, actual sql.NullTime
		if err := rows.Scan(&st.ID, &st.Sequence, &st.StopType, &st.Status, &planned, &actual); err != nil {
			return tc, err
		}
		if planned.Valid {
			t := planned.Time
			st.PlannedArrival = &t
		}
		if actual.Valid {
			t := actual.Time
			st.ActualArrival = &t
		}
		tc.Stops = append(tc.Stops, st)
	}
	return tc, rows.Err()
}

// AlertExists reports whether the canonical alert for dedupKey already exists,
// regardless of its lifecycle status: one alert per visit, ever.
func (r *Repository) AlertExists(ctx context.Context, tenantID, dedupKey string) (bool, error) {
	if r.db == nil {
		return false, nil
	}
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM alerts WHERE tenant_id = $1 AND dedup_key = $2`,
		tenantID, dedupKey).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}
