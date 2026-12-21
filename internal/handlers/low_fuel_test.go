package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/lowfuel"
	"transport-app/internal/shared"
)

func setupLowFuelTestApp(t *testing.T) (*App, *chi.Mux) {
	t.Helper()
	db := newReportsTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a','Tenant A','tenant-a'), ('tenant-b','Tenant B','tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, tank_capacity_litres, fuel_sensor_fitted)
		VALUES ('veh-1','tenant-a','REG-1','REG-1','truck',1000,100,1)`)
	require.NoError(t, err)

	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:alerts:read":   true,
		"writer-user:alerts:read":   true,
		"writer-user:alerts:create": true,
		"writer-user:alerts:update": true,
		"viewer-user:alerts:read":   false,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)
	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc}
	h := NewLowFuelHandlers(app)
	app.LowFuel = h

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
	r.Route("/low-fuel", h.Routes)
	return app, r
}

func lowFuelRequest(r http.Handler, method, path, tenant, user string, form url.Values) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("X-Test-Tenant", tenant)
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestLowFuelWeb_RBAC(t *testing.T) {
	_, r := setupLowFuelTestApp(t)

	rec := lowFuelRequest(r, http.MethodGet, "/low-fuel/", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Low Fuel Alerts")

	rec = lowFuelRequest(r, http.MethodGet, "/low-fuel/", "tenant-a", "viewer-user", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = lowFuelRequest(r, http.MethodPost, "/low-fuel/evaluate", "tenant-a", "reader-user",
		url.Values{"vehicle_id": {"veh-1"}, "level": {"19"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = lowFuelRequest(r, http.MethodPost, "/low-fuel/sweep", "tenant-a", "reader-user", url.Values{})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = lowFuelRequest(r, http.MethodPost, "/low-fuel/evaluate", "tenant-a", "writer-user",
		url.Values{"vehicle_id": {"veh-1"}, "level": {"19"}, "unit": {"percent"}})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"action"`)
}

func TestLowFuelVehicleDetail_CrossTenant404(t *testing.T) {
	app, r := setupLowFuelTestApp(t)
	_, err := app.LowFuel.svc().Evaluate(context.Background(), lowfuel.Sample{
		TenantID: "tenant-a", VehicleID: "veh-1", Level: 19, Unit: lowfuel.UnitPercent,
	})
	require.NoError(t, err)

	rec := lowFuelRequest(r, http.MethodGet, "/low-fuel/vehicles/veh-1", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "veh-1")

	rec = lowFuelRequest(r, http.MethodGet, "/low-fuel/vehicles/veh-1", "tenant-b", "reader-user", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), "veh-1")
}
