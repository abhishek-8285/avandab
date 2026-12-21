package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/events"
	"transport-app/internal/loadplan"
	"transport-app/internal/repository/sqlite"
	"transport-app/internal/service"
	"transport-app/internal/shared"
)

const (
	lpTripID    = "trip-la"
	lpVehicleID = "veh-la"
	lpPlanPath  = "/load-plans"
)

func setupLoadPlanTestApp(t *testing.T) (*App, *chi.Mux) {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	db := newReportsTestDB(t)
	repo := sqlite.NewRepository(db)
	bus := events.NewInMemoryBus()
	cfg := &config.Config{AppEnv: "testing", Port: "8080", ExportMaxRows: 50000}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	services := service.NewServices(repo, cfg, logger, bus)

	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:trips:read":   true,
		"writer-user:trips:read":   true,
		"writer-user:trips:update": true,
		"viewer-user:trips:read":   false,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)

	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc, Services: services}
	h := NewLoadPlanHandlers(app)

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(req.Header.Get("X-Test-Tenant")))
			if userID := req.Header.Get("X-Test-User"); userID != "" {
				ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: "admin"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route(lpPlanPath, h.Routes)

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, fuel_type, status)
		VALUES ($1,'tenant-a','MH12AA0001','LA-1','truck',15000,'diesel','available')`, lpVehicleID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO routes (id, tenant_id, source, destination, distance, estimated_hours, standard_fare)
		VALUES ('rt-la','tenant-a','Pune','Mumbai',150,3,9000)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO trips (id, tenant_id, trip_number, vehicle_id, route_id, departure_time, status)
		VALUES ($1,'tenant-a','TRIP-LA',$2,'rt-la',$3,'draft')`, lpTripID, lpVehicleID, "2026-12-21T08:00:00Z")
	require.NoError(t, err)
	for i, row := range []struct {
		typ  string
		name string
	}{{"pickup", "Origin"}, {"drop", "Drop A"}, {"drop", "Drop B"}} {
		_, err = db.Exec(`INSERT INTO trip_stops (id, tenant_id, trip_id, stop_sequence, stop_type, location_name, address)
			VALUES ($1,'tenant-a',$2,$3,$4,$5,$5)`, row.name+"-stop", lpTripID, i+1, row.typ, row.name)
		require.NoError(t, err)
	}
	_, err = db.Exec(`INSERT INTO vehicle_load_profiles
		(vehicle_id, tenant_id, cargo_length_mm, cargo_width_mm, cargo_height_mm, payload_capacity_kg)
		VALUES ($1,'tenant-a',6000,2400,2600,5000)`, lpVehicleID)
	require.NoError(t, err)
	return app, r
}

func lpDo(r http.Handler, method, path, tenant, user, contentType, body string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("X-Test-Tenant", tenant)
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func lpForm(r http.Handler, method, path, tenant, user string, form url.Values) *httptest.ResponseRecorder {
	return lpDo(r, method, path, tenant, user, "application/x-www-form-urlencoded", form.Encode())
}

func createLoadPlan(t *testing.T, app *App, tenant string) *loadplan.Plan {
	t.Helper()
	plan, err := loadplan.NewService(app.DB).CreatePlan(context.Background(), tenant, loadplan.CreatePlanInput{
		BayLengthMM: ptrFloat(6000), BayWidthMM: ptrFloat(2400), BayHeightMM: ptrFloat(2600), MaxPayloadKG: ptrFloat(5000),
	})
	require.NoError(t, err)
	return plan
}

func TestLoadPlanPages_RBACAndJSON(t *testing.T) {
	_, r := setupLoadPlanTestApp(t)

	rec := lpDo(r, http.MethodGet, lpPlanPath+"/", "tenant-a", "reader-user", "", "")
	assert.Equal(t, http.StatusOK, rec.Code)

	rec = lpDo(r, http.MethodGet, lpPlanPath+"/", "tenant-a", "viewer-user", "", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Read-only user cannot create.
	rec = lpForm(r, http.MethodPost, lpPlanPath+"/from-trip", "tenant-a", "reader-user", url.Values{"trip_id": {lpTripID}})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = lpForm(r, http.MethodPost, lpPlanPath+"/from-trip", "tenant-a", "writer-user", url.Values{"trip_id": {lpTripID}})
	require.Equal(t, http.StatusSeeOther, rec.Code)
	loc := rec.Header().Get("Location")
	require.True(t, strings.HasPrefix(loc, lpPlanPath+"/"))
	id := strings.TrimPrefix(loc, lpPlanPath+"/")

	rec = lpDo(r, http.MethodGet, lpPlanPath+"/"+id, "tenant-a", "reader-user", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Bay top view")
	assert.Contains(t, body, "Unload sequence")
	assert.Contains(t, body, "LP-")

	rec = lpDo(r, http.MethodGet, lpPlanPath+"/api/plans/"+id, "tenant-a", "reader-user", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var plan loadplan.Plan
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &plan))
	assert.Equal(t, id, plan.ID)
	assert.Equal(t, "tenant-a", plan.TenantID)

	rec = lpDo(r, http.MethodGet, lpPlanPath+"/"+id+"/sequence", "tenant-a", "reader-user", "", "")
	assert.Equal(t, http.StatusOK, rec.Code)

	rec = lpDo(r, http.MethodGet, lpPlanPath+"/api/plans", "tenant-a", "viewer-user", "", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestLoadPlanItems_HTMLAndJSON(t *testing.T) {
	app, r := setupLoadPlanTestApp(t)
	plan := createLoadPlan(t, app, "tenant-a")
	base := lpPlanPath + "/" + plan.ID

	form := url.Values{
		"source_type": {"MANUAL"}, "handling_unit_code": {"HU-1"},
		"length_mm": {"1000"}, "width_mm": {"1000"}, "height_mm": {"500"},
		"weight_kg": {"100"}, "rotation_deg": {"0"}, "stack_level": {"0"},
	}
	rec := lpForm(r, http.MethodPost, base+"/items", "tenant-a", "writer-user", form)
	require.Equal(t, http.StatusSeeOther, rec.Code)

	rec = lpDo(r, http.MethodGet, base, "tenant-a", "reader-user", "", "")
	assert.Contains(t, rec.Body.String(), "HU-1")

	rec = lpForm(r, http.MethodPost, base+"/items/bogus/place", "tenant-a", "writer-user", url.Values{"position_x_mm": {"10"}})
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// JSON add.
	body := `{"source_type":"MANUAL","handling_unit_code":"HU-2","length_mm":1000,"width_mm":1000,"height_mm":500,"position_x_mm":1000}`
	rec = lpDo(r, http.MethodPost, lpPlanPath+"/api/plans/"+plan.ID+"/items", "tenant-a", "writer-user", "application/json", body)
	require.Equal(t, http.StatusCreated, rec.Code)
	var item loadplan.Item
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &item))
	assert.Equal(t, "HU-2", item.HandlingUnitCode)
	assert.Equal(t, 1000.0, item.PositionXMM)

	// Overlapping JSON add is a validation failure.
	body = `{"source_type":"MANUAL","handling_unit_code":"HU-3","length_mm":500,"width_mm":500,"height_mm":500,"position_x_mm":1200}`
	rec = lpDo(r, http.MethodPost, lpPlanPath+"/api/plans/"+plan.ID+"/items", "tenant-a", "writer-user", "application/json", body)
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	assert.Contains(t, rec.Body.String(), "overlaps")

	// JSON place and remove.
	rec = lpDo(r, http.MethodPost, lpPlanPath+"/api/plans/"+plan.ID+"/items/"+item.ID+"/place", "tenant-a", "writer-user", "application/json", `{"position_x_mm":0,"position_y_mm":1200}`)
	require.Equal(t, http.StatusOK, rec.Code)
	rec = lpDo(r, http.MethodDelete, lpPlanPath+"/api/plans/"+plan.ID+"/items/"+item.ID, "tenant-a", "writer-user", "", "")
	assert.Equal(t, http.StatusNoContent, rec.Code)

	// HTML remove.
	rec = lpForm(r, http.MethodPost, base+"/items/bogus/remove", "tenant-a", "writer-user", url.Values{})
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Lifecycle through the JSON twin.
	rec = lpDo(r, http.MethodPost, lpPlanPath+"/api/plans/"+plan.ID+"/status", "tenant-a", "writer-user", "application/json", `{"status":"PLANNING"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	rec = lpDo(r, http.MethodPost, lpPlanPath+"/api/plans/"+plan.ID+"/status", "tenant-a", "writer-user", "application/json", `{"status":"IN_TRANSIT"}`)
	assert.Equal(t, http.StatusConflict, rec.Code)
}

func TestLoadPlanCrossTenant404(t *testing.T) {
	app, r := setupLoadPlanTestApp(t)
	foreign := createLoadPlan(t, app, "tenant-b")
	base := lpPlanPath + "/" + foreign.ID

	for _, req := range []struct {
		method string
		path   string
		body   string
		ctype  string
	}{
		{http.MethodGet, base, "", ""},
		{http.MethodGet, lpPlanPath + "/api/plans/" + foreign.ID, "", ""},
		{http.MethodGet, base + "/sequence", "", ""},
		{http.MethodPost, base + "/items", "source_type=MANUAL&length_mm=10", "application/x-www-form-urlencoded"},
		{http.MethodPost, base + "/items/x/place", "position_x_mm=1", "application/x-www-form-urlencoded"},
		{http.MethodPost, base + "/items/x/remove", "", "application/x-www-form-urlencoded"},
		{http.MethodPost, base + "/status", "status=PLANNING", "application/x-www-form-urlencoded"},
	} {
		rec := lpDo(r, req.method, req.path, "tenant-a", "writer-user", req.ctype, req.body)
		assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s", req.method, req.path)
	}

	// Owner still sees it.
	rec := lpDo(r, http.MethodGet, base, "tenant-b", "writer-user", "", "")
	assert.Equal(t, http.StatusOK, rec.Code)
}
