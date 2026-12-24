package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/ewaybill"
	"transport-app/internal/middleware"
)

// newDriverEWBTestApp seeds two drivers (caller + other), a trip per driver and
// a second caller trip without an EWB, plus one EWB on the caller's first trip.
func newDriverEWBTestApp(t *testing.T) *App {
	t.Helper()
	db := newShareTestDB(t)
	app := newShareTestApp(t, db, allowAuthSvc{})
	app.EWayBill = NewEWayBillHandlers(app, ewaybill.NewEWayBillService(db, nil, nil, nil, ewaybill.Config{}), allowAuthSvc{})

	_, err := db.Exec(`INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare)
		VALUES ('r-ewb-drv', 'Mumbai', 'Pune', 150.0, 3.5, 5000.0)`)
	require.NoError(t, err)

	seedDriverForShare(t, db, "drv-mine", "DRV-MINE", "mine@t.example")
	seedDriverForShare(t, db, "drv-other", "DRV-OTHER", "other@t.example")

	for _, tc := range []struct{ id, driverID string }{
		{"trip-mine", "drv-mine"},
		{"trip-other", "drv-other"},
		{"trip-no-ewb", "drv-mine"},
	} {
		_, err := db.Exec(`INSERT INTO trips
			(id, trip_number, route_id, driver_id, departure_time, arrival_time, status, tenant_id)
			VALUES (?, ?, 'r-ewb-drv', ?, '2026-08-19 08:00:00', '2026-08-19 14:00:00', 'in_transit', '1')`,
			tc.id, "TRP-"+tc.id, tc.driverID)
		require.NoError(t, err)
	}

	// goods_value/distance are NOT NULL in the read path's scan, so seed them.
	_, err = db.Exec(`INSERT INTO eway_bills
		(id, trip_id, ewb_number, generation_date, valid_until, status, goods_value, distance)
		VALUES ('ewb-mine', 'trip-mine', 'EWB-MINE-1', '2026-08-19 08:05:00', '2026-08-22 23:59:59', 'active', 120000, 150)`)
	require.NoError(t, err)
	return app
}

func driverEWBRouter(app *App, userID string) *chi.Mux {
	r := chi.NewRouter()
	if userID == "" {
		r.Get("/api/v1/trips/{id}/ewaybill", app.EWayBill.GetForTripDriver)
		return r
	}
	r.With(
		withUserAndTenant(userID, "1", nil),
		middleware.RequirePermission(app.AuthSrv, "trips", "read"),
	).Get("/api/v1/trips/{id}/ewaybill", app.EWayBill.GetForTripDriver)
	return r
}

func getDriverEWB(t *testing.T, app *App, userID, tripID string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	driverEWBRouter(app, userID).ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/trips/"+tripID+"/ewaybill", nil))
	return w
}

func TestDriverEWayBill_RequiresAuth(t *testing.T) {
	app := newDriverEWBTestApp(t)
	assert.Equal(t, http.StatusUnauthorized, getDriverEWB(t, app, "", "trip-mine").Code)
}

func TestDriverEWayBill_OwnTrip(t *testing.T) {
	app := newDriverEWBTestApp(t)
	w := getDriverEWB(t, app, "drv-mine", "trip-mine")

	require.Equal(t, http.StatusOK, w.Code)
	var body map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	assert.Equal(t, "EWB-MINE-1", body["ewb_number"])
	assert.Equal(t, "trip-mine", body["trip_id"])
	assert.Equal(t, "active", body["status"])
}

func TestDriverEWayBill_OtherDriverTripIs404(t *testing.T) {
	app := newDriverEWBTestApp(t)
	assert.Equal(t, http.StatusNotFound, getDriverEWB(t, app, "drv-mine", "trip-other").Code,
		"another driver's trip must not be readable, and must not be distinguishable from a missing trip")
}

func TestDriverEWayBill_UnknownTripIs404(t *testing.T) {
	app := newDriverEWBTestApp(t)
	assert.Equal(t, http.StatusNotFound, getDriverEWB(t, app, "drv-mine", "trip-ghost").Code)
}

func TestDriverEWayBill_NoEWBIs404(t *testing.T) {
	app := newDriverEWBTestApp(t)
	assert.Equal(t, http.StatusNotFound, getDriverEWB(t, app, "drv-mine", "trip-no-ewb").Code)
}
