package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	dbmigr "transport-app/db"
	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

func newTestRouteDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_route_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	migrations, err := fs.Sub(dbmigr.Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrations)
	require.NoError(t, err)
	_, err = provider.Up(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestRouteOptimize_MockProvider(t *testing.T) {
	db := newTestRouteDB(t)
	cfg := &config.Config{}
	cfg.Routing.Provider = "mock"
	cfg.Routing.OSRMURL = ""

	app := &App{
		Config:  cfg,
		DB:      db,
		AuthSrv: &optimizeMockAuth{can: true},
	}
	h := &RouteHandlers{App: app}

	ctx := shared.ContextWithTenantID(context.Background(), shared.DefaultTenant)
	sess := &auth.SessionData{UserID: "u-admin", Role: "admin", Name: "Admin"}
	ctx = context.WithValue(ctx, auth.ContextUser, sess)

	body := map[string]interface{}{
		"shipments": []map[string]interface{}{
			{"id": "s1", "latitude": 19.0760, "longitude": 72.8777},
			{"id": "s2", "latitude": 19.2183, "longitude": 72.9781},
		},
		"vehicles": []map[string]interface{}{
			{"id": "v1", "start_lat": 19.0760, "start_lng": 72.8777, "capacity": 100},
		},
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/routes/optimize", bytes.NewReader(b))
	req = req.WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()

	h.Optimize(rr, req)

	require.Equal(t, http.StatusAccepted, rr.Code, rr.Body.String())
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	require.NotEmpty(t, resp["job_id"])
	require.Equal(t, "completed", resp["status"])

	jobID := resp["job_id"].(string)
	var status string
	err := db.QueryRowContext(context.Background(), `SELECT status FROM route_optimization_jobs WHERE id=?`, jobID).Scan(&status)
	require.NoError(t, err)
	require.Equal(t, "completed", status)

	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/routes/optimize/jobs", nil)
	req3 = req3.WithContext(ctx)
	rr3 := httptest.NewRecorder()
	h.OptimizeJobs(rr3, req3)
	require.Equal(t, http.StatusOK, rr3.Code)
}

func TestRouteOptimize_Validation(t *testing.T) {
	db := newTestRouteDB(t)
	cfg := &config.Config{}
	cfg.Routing.Provider = "mock"
	app := &App{Config: cfg, DB: db, AuthSrv: &optimizeMockAuth{can: true}}
	h := &RouteHandlers{App: app}
	ctx := shared.ContextWithTenantID(context.Background(), shared.DefaultTenant)

	// Too many shipments
	shipments := make([]map[string]interface{}, 51)
	for i := range shipments {
		shipments[i] = map[string]interface{}{"id": fmt.Sprintf("s%d", i), "latitude": 19.0, "longitude": 72.0}
	}
	body := map[string]interface{}{
		"shipments": shipments,
		"vehicles":  []map[string]interface{}{{"id": "v1", "start_lat": 19.0, "start_lng": 72.0}},
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/routes/optimize", bytes.NewReader(b))
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	h.Optimize(rr, req)
	require.Equal(t, http.StatusBadRequest, rr.Code)
}

// insertTruckVehicle seeds the vehicle master + truck profile satellite.
func insertTruckVehicle(t *testing.T, db *sql.DB, tenantID string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, insurance_expiry, fitness_expiry, permit_expiry, status)
		VALUES ('v-truck', ?, 'REG-TRUCK', 'MH-TRUCK', 'truck', 100, '2030-01-01', '2030-01-01', '2030-01-01', 'available')`, tenantID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicle_truck_profiles (vehicle_id, tenant_id, vehicle_class, axle_count, height_m, weight_kg, length_m, hazmat_allowed)
		VALUES ('v-truck', ?, 'truck_3axle', 3, 4.2, 25000, 14.0, 0)`, tenantID)
	require.NoError(t, err)
}

func optimizeTruckRequest(t *testing.T, vehicleID string, class string) map[string]interface{} {
	t.Helper()
	body := map[string]interface{}{
		"shipments": []map[string]interface{}{
			{"id": "s1", "latitude": 19.0760, "longitude": 72.8777},
			{"id": "s2", "latitude": 19.2183, "longitude": 72.9781},
		},
		"vehicles": []map[string]interface{}{
			{"id": "v-truck", "start_lat": 19.0760, "start_lng": 72.8777, "capacity": 100},
		},
	}
	if vehicleID != "" {
		body["vehicle_id"] = vehicleID
	}
	if class != "" {
		body["vehicle_class"] = class
	}
	return body
}

func postOptimize(t *testing.T, h *RouteHandlers, ctx context.Context, body map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/routes/optimize", bytes.NewReader(b))
	req = req.WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.Optimize(rr, req)
	return rr
}

// A vehicle id from the master supplies class/axles/dimensions and the API
// returns the cost breakdown next to the sequence.
func TestRouteOptimize_TruckVehicleIDCostBreakdown(t *testing.T) {
	db := newTestRouteDB(t)
	insertTruckVehicle(t, db, string(shared.DefaultTenant))
	cfg := &config.Config{}
	cfg.Routing.Provider = "mock"
	h := &RouteHandlers{App: &App{Config: cfg, DB: db, AuthSrv: &optimizeMockAuth{can: true}}}

	ctx := shared.ContextWithTenantID(context.Background(), shared.DefaultTenant)
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u-admin", Role: "admin"})

	rr := postOptimize(t, h, ctx, optimizeTruckRequest(t, "v-truck", ""))
	require.Equal(t, http.StatusAccepted, rr.Code, rr.Body.String())

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	result := resp["result"].(map[string]interface{})
	routes := result["routes"].([]interface{})
	require.Len(t, routes, 1)
	cost := routes[0].(map[string]interface{})["cost"].(map[string]interface{})
	require.Equal(t, "truck_3axle", cost["vehicle_class"])
	require.Greater(t, cost["toll_cost"].(float64), 0.0)
	require.Greater(t, cost["fuel_cost"].(float64), 0.0)
	require.Greater(t, cost["penalty_cost"].(float64), 0.0, "4.2m vehicle over the 4m conservative envelope warns+penalises")
	warnings := result["warnings"].([]interface{})
	require.NotEmpty(t, warnings)

	// The job results view (polling endpoint) returns the same breakdown.
	jobID := resp["job_id"].(string)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("jobID", jobID)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/routes/optimize/jobs/"+jobID, nil)
	req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))
	rr2 := httptest.NewRecorder()
	h.OptimizeJobStatus(rr2, req)
	require.Equal(t, http.StatusOK, rr2.Code, rr2.Body.String())
	var job map[string]interface{}
	require.NoError(t, json.Unmarshal(rr2.Body.Bytes(), &job))
	jobResult := job["result"].(map[string]interface{})
	require.NotNil(t, jobResult["cost"])
	require.Greater(t, jobResult["cost"].(map[string]interface{})["total_cost"].(float64), 0.0)
	jobRouteCost := jobResult["routes"].([]interface{})[0].(map[string]interface{})["cost"].(map[string]interface{})
	require.Equal(t, "truck_3axle", jobRouteCost["vehicle_class"])
}

// A bare class applies to the request vehicle without a master lookup.
func TestRouteOptimize_VehicleClassOverride(t *testing.T) {
	db := newTestRouteDB(t)
	cfg := &config.Config{}
	cfg.Routing.Provider = "mock"
	h := &RouteHandlers{App: &App{Config: cfg, DB: db, AuthSrv: &optimizeMockAuth{can: true}}}
	ctx := shared.ContextWithTenantID(context.Background(), shared.DefaultTenant)
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u-admin", Role: "admin"})

	rr := postOptimize(t, h, ctx, optimizeTruckRequest(t, "", "trailer"))
	require.Equal(t, http.StatusAccepted, rr.Code, rr.Body.String())
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	result := resp["result"].(map[string]interface{})
	cost := result["routes"].([]interface{})[0].(map[string]interface{})["cost"].(map[string]interface{})
	require.Equal(t, "trailer", cost["vehicle_class"])
}

// A vehicle from another tenant is invisible: the request is rejected.
func TestRouteOptimize_VehicleTenantIsolation(t *testing.T) {
	db := newTestRouteDB(t)
	insertTruckVehicle(t, db, "2")
	cfg := &config.Config{}
	cfg.Routing.Provider = "mock"
	h := &RouteHandlers{App: &App{Config: cfg, DB: db, AuthSrv: &optimizeMockAuth{can: true}}}
	ctx := shared.ContextWithTenantID(context.Background(), shared.DefaultTenant)
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u-admin", Role: "admin"})

	rr := postOptimize(t, h, ctx, optimizeTruckRequest(t, "v-truck", ""))
	require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "vehicle not found")
}

// The optimize endpoint keeps its existing RBAC: no routes:create -> 403.
func TestRouteOptimize_RBAC(t *testing.T) {
	h := &RouteHandlers{App: &App{AuthSrv: &optimizeMockAuth{can: false}}}
	denied := middleware.ResourcePermission(h.AuthSrv, "routes", "create")(http.HandlerFunc(h.Optimize))

	ctx := shared.ContextWithTenantID(context.Background(), shared.DefaultTenant)
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u-viewer", Role: "viewer"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/routes/optimize", strings.NewReader(`{}`))
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	denied.ServeHTTP(rr, req)
	require.Equal(t, http.StatusForbidden, rr.Code)
}

type optimizeMockAuth struct {
	can bool
}

func (m *optimizeMockAuth) Can(userID, resource, action string) bool { return m.can }
func (m *optimizeMockAuth) Reload() error                            { return nil }
func (m *optimizeMockAuth) AddRoleForUser(userID, role string) error { return nil }
func (m *optimizeMockAuth) DeleteRolesForUser(userID string) error   { return nil }
