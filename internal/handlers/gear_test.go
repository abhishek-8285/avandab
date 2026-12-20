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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/gear"
	"transport-app/internal/shared"
)

func withGearSession(r *http.Request, userID, tenant string) *http.Request {
	ctx := context.WithValue(r.Context(), auth.ContextUser, &auth.SessionData{UserID: userID, Role: "admin"})
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenant))
	return r.WithContext(ctx)
}

func seedGearOrg(t *testing.T, db *sql.DB) (*gear.Service, string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-A','A','tenant-A'),('tenant-B','B','tenant-B')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity,
		 insurance_expiry, fitness_expiry, permit_expiry)
		VALUES ('veh-A','tenant-A','KA-01-HG-1001','HG-001','truck',15,date('now','+1 year'),date('now','+1 year'),date('now','+1 year')),
		       ('veh-B','tenant-B','MH-02-HG-2002','HG-002','truck',12,date('now','+1 year'),date('now','+1 year'),date('now','+1 year'))`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, license_number, license_expiry, status)
		VALUES ('drv-A','tenant-A','DRV-HA1','Ravi','Kumar','+919800000011','DL-HA-1',date('now','+2 year'),'available'),
		       ('drv-B','tenant-B','DRV-HB1','Sita','Devi','+919800000012','DL-HB-1',date('now','+2 year'),'available')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, email, password_hash, name, role_id, tenant_id) VALUES
		('user-A','gear-h-a@example.com','x','Gear Admin A',1,'tenant-A'),
		('user-B','gear-h-b@example.com','x','Gear Admin B',1,'tenant-B')`)
	require.NoError(t, err)

	svc := gear.NewService(gear.NewSQLRepository(db))
	ctx := context.Background()
	_, err = svc.UpsertVehicleProfile(ctx, "tenant-A", "veh-A", gear.ProfileInput{GearCount: 6})
	require.NoError(t, err)
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	rpm, speed := 3000.0, 40.0
	_, err = svc.IngestShifts(ctx, "tenant-A", []gear.ShiftInput{{
		VehicleID: "veh-A", DriverID: "drv-A", FromGear: 3, ToGear: 3,
		RPM: &rpm, SpeedKMH: &speed, ProviderMsgID: "handler-1", OccurredAt: at,
	}})
	require.NoError(t, err)
	flags, total, err := svc.ListFlags(ctx, "tenant-A", gear.FlagFilter{})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.NotEmpty(t, flags)
	return svc, flags[0].ID
}

func TestGearRoutes_RBAC(t *testing.T) {
	app := newTelemetryTestApp(t, denyAuthSvc{})
	gh := &GearHandlers{App: app}

	r := chi.NewRouter()
	r.Route("/gear", gh.Routes)
	gh.RegisterAPIRoutes(r)

	cases := []struct {
		name, method, path string
	}{
		{"dashboard", http.MethodGet, "/gear"},
		{"coach", http.MethodPost, "/gear/flags/f1/coach"},
		{"profile-form", http.MethodPost, "/gear/vehicles/v1/profile"},
		{"api-drivers", http.MethodGet, "/api/v1/gear/drivers"},
		{"api-daily", http.MethodGet, "/api/v1/gear/drivers/d1/daily"},
		{"api-flags", http.MethodGet, "/api/v1/gear/flags"},
		{"api-coach", http.MethodPost, "/api/v1/gear/flags/f1/coaching"},
		{"api-profile-get", http.MethodGet, "/api/v1/gear/vehicles/v1/profile"},
		{"api-profile-put", http.MethodPut, "/api/v1/gear/vehicles/v1/profile"},
		{"api-shifts", http.MethodPost, "/api/v1/gear/shifts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := withSession(httptest.NewRequest(tc.method, tc.path, nil), "viewer-1", "viewer")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, http.StatusForbidden, w.Code)
		})
	}
}

func TestGearRoutes_AnonymousRedirect(t *testing.T) {
	app := newTelemetryTestApp(t, denyAuthSvc{})
	gh := &GearHandlers{App: app}
	r := chi.NewRouter()
	r.Route("/gear", gh.Routes)

	req := httptest.NewRequest(http.MethodGet, "/gear", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login", w.Header().Get("Location"))
}

func TestGearDashboard_Renders(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	gh := &GearHandlers{App: app}
	seedGearOrg(t, db)

	r := chi.NewRouter()
	r.Route("/gear", gh.Routes)

	req := withGearSession(httptest.NewRequest(http.MethodGet, "/gear", nil), "user-A", "tenant-A")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Gear Usage")
	assert.Contains(t, w.Body.String(), "Coaching Queue")
}

func TestGearAPI_CrossTenant404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	gh := &GearHandlers{App: app}
	_, flagID := seedGearOrg(t, db)

	r := chi.NewRouter()
	gh.RegisterAPIRoutes(r)

	do := func(method, path, tenant, user, body string) *httptest.ResponseRecorder {
		var rd *bytes.Reader
		if body == "" {
			rd = bytes.NewReader(nil)
		} else {
			rd = bytes.NewReader([]byte(body))
		}
		req := httptest.NewRequest(method, path, rd)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req = withGearSession(req, user, tenant)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Owning tenant succeeds.
	assert.Equal(t, http.StatusOK, do(http.MethodGet, "/api/v1/gear/vehicles/veh-A/profile", "tenant-A", "user-A", "").Code)
	assert.Equal(t, http.StatusOK, do(http.MethodGet, "/api/v1/gear/drivers/drv-A/daily", "tenant-A", "user-A", "").Code)
	assert.Equal(t, http.StatusOK, do(http.MethodPost, "/api/v1/gear/flags/"+flagID+"/coaching", "tenant-A", "user-A",
		`{"action":"coach","notes":"debrief"}`).Code)

	// Another tenant gets 404 on every id-addressed surface.
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "/api/v1/gear/vehicles/veh-A/profile", "tenant-B", "user-B", "").Code)
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "/api/v1/gear/drivers/drv-A/daily", "tenant-B", "user-B", "").Code)
	assert.Equal(t, http.StatusNotFound, do(http.MethodPost, "/api/v1/gear/flags/"+flagID+"/coaching", "tenant-B", "user-B",
		`{"action":"coach","notes":"x"}`).Code)
	assert.Equal(t, http.StatusNotFound, do(http.MethodPost, "/api/v1/gear/shifts", "tenant-B", "user-B",
		`{"shifts":[{"vehicle_id":"veh-A","from_gear":1,"to_gear":2,"occurred_at":"2026-12-20T10:00:00Z"}]}`).Code)

	// And the other tenant's own object is not reachable from tenant-A.
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "/api/v1/gear/vehicles/veh-B/profile", "tenant-A", "user-A", "").Code)
}

func TestGearAPI_ProfileAndFlagList(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	gh := &GearHandlers{App: app}
	seedGearOrg(t, db)

	r := chi.NewRouter()
	gh.RegisterAPIRoutes(r)

	// Profile admin round-trip.
	req := withGearSession(httptest.NewRequest(http.MethodPut, "/api/v1/gear/vehicles/veh-A/profile",
		bytes.NewReader([]byte(`{"gear_count":8,"top_gear":7,"optimal_rpm_min":1100,"optimal_rpm_max":1900,"over_rev_rpm":2300}`))), "user-A", "tenant-A")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var prof gear.VehicleProfile
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &prof))
	assert.Equal(t, 8, prof.GearCount)
	assert.Equal(t, 7, prof.TopGearValue())

	// Flag list is tenant-scoped and carries the scorecard link fields.
	req = withGearSession(httptest.NewRequest(http.MethodGet, "/api/v1/gear/flags?status=open", nil), "user-A", "tenant-A")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var flags struct {
		Total int `json:"total"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &flags))
	assert.Equal(t, 1, flags.Total)

	// Malformed date filters are a 400, never a 500 from the DB cast.
	req = withGearSession(httptest.NewRequest(http.MethodGet, "/api/v1/gear/flags?from=not-a-date", nil), "user-A", "tenant-A")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}
