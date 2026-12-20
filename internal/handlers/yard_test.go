package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/shared"
)

func setupYardTestApp(t *testing.T) (*App, *chi.Mux) {
	t.Helper()
	db := newReportsTestDB(t)
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"yard-admin:facilities:read":  true,
		"yard-admin:facilities:write": true,
		"yard-reader:facilities:read": true,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)

	app := &App{
		DB:        db,
		Config:    &config.Config{AppEnv: "testing"},
		Templates: tmpl,
		AuthSrv:   authSvc,
	}
	app.Yard = NewYardHandlers(app)

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			tenant := req.Header.Get("X-Test-Tenant")
			if tenant == "" {
				tenant = "tenant-a"
			}
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			if u := req.Header.Get("X-Test-User"); u != "" {
				ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: u, Role: "admin"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	app.Yard.RegisterAPIRoutes(r)
	r.Route("/yard", app.Yard.Routes)
	return app, r
}

func seedYardHandlerData(t *testing.T, app *App) {
	t.Helper()
	_, err := app.DB.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Alpha', 'alpha'), ('tenant-b', 'Beta', 'beta')`)
	require.NoError(t, err)
	_, err = app.DB.Exec(`INSERT INTO facilities (id, tenant_id, facility_code, name, facility_type) VALUES
		('fac-a', 'tenant-a', 'FAC-A', 'Alpha Yard', 'depot'),
		('fac-b', 'tenant-b', 'FAC-B', 'Beta Yard', 'depot')`)
	require.NoError(t, err)
	_, err = app.DB.Exec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity) VALUES
		('veh-a', 'tenant-a', 'MH12AA0001', 'V1', 'truck', 1000),
		('veh-b', 'tenant-b', 'KA01BB0001', 'VB', 'truck', 1000)`)
	require.NoError(t, err)
}

func doYard(t *testing.T, h http.Handler, method, target, user, tenant string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if tenant != "" {
		req.Header.Set("X-Test-Tenant", tenant)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestYardAPI_RBAC(t *testing.T) {
	app, r := setupYardTestApp(t)
	seedYardHandlerData(t, app)

	assert.Equal(t, http.StatusUnauthorized, doYard(t, r, http.MethodGet, "/api/v1/yard/board", "", "", nil).Code,
		"no session must not read the board")
	assert.Equal(t, http.StatusOK, doYard(t, r, http.MethodGet, "/api/v1/yard/board", "yard-reader", "", nil).Code)

	gateIn := map[string]any{"facility_id": "fac-a", "vehicle_id": "veh-a"}
	assert.Equal(t, http.StatusForbidden, doYard(t, r, http.MethodPost, "/api/v1/yard/visits", "yard-reader", "", gateIn).Code,
		"facilities:read must not open a gate visit")
	assert.Equal(t, http.StatusCreated, doYard(t, r, http.MethodPost, "/api/v1/yard/visits", "yard-admin", "", gateIn).Code)
}

func TestYardAPI_CrossTenantIsolation(t *testing.T) {
	app, r := setupYardTestApp(t)
	seedYardHandlerData(t, app)

	rec := doYard(t, r, http.MethodPost, "/api/v1/yard/visits", "yard-admin", "tenant-a",
		map[string]any{"facility_id": "fac-a", "vehicle_id": "veh-a"})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var visitResp struct {
		Visit struct {
			ID string `json:"id"`
		} `json:"visit"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&visitResp))
	visitID := visitResp.Visit.ID
	require.NotEmpty(t, visitID)

	// tenant-b's board is blind to tenant-a's visit.
	boardRec := doYard(t, r, http.MethodGet, "/api/v1/yard/board", "yard-admin", "tenant-b", nil)
	require.Equal(t, http.StatusOK, boardRec.Code)
	var boardResp struct {
		Board struct {
			Visits []any `json:"visits"`
		} `json:"board"`
	}
	require.NoError(t, json.NewDecoder(boardRec.Body).Decode(&boardResp))
	assert.Empty(t, boardResp.Board.Visits, "cross-tenant rows must never appear on the board")

	// Tenant-b cannot gate out tenant-a's visit, even knowing its id.
	assert.Equal(t, http.StatusNotFound, doYard(t, r, http.MethodPost, "/api/v1/yard/visits/"+visitID+"/gate-out",
		"yard-admin", "tenant-b", nil).Code)

	// Tenant-b cannot edit or delete tenant-a's slot.
	slotRec := doYard(t, r, http.MethodPost, "/api/v1/yard/slots", "yard-admin", "tenant-a",
		map[string]any{"facility_id": "fac-a", "slot_code": "P-01"})
	require.Equal(t, http.StatusCreated, slotRec.Code, slotRec.Body.String())
	var slotResp struct {
		Slot struct {
			ID string `json:"id"`
		} `json:"slot"`
	}
	require.NoError(t, json.NewDecoder(slotRec.Body).Decode(&slotResp))
	slotID := slotResp.Slot.ID

	assert.Equal(t, http.StatusNotFound, doYard(t, r, http.MethodPut, "/api/v1/yard/slots/"+slotID,
		"yard-admin", "tenant-b", map[string]any{"slot_code": "X", "slot_type": "PARKING", "status": "AVAILABLE"}).Code)
	assert.Equal(t, http.StatusNotFound, doYard(t, r, http.MethodDelete, "/api/v1/yard/slots/"+slotID,
		"yard-admin", "tenant-b", nil).Code)

	// Tenant-b cannot complete tenant-a's weigh ticket.
	weighRec := doYard(t, r, http.MethodPost, "/api/v1/yard/weigh-tickets", "yard-admin", "tenant-a",
		map[string]any{"facility_id": "fac-a", "vehicle_id": "veh-a", "gross_weight_kg": 1000, "tare_weight_kg": 200})
	require.Equal(t, http.StatusCreated, weighRec.Code, weighRec.Body.String())
	var weighResp struct {
		Ticket struct {
			ID string `json:"id"`
		} `json:"weigh_ticket"`
	}
	require.NoError(t, json.NewDecoder(weighRec.Body).Decode(&weighResp))

	assert.Equal(t, http.StatusNotFound, doYard(t, r, http.MethodPost, "/api/v1/yard/weigh-tickets/"+weighResp.Ticket.ID+"/complete",
		"yard-admin", "tenant-b", map[string]any{"gross_weight_kg": 1000, "tare_weight_kg": 200, "net_weight_kg": 800}).Code)
}

func TestYardAPI_WeighToleranceIs422(t *testing.T) {
	app, r := setupYardTestApp(t)
	seedYardHandlerData(t, app)

	rec := doYard(t, r, http.MethodPost, "/api/v1/yard/weigh-tickets", "yard-admin", "tenant-a",
		map[string]any{"facility_id": "fac-a", "vehicle_id": "veh-a", "gross_weight_kg": 1000, "tare_weight_kg": 200, "net_weight_kg": 850, "tolerance_kg": 10})
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
}

func TestYardWebBoard_RendersAndGuards(t *testing.T) {
	app, r := setupYardTestApp(t)
	seedYardHandlerData(t, app)

	page := doYard(t, r, http.MethodGet, "/yard", "yard-reader", "", nil)
	require.Equal(t, http.StatusOK, page.Code, page.Body.String())
	assert.Contains(t, page.Body.String(), "Yard Management")

	form := map[string]any{"facility_id": "fac-a", "vehicle_id": "veh-a"}
	assert.Equal(t, http.StatusForbidden, doYard(t, r, http.MethodPost, "/yard/gate-in", "yard-reader", "", form).Code)

	admin := doYard(t, r, http.MethodPost, "/yard/gate-in", "yard-admin", "", form)
	assert.Equal(t, http.StatusSeeOther, admin.Code)
	assert.Contains(t, admin.Header().Get("Location"), "/yard?")
}
