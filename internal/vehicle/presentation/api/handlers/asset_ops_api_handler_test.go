package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
	"transport-app/internal/shared/clock"
	"transport-app/internal/shared/id"
	"transport-app/internal/shared/uow"
	"transport-app/internal/vehicle/application"
	"transport-app/internal/vehicle/domain/assetops"
	vehiclesql "transport-app/internal/vehicle/infrastructure/persistence/sql"
)

// denyAuthSvc reuses the always-allow stub but denies every permission.
type denyAuthSvc struct{ stubAuthSvc }

func (denyAuthSvc) Can(string, string, string) bool { return false }

const assetOpsAPITestSchema = `
CREATE TABLE vehicle_ops_profiles (
    vehicle_id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL,
    asset_class TEXT NOT NULL DEFAULT 'prime_mover', asset_subtype TEXT,
    engine_hours REAL NOT NULL DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE trailer_couplings (
    id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, trailer_id TEXT NOT NULL, prime_mover_id TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'coupled' CHECK (status IN ('coupled','uncoupled')),
    coupled_at DATETIME NOT NULL, uncoupled_at DATETIME,
    prime_mover_odometer_km REAL, trailer_odometer_km REAL, uncoupled_odometer_km REAL,
    remarks TEXT NOT NULL DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX idx_trailer_couplings_active_trailer ON trailer_couplings(trailer_id) WHERE status = 'coupled';
CREATE UNIQUE INDEX idx_trailer_couplings_active_tractor ON trailer_couplings(prime_mover_id) WHERE status = 'coupled';
CREATE TABLE equipment_site_assignments (
    id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, machine_id TEXT NOT NULL, facility_id TEXT,
    site_label TEXT NOT NULL DEFAULT '', active_from DATETIME NOT NULL, active_to DATETIME,
    assigned_by TEXT, notes TEXT NOT NULL DEFAULT '', created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE engine_runtime_sessions (
    id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, machine_id TEXT NOT NULL, driver_id TEXT, facility_id TEXT,
    engine_on_at DATETIME NOT NULL, engine_off_at DATETIME,
    engine_hours REAL NOT NULL DEFAULT 0 CHECK (engine_hours >= 0),
    idle_hours REAL NOT NULL DEFAULT 0 CHECK (idle_hours >= 0),
    fuel_consumed_litres REAL NOT NULL DEFAULT 0 CHECK (fuel_consumed_litres >= 0),
    source TEXT NOT NULL DEFAULT 'telemetry',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    CHECK (idle_hours <= engine_hours)
);
CREATE UNIQUE INDEX idx_engine_runtime_open_machine ON engine_runtime_sessions(machine_id) WHERE engine_off_at IS NULL;
CREATE TABLE maintenance_plans (
    id TEXT PRIMARY KEY, tenant_id TEXT NOT NULL, vehicle_id TEXT NOT NULL,
    plan_number TEXT NOT NULL, service_type TEXT NOT NULL,
    cycle_interval_hours REAL, last_scheduled_hours REAL, next_due_hours REAL,
    call_horizon_percent REAL DEFAULT 100, status TEXT NOT NULL DEFAULT 'active', updated_at DATETIME
);
`

func newAssetOpsTestAPI(t *testing.T, authSvc auth.AuthorizationService) (*AssetOpsAPIHandler, *application.AssetOpsService, *sql.DB) {
	t.Helper()
	dbConn := newAPITestDB(t)
	_, err := dbConn.Exec(assetOpsAPITestSchema)
	require.NoError(t, err)

	unitOfWork := uow.NewSQLUnitOfWork(dbConn)
	clockImpl := clock.NewRealClock()
	idGen := id.NewUUIDGenerator()
	create := application.NewCreateVehicleUseCase(unitOfWork, idGen, clockImpl)
	update := application.NewUpdateVehicleUseCase(unitOfWork, clockImpl)
	del := application.NewDeleteVehicleUseCase(unitOfWork, clockImpl)
	get := application.NewGetVehicleUseCase(unitOfWork)
	svc := application.NewAssetOpsService(vehiclesql.NewAssetOpsRepository(dbConn), create, update, del, get, idGen, clockImpl)
	return NewAssetOpsAPIHandler(svc, authSvc), svc, dbConn
}

func assetAPIRequest(t *testing.T, router http.Handler, method, target string, body any, tenant string, user *auth.SessionData) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
	if user != nil {
		ctx = context.WithValue(ctx, auth.ContextUser, user)
	}
	req = req.WithContext(ctx)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func mustRegisterAsset(t *testing.T, svc *application.AssetOpsService, tenant shared.TenantID, class assetops.AssetClass, reg string, odo float64) string {
	t.Helper()
	id, err := svc.RegisterAsset(context.Background(), application.RegisterAssetCommand{
		TenantID:           tenant,
		Class:              class,
		RegistrationNumber: reg,
		VehicleNumber:      "V-" + reg,
		VehicleType:        "truck",
		FuelType:           "diesel",
		InsuranceExpiry:    time.Now().AddDate(1, 0, 0),
		FitnessExpiry:      time.Now().AddDate(1, 0, 0),
		PermitExpiry:       time.Now().AddDate(1, 0, 0),
		Odometer:           odo,
	})
	require.NoError(t, err)
	return id
}

func newAssetRouter(h *AssetOpsAPIHandler) *chi.Mux {
	r := chi.NewRouter()
	h.Register(r)
	return r
}

func TestAssetOpsAPI_RBAC(t *testing.T) {
	h, _, _ := newAssetOpsTestAPI(t, denyAuthSvc{})
	router := newAssetRouter(h)
	user := &auth.SessionData{UserID: "u1", Role: "driver"}

	w := assetAPIRequest(t, router, http.MethodGet, "/api/v1/trailers", nil, "t1", user)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/trailers", nil, "t1", nil)
	require.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestAssetOpsAPI_TrailerLifecycle(t *testing.T) {
	h, svc, _ := newAssetOpsTestAPI(t, stubAuthSvc{})
	router := newAssetRouter(h)
	user := &auth.SessionData{UserID: "u1", Role: "admin"}

	tractorID := mustRegisterAsset(t, svc, "t1", assetops.AssetClassPrimeMover, "TRAC-1", 1000)

	// Registry create.
	w := assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers", map[string]any{
		"registration_number": "TRL-1", "vehicle_number": "V-TRL-1", "vehicle_type": "truck",
		"fuel_type": "diesel", "insurance_expiry": futureDateStr(), "fitness_expiry": futureDateStr(),
		"permit_expiry": futureDateStr(), "odometer": 0,
	}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	trailerID := created["id"]
	require.NotEmpty(t, trailerID)

	// Registry list + get.
	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/trailers?limit=10", nil, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Equal(t, float64(1), list["total"])

	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/trailers/"+trailerID, nil, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Registry update.
	w = assetAPIRequest(t, router, http.MethodPut, "/api/v1/trailers/"+trailerID, map[string]any{
		"status": "maintenance", "asset_subtype": "flatbed",
	}, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Couple.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers/"+trailerID+"/couple", map[string]any{
		"prime_mover_id": tractorID, "remarks": "trip 1",
	}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	// Coupling invariants: same trailer twice, same tractor with another trailer.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers/"+trailerID+"/couple", map[string]any{
		"prime_mover_id": tractorID,
	}, "t1", user)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers", map[string]any{
		"registration_number": "TRL-2", "vehicle_number": "V-TRL-2", "vehicle_type": "truck",
		"fuel_type": "diesel", "insurance_expiry": futureDateStr(), "fitness_expiry": futureDateStr(),
		"permit_expiry": futureDateStr(),
	}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created2 map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created2))
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers/"+created2["id"]+"/couple", map[string]any{
		"prime_mover_id": tractorID,
	}, "t1", user)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// Non-trailer id as trailer is rejected.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers/"+tractorID+"/couple", map[string]any{
		"prime_mover_id": trailerID,
	}, "t1", user)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Uncouple accumulates 250km (1000 -> 1250 on the tractor).
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers/"+trailerID+"/uncouple", map[string]any{
		"odometer_km": 1250,
	}, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var un map[string]float64
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &un))
	require.Equal(t, 250.0, un["trailer_odometer_km"])

	// Coupling history is listed and blocks delete.
	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/trailers/"+trailerID+"/couplings", nil, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var history []map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &history))
	require.Len(t, history, 1)

	w = assetAPIRequest(t, router, http.MethodDelete, "/api/v1/trailers/"+trailerID, nil, "t1", user)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// A trailer without history deletes cleanly.
	w = assetAPIRequest(t, router, http.MethodDelete, "/api/v1/trailers/"+created2["id"], nil, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/trailers/"+created2["id"], nil, "t1", user)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestAssetOpsAPI_TenantIsolation(t *testing.T) {
	h, svc, _ := newAssetOpsTestAPI(t, stubAuthSvc{})
	router := newAssetRouter(h)
	user := &auth.SessionData{UserID: "u1", Role: "admin"}

	trailerID := mustRegisterAsset(t, svc, "t1", assetops.AssetClassTrailer, "TRL-ISO", 0)

	// Another tenant cannot read, couple to, or uncouple the asset: always 404.
	w := assetAPIRequest(t, router, http.MethodGet, "/api/v1/trailers/"+trailerID, nil, "t2", user)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	otherTractor := mustRegisterAsset(t, svc, "t2", assetops.AssetClassPrimeMover, "TRAC-OTHER", 500)
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/trailers/"+trailerID+"/couple", map[string]any{
		"prime_mover_id": otherTractor,
	}, "t2", user)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestAssetOpsAPI_MachineryLifecycle(t *testing.T) {
	h, _, dbConn := newAssetOpsTestAPI(t, stubAuthSvc{})
	router := newAssetRouter(h)
	user := &auth.SessionData{UserID: "u1", Role: "admin"}

	// Registry create rejects unknown subtypes.
	w := assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery", map[string]any{
		"registration_number": "EXC-0", "vehicle_number": "V-EXC-0", "vehicle_type": "truck",
		"fuel_type": "diesel", "insurance_expiry": futureDateStr(), "fitness_expiry": futureDateStr(),
		"permit_expiry": futureDateStr(), "asset_subtype": "bulldozer",
	}, "t1", user)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery", map[string]any{
		"registration_number": "EXC-1", "vehicle_number": "V-EXC-1", "vehicle_type": "truck",
		"fuel_type": "diesel", "insurance_expiry": futureDateStr(), "fitness_expiry": futureDateStr(),
		"permit_expiry": futureDateStr(), "asset_subtype": "excavator",
	}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	machineID := created["id"]

	// One active site: a second assignment closes the first.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/site-assignment", map[string]any{"site_label": "Site A"}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/site-assignment", map[string]any{"site_label": "Site B"}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/machinery/"+machineID+"/site-assignment", nil, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Site B")
	var activeSites int
	require.NoError(t, dbConn.QueryRow(`SELECT COUNT(*) FROM equipment_site_assignments WHERE machine_id=$1 AND active_to IS NULL`, machineID).Scan(&activeSites))
	require.Equal(t, 1, activeSites)

	// One open session per machine.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-sessions/start", map[string]any{"source": "manual"}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-sessions/start", map[string]any{}, "t1", user)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// Hour delta from the meter: 0 -> 10.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-sessions/close", map[string]any{
		"engine_hours_reading": 10, "idle_hours": 2, "fuel_consumed_litres": 5,
	}, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var closed map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &closed))
	require.Equal(t, float64(10), closed["EngineHoursDelta"])

	// Closing again has no open session.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-sessions/close", map[string]any{"engine_hours_reading": 12}, "t1", user)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// Meter update is monotonic.
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-hours", map[string]any{"engine_hours": 40}, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-hours", map[string]any{"engine_hours": 35}, "t1", user)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Idle may never exceed the booked engine delta (meter 40 -> 45 = 5).
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-sessions/start", map[string]any{}, "t1", user)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-sessions/close", map[string]any{
		"engine_hours_reading": 45, "idle_hours": 6,
	}, "t1", user)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/engine-sessions/close", map[string]any{
		"engine_hours_reading": 50, "idle_hours": 1, "fuel_consumed_litres": 8,
	}, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Hour-based maintenance projection hooks maintenance_plans.
	_, err := dbConn.Exec(`INSERT INTO maintenance_plans (id, tenant_id, vehicle_id, plan_number, service_type, cycle_interval_hours, last_scheduled_hours, call_horizon_percent)
		VALUES ('mp1','t1',$1,'MP-1','oil_change',250,0,100)`, machineID)
	require.NoError(t, err)
	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/machinery/"+machineID+"/maintenance-due?hours=250", nil, "t1", user)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var due map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &due))
	plans := due["plans"].([]any)
	require.Len(t, plans, 1)
	require.Equal(t, true, plans[0].(map[string]any)["Due"])

	// Cross-tenant machinery is a 404 everywhere.
	w = assetAPIRequest(t, router, http.MethodGet, "/api/v1/machinery/"+machineID, nil, "t2", user)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = assetAPIRequest(t, router, http.MethodPost, "/api/v1/machinery/"+machineID+"/site-assignment", map[string]any{"site_label": "X"}, "t2", user)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}
