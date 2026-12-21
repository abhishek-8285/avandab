package handlers

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
	"transport-app/internal/simtracking"
)

type simAllowAuthSvc struct{}

func (simAllowAuthSvc) Can(userID, resource, action string) bool { return true }
func (simAllowAuthSvc) Reload() error                            { return nil }
func (simAllowAuthSvc) AddRoleForUser(userID, role string) error { return nil }
func (simAllowAuthSvc) DeleteRolesForUser(userID string) error   { return nil }

type simDenyAuthSvc struct{}

func (simDenyAuthSvc) Can(userID, resource, action string) bool { return false }
func (simDenyAuthSvc) Reload() error                            { return nil }
func (simDenyAuthSvc) AddRoleForUser(userID, role string) error { return nil }
func (simDenyAuthSvc) DeleteRolesForUser(userID string) error   { return nil }

func newSimHandlerDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_sim_h_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)

	migrationsDir := "../../db/migrations"
	if _, err := os.Stat(migrationsDir); os.IsNotExist(err) {
		for _, cand := range []string{"db/migrations", "../db/migrations", "../../db/migrations"} {
			if _, err := os.Stat(cand); err == nil {
				migrationsDir = cand
				break
			}
		}
	}
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, migrationsDir))

	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('t-h-a', 'Handler A', 't-h-a'), ('t-h-b', 'Handler B', 't-h-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity,
		 insurance_expiry, fitness_expiry, permit_expiry, current_mileage)
		VALUES
		('veh-h-a', 't-h-a', 'KA-01-H-A', 'H-A', 'truck', 15,
		 date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), 100),
		('veh-h-b', 't-h-b', 'KA-01-H-B', 'H-B', 'truck', 15,
		 date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), 100)`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newSimHandlerApp(t *testing.T, db *sql.DB, authSrv auth.AuthorizationService) *App {
	t.Helper()
	return &App{DB: db, AuthSrv: authSrv}
}

// simSession injects the authenticated user + tenant the middleware would set.
func simSession(r *http.Request, tenant string) *http.Request {
	ctx := context.WithValue(r.Context(), auth.ContextUser, &auth.SessionData{UserID: "sim-user", Role: "admin"})
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenant))
	return r.WithContext(ctx)
}

func mountSimWeb(h *SimTrackingHandlers) http.Handler {
	r := chi.NewRouter()
	r.Route("/sim-tracking", h.Routes)
	return r
}

func mountSimAPI(h *SimTrackingHandlers) http.Handler {
	r := chi.NewRouter()
	h.RegisterAPIRoutes(r)
	return r
}

// TestSimRoutes_RBAC: deny-all callers are refused on both web and JSON
// surfaces; the ingest endpoint is bearer-auth only (like telemetry sync).
func TestSimRoutes_RBAC(t *testing.T) {
	db := newSimHandlerDB(t)
	h := NewSimTrackingHandlers(newSimHandlerApp(t, db, simDenyAuthSvc{}), db)

	web := mountSimWeb(h)
	req := simSession(httptest.NewRequest(http.MethodGet, "/sim-tracking", nil), "t-h-a")
	w := httptest.NewRecorder()
	web.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	api := mountSimAPI(h)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/telemetry/sim/latest"},
		{http.MethodGet, "/api/v1/telemetry/sim/stale"},
		{http.MethodGet, "/api/v1/telemetry/sim/devices"},
		{http.MethodPost, "/api/v1/telemetry/sim/devices"},
	} {
		req := simSession(httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`)), "t-h-a")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s %s", tc.method, tc.path)
	}
}

// TestSimRoutes_CrossTenant404: a tenant-B device id is a 404 for tenant A.
func TestSimRoutes_CrossTenant404(t *testing.T) {
	db := newSimHandlerDB(t)
	h := NewSimTrackingHandlers(newSimHandlerApp(t, db, simAllowAuthSvc{}), db)

	svc := simtracking.NewService(simtracking.NewSQLRepository(db))
	bDev, err := svc.CreateDevice(context.Background(), "t-h-b", simtracking.DeviceInput{
		MSISDN: "+919811111111", VehicleID: "veh-h-b", Status: simtracking.StatusActive,
	})
	require.NoError(t, err)

	api := mountSimAPI(h)
	req := simSession(httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/sim/devices/"+bDev.ID, nil), "t-h-a")
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Same tenant still reads it.
	req = simSession(httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/sim/devices/"+bDev.ID, nil), "t-h-b")
	w = httptest.NewRecorder()
	api.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

// TestSimIngestAPI: bearer-auth ingest is idempotent and feeds the latest map.
func TestSimIngestAPI(t *testing.T) {
	db := newSimHandlerDB(t)
	h := NewSimTrackingHandlers(newSimHandlerApp(t, db, simAllowAuthSvc{}), db)
	svc := simtracking.NewService(simtracking.NewSQLRepository(db))
	_, err := svc.CreateDevice(context.Background(), "t-h-a", simtracking.DeviceInput{
		MSISDN: "+919822222222", VehicleID: "veh-h-a", Status: simtracking.StatusActive,
	})
	require.NoError(t, err)

	api := mountSimAPI(h)
	body := `{"msisdn":"+919822222222","source":"cell_tower","latitude":12.97,"longitude":77.59,` +
		`"accuracy_m":900,"provider_msg_id":"pm-1","observed_at":"` + time.Now().UTC().Format(time.RFC3339) + `"}`
	for i, wantDup := range []string{"false", "true"} {
		req := simSession(httptest.NewRequest(http.MethodPost, "/api/v1/telemetry/sim/positions", strings.NewReader(body)), "t-h-a")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "attempt %d: %s", i, w.Body.String())
		assert.Contains(t, w.Body.String(), `"duplicate":`+wantDup)
		assert.Contains(t, w.Body.String(), `"low_accuracy":true`)
	}

	req := simSession(httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/sim/latest", nil), "t-h-a")
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"vehicle_id":"veh-h-a"`)
	assert.Contains(t, w.Body.String(), `"accuracy_m":900`)

	// No tenant in context: ingest fails closed.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/telemetry/sim/positions", strings.NewReader(body))
	w = httptest.NewRecorder()
	api.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// TestSimDeviceAPI_CRUD: create/list/update/delete over the JSON surface.
func TestSimDeviceAPI_CRUD(t *testing.T) {
	db := newSimHandlerDB(t)
	h := NewSimTrackingHandlers(newSimHandlerApp(t, db, simAllowAuthSvc{}), db)
	api := mountSimAPI(h)

	req := simSession(httptest.NewRequest(http.MethodPost, "/api/v1/telemetry/sim/devices",
		strings.NewReader(`{"msisdn":"+919833333333","vehicle_id":"veh-h-a","status":"active"}`)), "t-h-a")
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	var devices []simtracking.Device
	req = simSession(httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/sim/devices", nil), "t-h-a")
	w = httptest.NewRecorder()
	api.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `"+919833333333"`)
	_ = devices

	id := "missing"
	db.QueryRow(`SELECT id FROM sim_tracking_devices WHERE msisdn = '+919833333333'`).Scan(&id)
	req = simSession(httptest.NewRequest(http.MethodDelete, "/api/v1/telemetry/sim/devices/"+id, nil), "t-h-a")
	w = httptest.NewRecorder()
	api.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNoContent, w.Code)

	req = simSession(httptest.NewRequest(http.MethodGet, "/api/v1/telemetry/sim/devices/"+id, nil), "t-h-a")
	w = httptest.NewRecorder()
	api.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// TestSimPage_Renders: the registry template parses and renders with the
// layout (catches template/func mistakes that JSON tests never touch).
func TestSimPage_Renders(t *testing.T) {
	db := newSimHandlerDB(t)
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	tmpl, err := parseTemplates(simAllowAuthSvc{})
	require.NoError(t, err)
	app := &App{DB: db, AuthSrv: simAllowAuthSvc{}, Templates: tmpl}
	h := NewSimTrackingHandlers(app, db)

	r := chi.NewRouter()
	r.Route("/sim-tracking", h.Routes)
	req := simSession(httptest.NewRequest(http.MethodGet, "/sim-tracking", nil), "t-h-a")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "SIM Tracking")
	assert.Contains(t, w.Body.String(), "LBS")
}

// SIM ingest is not open to every tenant principal: the bearer must carry
// telemetry update (the SIM registry has no per-device secret).
func TestSimIngestRequiresTelemetryUpdate(t *testing.T) {
	db := newSimHandlerDB(t)
	h := NewSimTrackingHandlers(newSimHandlerApp(t, db, simDenyAuthSvc{}), db)
	api := mountSimAPI(h)

	body := `{"device_id":"dev-x","source":"cell_tower","latitude":12.97,"longitude":77.59}`
	req := simSession(httptest.NewRequest(http.MethodPost, "/api/v1/telemetry/sim/positions", strings.NewReader(body)), "t-h-a")
	w := httptest.NewRecorder()
	api.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}
