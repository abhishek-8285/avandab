package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"transport-app/internal/eta"
	"transport-app/internal/shared"
	"transport-app/internal/shared/clock"
	"transport-app/internal/shared/id"
)

// TestHistoryHandler_Trail verifies the breadcrumb endpoint: ascending time
// order, window filtering, tenant scoping, and the required vehicle_id param.
func TestHistoryHandler_Trail(t *testing.T) {
	db := newTestIngestorDB(t)
	insertTestVehicleReg(t, db, "v1", "REG-1")
	insertTestVehicleReg(t, db, "v2", "REG-2")

	now := time.Now().UTC()
	insertLiveSnapshot(t, db, "h1", "", "v1", now.Add(-30*time.Minute), 40.0)
	insertLiveSnapshot(t, db, "h2", "", "v1", now.Add(-20*time.Minute), 50.0)
	insertLiveSnapshot(t, db, "h3", "", "v1", now.Add(-10*time.Minute), 60.0)
	insertLiveSnapshot(t, db, "h4", "", "v2", now.Add(-10*time.Minute), 10.0)
	// Outside a 15-minute window: must be excluded.
	insertLiveSnapshot(t, db, "h5", "", "v1", now.Add(-40*time.Minute), 30.0)
	// NULL coords: excluded.
	db.Exec(`INSERT INTO telemetry_snapshots (id, vehicle_id, timestamp) VALUES ('h6', 'v1', ?)`,
		now.Add(-5*time.Minute).UTC().Format("2006-01-02 15:04:05"))

	handler := HistoryHandler(db)

	t.Run("requires vehicle_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history", nil)
		req = req.WithContext(shared.ContextWithTenantID(req.Context(), "1"))
		w := httptest.NewRecorder()
		handler(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("returns ascending trail within window", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history?vehicle_id=v1&minutes=25", nil)
		req = req.WithContext(shared.ContextWithTenantID(req.Context(), "1"))
		w := httptest.NewRecorder()
		handler(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var points []HistoryPoint
		require.NoError(t, json.NewDecoder(w.Body).Decode(&points))
		require.Len(t, points, 2) // h2 (-20m) + h3 (-10m); h1 (-30m) outside window
		for i := 1; i < len(points); i++ {
			assert.True(t, points[i].Ts.After(points[i-1].Ts) || points[i].Ts.Equal(points[i-1].Ts))
		}
		assert.InDelta(t, 60.0, points[1].Speed, 0.001)

		// Default window (90m) picks up everything except the NULL-coord row.
		req2 := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history?vehicle_id=v1", nil)
		req2 = req2.WithContext(shared.ContextWithTenantID(req2.Context(), "1"))
		w2 := httptest.NewRecorder()
		handler(w2, req2)
		require.Equal(t, http.StatusOK, w2.Code)
		var all []HistoryPoint
		require.NoError(t, json.NewDecoder(w2.Body).Decode(&all))
		assert.Len(t, all, 4) // h1, h2, h3, h5
	})

	t.Run("tenant scoped", func(t *testing.T) {
		_, err := db.Exec(`UPDATE vehicles SET tenant_id = '9' WHERE id = 'v1'`)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history?vehicle_id=v1", nil)
		req = req.WithContext(shared.ContextWithTenantID(req.Context(), "1"))
		req = req.WithContext(shared.ContextWithTenantID(req.Context(), "7"))
		w := httptest.NewRecorder()
		handler(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var points []HistoryPoint
		require.NoError(t, json.NewDecoder(w.Body).Decode(&points))
		assert.Empty(t, points)
	})
}

// TestHistoryHandler_Playback verifies trip-scoped playback and from/to filtering.
func TestHistoryHandler_Playback(t *testing.T) {
	db := newTestIngestorDB(t)
	insertTestVehicleReg(t, db, "v1", "REG-1")
	insertTestTrip(t, db, "t1")
	now := time.Now().UTC()
	insertLiveSnapshotWithTrip(t, db, "p1", "t1", "v1", now.Add(-60*time.Minute), 20.0, 19.0, 72.8)
	insertLiveSnapshotWithTrip(t, db, "p2", "t1", "v1", now.Add(-30*time.Minute), 40.0, 19.1, 72.9)
	insertLiveSnapshotWithTrip(t, db, "p3", "t1", "v1", now.Add(-10*time.Minute), 60.0, 19.2, 73.0)
	// Different trip, same vehicle, should be excluded when filtering by trip_id
	insertLiveSnapshotWithTrip(t, db, "p4", "t2", "v1", now.Add(-20*time.Minute), 10.0, 19.5, 73.5)
	handler := HistoryHandler(db)

	t.Run("trip playback returns only that trip", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history?trip_id=t1&limit=100", nil)
		req = req.WithContext(shared.ContextWithTenantID(req.Context(), "1"))
		w := httptest.NewRecorder()
		handler(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var points []HistoryPoint
		require.NoError(t, json.NewDecoder(w.Body).Decode(&points))
		require.Len(t, points, 3)
		for _, p := range points {
			assert.Equal(t, "t1", p.TripID)
		}
	})

	t.Run("from-to filters correctly", func(t *testing.T) {
		from := now.Add(-40 * time.Minute).Format(time.RFC3339)
		to := now.Add(-15 * time.Minute).Format(time.RFC3339)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history?trip_id=t1&from="+from+"&to="+to, nil)
		req = req.WithContext(shared.ContextWithTenantID(req.Context(), "1"))
		w := httptest.NewRecorder()
		handler(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var points []HistoryPoint
		require.NoError(t, json.NewDecoder(w.Body).Decode(&points))
		require.Len(t, points, 1)
		assert.InDelta(t, 40.0, points[0].Speed, 0.001)
	})

	t.Run("requires trip_id or vehicle_id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history", nil)
		req = req.WithContext(shared.ContextWithTenantID(req.Context(), "1"))
		w := httptest.NewRecorder()
		handler(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

func insertLiveSnapshotWithTrip(t *testing.T, db *sql.DB, id, tripID, vehicleID string, ts time.Time, speed float64, lat, lng float64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO telemetry_snapshots (id, trip_id, vehicle_id, timestamp, latitude, longitude, speed, fuel_level, odometer) VALUES (?, ?, ?, ?, ?, ?, ?, 10, 1000)`,
		id, tripID, vehicleID, ts.Format("2006-01-02 15:04:05"), lat, lng, speed)
	require.NoError(t, err)
}

// TestLiveStore_ETA_Cached proves the TTL cache serves repeat lookups without
// re-running Calculate (which would otherwise run 4-5 queries per trip per
// poll). After the first Live() call the trip must be present in the cache;
// a second call within etaCacheTTL must reuse it (same method string, cache
// entry untouched).
func TestLiveStore_ETA_Cached(t *testing.T) {
	db := newTestIngestorDB(t)
	insertTestRoute(t, db, "r1")
	insertTestTrip(t, db, "t1")
	insertTestVehicleReg(t, db, "v1", "REG-1")

	now := time.Now().UTC()
	started := now.Add(-1 * time.Hour)
	_, _ = db.Exec(`INSERT INTO telemetry_snapshots
		(id, trip_id, vehicle_id, timestamp, latitude, longitude, speed, fuel_level, odometer)
		VALUES ('s-start', 't1', 'v1', ?, 19.0, 72.8, 60.0, 80.0, 1000.0)`, started.Format("2006-01-02 15:04:05"))
	_, _ = db.Exec(`INSERT INTO telemetry_snapshots
		(id, trip_id, vehicle_id, timestamp, latitude, longitude, speed, fuel_level, odometer)
		VALUES ('s-latest', 't1', 'v1', ?, 19.3, 72.8, 60.0, 80.0, 1030.0)`, now.Add(-1*time.Minute).Format("2006-01-02 15:04:05"))
	_, _ = db.Exec(`INSERT INTO vehicle_latest_position
		(vehicle_id, trip_id, device_time, latitude, longitude, speed, fuel_level, odometer)
		VALUES ('v1', 't1', ?, 19.3, 72.8, 60.0, 80.0, 1030.0)
		ON CONFLICT(vehicle_id) DO UPDATE SET
			trip_id = excluded.trip_id,
			device_time = excluded.device_time,
			latitude = excluded.latitude,
			longitude = excluded.longitude,
			speed = excluded.speed,
			fuel_level = excluded.fuel_level,
			odometer = excluded.odometer`,
		now.Add(-1*time.Minute).Format("2006-01-02 15:04:05"))

	store := NewLiveStore(db, 15*time.Minute).WithEtaService(eta.NewEtaService(db, 15, 30, 5, id.NewUUIDGenerator(), clock.NewRealClock()))

	ctx := context.Background()
	vehicles, err := store.Live(ctx, "1", "t1", now)
	require.NoError(t, err)
	require.Len(t, vehicles, 1)
	firstMethod := vehicles[0].EtaMethod
	assert.NotEmpty(t, firstMethod)

	entry, cached := store.etaCache["t1"]
	require.True(t, cached, "first call must populate the ETA cache")
	assert.True(t, entry.ok)
	assert.WithinDuration(t, time.Now().Add(etaCacheTTL), entry.expires, 5*time.Second)

	res, ok := store.cachedEta(ctx, "t1")
	require.True(t, ok)
	assert.Equal(t, firstMethod, res.Method)
}

// TestHistoryHandler_GPXExport verifies ?format=gpx renders the same points
// as a GPX 1.1 track (Traccar-compatible): XML content type, attachment
// filename, one trkpt per point in ascending time order.
func TestHistoryHandler_GPXExport(t *testing.T) {
	db := newTestIngestorDB(t)
	insertTestVehicleReg(t, db, "v1", "REG-1")
	insertTestTrip(t, db, "t1")
	now := time.Now().UTC()
	insertLiveSnapshotWithTrip(t, db, "g1", "t1", "v1", now.Add(-30*time.Minute), 40.0, 19.1, 72.9)
	insertLiveSnapshotWithTrip(t, db, "g2", "t1", "v1", now.Add(-10*time.Minute), 60.0, 19.2, 73.0)
	handler := HistoryHandler(db)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/history?trip_id=t1&format=gpx", nil)
	req = req.WithContext(shared.ContextWithTenantID(req.Context(), "1"))
	w := httptest.NewRecorder()
	handler(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/gpx+xml")
	assert.Contains(t, w.Header().Get("Content-Disposition"), "trip-t1.gpx")

	body := w.Body.String()
	assert.Contains(t, body, "<gpx")
	assert.Contains(t, body, "<trkseg>")
	require.Equal(t, 2, strings.Count(body, "<trkpt"))
	assert.Contains(t, body, `lat="19.1"`)
	assert.Contains(t, body, `lon="72.9"`)
	// Ascending: older point first.
	assert.Less(t, strings.Index(body, `lat="19.1"`), strings.Index(body, `lat="19.2"`))
}

// TestQueryPositionsWithCursor_SubSecondKeyset pins M65: the cursor must not
// truncate sub-second precision, otherwise a row sharing the cursor's second
// is returned again on the next page.
func TestQueryPositionsWithCursor_SubSecondKeyset(t *testing.T) {
	db := newTestIngestorDB(t)
	base := time.Date(2026, 5, 1, 10, 0, 0, 100_000_000, time.UTC)
	for _, row := range []struct {
		id string
		ts time.Time
	}{
		{"p-a", base},
		{"p-b", base.Add(100 * time.Millisecond)},
		{"p-c", base.Add(time.Second)},
	} {
		_, err := db.Exec(`INSERT INTO telemetry_positions (id, tenant_id, imei, device_time, latitude, longitude, vehicle_id)
			VALUES (?, '1', 'IMEI-K', ?, 19.0, 72.8, 'v1')`, row.id, row.ts)
		require.NoError(t, err)
	}

	after := base
	pts, err := queryPositionsWithCursor(context.Background(), db, "1", "v1", "", nil, nil, &after, "p-a", 10)
	require.NoError(t, err)
	require.Len(t, pts, 2, "the cursor row itself must not be repeated")
	assert.Equal(t, "p-b", pts[0].ID)
	assert.Equal(t, "p-c", pts[1].ID)
}
