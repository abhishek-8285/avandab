package handlers

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/auth"
)

func newTrackingInsightTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_tracking_insight_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedTrackingVehicle(t *testing.T, db *sql.DB, id, tenant string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vehicles
		(id, registration_number, vehicle_number, vehicle_type, capacity, fuel_type,
		 insurance_expiry, fitness_expiry, permit_expiry, status, tenant_id)
		VALUES (?, ?, ?, 'truck', 2000, 'diesel', '2027-01-01', '2027-01-01', '2027-01-01', 'available', ?)`,
		id, id, id, tenant)
	require.NoError(t, err)
}

func seedTrackingDriver(t *testing.T, db *sql.DB, id, tenant string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO drivers
		(id, driver_id, first_name, last_name, phone, license_number, license_expiry, status, tenant_id)
		VALUES (?, ?, 'Asha', 'Rao', '9990001111', 'DL-1', '2028-01-01', 'available', ?)`,
		id, id, tenant)
	require.NoError(t, err)
}

func seedTrackingFix(t *testing.T, db *sql.DB, tenant, vehicle string, at time.Time, speed, lat, lng float64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO telemetry_positions
		(id, tenant_id, imei, device_time, latitude, longitude, speed, vehicle_id)
		VALUES (?, ?, 'imei-1', ?, ?, ?, ?, ?)`,
		fmt.Sprintf("%s-%d-%f", vehicle, at.UnixNano(), speed), tenant,
		at.UTC().Format("2006-01-02 15:04:05"), lat, lng, speed, vehicle)
	require.NoError(t, err)
}

func newTrackingInsightApp(t *testing.T, db *sql.DB, authSrv auth.AuthorizationService) *App {
	t.Helper()
	app := newTelemetryTestApp(t, authSrv)
	app.DB = db
	return app
}

func mountTrackingAPI(h *TrackingHandlers) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, withSession(req, "admin-1", "admin"))
		})
	})
	h.RegisterAPIRoutes(r)
	return r
}

// seedTwoStops puts two 11-minute stops at the same spot (outside any zone)
// inside the last 7 days, enough for one auto-geofence candidate.
func seedTwoStops(t *testing.T, db *sql.DB, vehicle string) {
	t.Helper()
	now := time.Now().UTC()
	for i, base := range []time.Time{now.Add(-2 * time.Hour), now.Add(-26 * time.Hour)} {
		lat, lng := 12.9700+float64(i)*0.0002, 77.5900
		seedTrackingFix(t, db, "1", vehicle, base, 0, lat, lng)
		seedTrackingFix(t, db, "1", vehicle, base.Add(5*time.Minute), 0, lat, lng)
		seedTrackingFix(t, db, "1", vehicle, base.Add(11*time.Minute), 40, lat+0.01, lng+0.01)
	}
}

func TestTrackingInsights_APIListRequiresPermission(t *testing.T) {
	app := newTrackingInsightApp(t, nil, denyAuthSvc{})
	h := &TrackingHandlers{App: app}
	r := mountTrackingAPI(h)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/geofences/suggestions", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestTrackingInsights_GenerateAndApproveCreatesGeofence(t *testing.T) {
	db := newTrackingInsightTestDB(t)
	seedTrackingVehicle(t, db, "veh-1", "1")
	seedTwoStops(t, db, "veh-1")
	app := newTrackingInsightApp(t, db, maintAllowAuthSvc{})
	h := &TrackingHandlers{App: app}
	r := mountTrackingAPI(h)

	// Scan historical stops.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/geofences/suggestions/generate", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var gen struct {
		Created int `json:"Created"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &gen))
	assert.Equal(t, 1, gen.Created, "one cluster expected: %s", w.Body.String())

	// The candidate is listed as pending.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/geofences/suggestions?status=pending", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var list []struct {
		ID        string `json:"ID"`
		StopCount int    `json:"StopCount"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list, 1)
	assert.Equal(t, 2, list[0].StopCount)

	// Approving creates the real zone.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/geofences/suggestions/"+list[0].ID+"/approve", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var zones int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM geofences WHERE tenant_id = '1' AND is_active = 1`).Scan(&zones))
	assert.Equal(t, 1, zones)

	// Double approve is a conflict, not a second zone.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/geofences/suggestions/"+list[0].ID+"/approve", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM geofences WHERE tenant_id = '1'`).Scan(&zones))
	assert.Equal(t, 1, zones)
}

func TestTrackingInsights_StoppageAnalyticsJSON(t *testing.T) {
	db := newTrackingInsightTestDB(t)
	seedTrackingVehicle(t, db, "veh-1", "1")
	// Known zone around 12.97/77.59.
	_, err := db.Exec(`INSERT INTO geofences (id, tenant_id, name, kind, shape, center_lat, center_lng, radius_m, is_active)
		VALUES ('depot-1', '1', 'Main Depot', 'depot', 'circle', 12.97, 77.59, 200, 1)`)
	require.NoError(t, err)
	now := time.Now().UTC()
	// 20m stop inside the depot, 15m stop at an unknown POI.
	for _, at := range []time.Time{now.Add(-3 * time.Hour), now.Add(-2*time.Hour - 40*time.Minute)} {
		seedTrackingFix(t, db, "1", "veh-1", at, 0, 12.9702, 77.5902)
		seedTrackingFix(t, db, "1", "veh-1", at.Add(20*time.Minute), 40, 13.2, 77.8)
	}
	seedTrackingFix(t, db, "1", "veh-1", now.Add(-90*time.Minute), 0, 13.1000, 77.7000)
	seedTrackingFix(t, db, "1", "veh-1", now.Add(-75*time.Minute), 0, 13.1001, 77.7001)

	app := newTrackingInsightApp(t, db, maintAllowAuthSvc{})
	h := &TrackingHandlers{App: app}
	r := mountTrackingAPI(h)

	from := now.Add(-24 * time.Hour).Format(time.RFC3339)
	to := now.Add(time.Minute).Format(time.RFC3339)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/geofences/stoppage-analytics?vehicle_id=veh-1&from="+from+"&to="+to, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var report struct {
		KnownSeconds   int64 `json:"KnownSeconds"`
		UnknownSeconds int64 `json:"UnknownSeconds"`
		Rows           []struct {
			Kind      string `json:"Kind"`
			ZoneID    string `json:"ZoneID"`
			DwellSecs int64  `json:"DwellSeconds"`
		} `json:"Rows"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &report))
	assert.Greater(t, report.KnownSeconds, int64(0))
	assert.Greater(t, report.UnknownSeconds, int64(0))
	require.NotEmpty(t, report.Rows)
	// Sorted by dwell: unknown 15m + known 20m? The known pair is two 20m
	// stops inside the depot, so known is the largest row.
	assert.Equal(t, "depot-1", report.Rows[0].ZoneID)
	assert.Equal(t, "zone", report.Rows[0].Kind)
}

func TestTrackingInsights_AssignDriverFromMap(t *testing.T) {
	db := newTrackingInsightTestDB(t)
	seedTrackingVehicle(t, db, "veh-1", "1")
	seedTrackingDriver(t, db, "drv-1", "1")
	app := newTrackingInsightApp(t, db, maintAllowAuthSvc{})
	h := &TrackingHandlers{App: app}
	r := mountTrackingAPI(h)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tracking/assignable-drivers", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var drivers []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &drivers))
	require.Len(t, drivers, 1)
	assert.Equal(t, "Asha Rao", drivers[0].Name)

	body := strings.NewReader(`{"driver_id":"drv-1"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tracking/vehicles/veh-1/assign-driver", body)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM driver_preferred_vehicles
		WHERE driver_id = 'drv-1' AND vehicle_id = 'veh-1' AND tenant_id = '1' AND unassigned_at IS NULL`).Scan(&count))
	assert.Equal(t, 1, count)

	// Cross-tenant vehicle id must not be assignable.
	seedTrackingVehicle(t, db, "veh-2", "2")
	body = strings.NewReader(`{"driver_id":"drv-1"}`)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tracking/vehicles/veh-2/assign-driver", body)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestTrackingPage_RendersInsightSections(t *testing.T) {
	db := newTrackingInsightTestDB(t)
	seedTrackingVehicle(t, db, "veh-1", "1")
	seedTwoStops(t, db, "veh-1")
	app := newTrackingInsightApp(t, db, maintAllowAuthSvc{})
	h := &TrackingHandlers{App: app}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, withSession(req, "admin-1", "admin"))
		})
	})
	r.Route("/tracking", h.Routes)

	req := httptest.NewRequest(http.MethodGet, "/tracking", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "Suggested zones")
	assert.Contains(t, body, "Stoppage analytics")
	assert.Contains(t, body, "Unknown POI")
}
