package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
	"transport-app/internal/shared/uow"
	"transport-app/internal/tat"
	"transport-app/internal/trip/application"
)

type tatAuth struct{ allow bool }

func (a *tatAuth) Can(string, string, string) bool { return a.allow }
func (a *tatAuth) Reload() error                   { return nil }
func (a *tatAuth) AddRoleForUser(string, string) error {
	return nil
}
func (a *tatAuth) DeleteRolesForUser(string) error { return nil }

// TestTripAPITAT_RBACAndCrossTenant404 proves the trip view carries the TAT
// forecast behind trips:read and that another tenant's trip is a 404.
func TestTripAPITAT_RBACAndCrossTenant404(t *testing.T) {
	db := newCloseTestDB(t)
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	mustExec := func(q string, args ...any) {
		t.Helper()
		_, err := db.Exec(q, args...)
		require.NoError(t, err)
	}
	mustExec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ('tenant-2','Test Tenant 2','tenant-2')`)
	mustExec(`INSERT INTO facilities (id, tenant_id, facility_code, name, facility_type)
		VALUES ('fac-1', 'tenant-1', 'FAC-1', 'Main Yard', 'depot')`)
	mustExec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity)
		VALUES ('veh-1', 'tenant-1', 'MH12AA0001', 'V1', 'truck', 1000)`)
	mustExec(`INSERT INTO trips
		(id, trip_number, route_id, vehicle_id, departure_time, status, tenant_id, gate_facility_id)
		VALUES ('trip-1', 'TRIP-1', 'r-1', 'veh-1', ?, 'started', 'tenant-1', 'fac-1')`,
		base.Format("2006-01-02 15:04:05"))
	for i, mins := range []int{60, 90, 120} {
		arrived := base.Add(time.Duration(i) * time.Hour)
		mustExec(`INSERT INTO trip_stops
			(id, tenant_id, trip_id, stop_sequence, stop_type, location_name, address, status, actual_arrival, actual_departure)
			VALUES (?, 'tenant-1', 'trip-1', ?, 'pickup', 'Dock', 'Addr', 'completed', ?, ?)`,
			fmt.Sprintf("stop-%d", i), i+1, arrived.Format("2006-01-02 15:04:05"),
			arrived.Add(time.Duration(mins)*time.Minute).Format("2006-01-02 15:04:05"))
	}
	mustExec(`INSERT INTO trip_stops
		(id, tenant_id, trip_id, stop_sequence, stop_type, location_name, address, status, planned_arrival)
		VALUES ('stop-next', 'tenant-1', 'trip-1', 9, 'pickup', 'Dock', 'Addr', 'pending', ?)`,
		base.Format("2006-01-02 15:04:05"))

	getTrip := application.NewGetTripUseCase(uow.NewSQLUnitOfWork(db))
	authSvc := &tatAuth{allow: true}
	h := NewAPITripHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		getTrip, nil, nil, authSvc).WithTAT(tat.NewService(db))

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			tenant := req.Header.Get("X-Test-Tenant")
			if tenant == "" {
				tenant = "tenant-1"
			}
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			if u := req.Header.Get("X-Test-User"); u != "" {
				ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: u, Role: "admin"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.Register(r)

	do := func(user, tenant, tripID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/trips/"+tripID, nil)
		if user != "" {
			req.Header.Set("X-Test-User", user)
		}
		req.Header.Set("X-Test-Tenant", tenant)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	assert.Equal(t, http.StatusUnauthorized, do("", "tenant-1", "trip-1").Code)

	authSvc.allow = false
	assert.Equal(t, http.StatusForbidden, do("viewer", "tenant-1", "trip-1").Code)

	authSvc.allow = true
	rec := do("viewer", "tenant-1", "trip-1")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body struct {
		ID  string `json:"id"`
		TAT *struct {
			TotalMinutes int `json:"total_minutes"`
			Stops        []struct {
				StopID     string `json:"stop_id"`
				Prediction struct {
					ExpectedMinutes int    `json:"expected_minutes"`
					Basis           string `json:"basis"`
					SampleCount     int    `json:"sample_count"`
				} `json:"prediction"`
			} `json:"stops"`
		} `json:"tat"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&body))
	assert.Equal(t, "trip-1", body.ID)
	require.NotNil(t, body.TAT)
	require.Len(t, body.TAT.Stops, 1)
	assert.Equal(t, "stop-next", body.TAT.Stops[0].StopID)
	assert.Equal(t, "bucket", body.TAT.Stops[0].Prediction.Basis)
	assert.Equal(t, 110, body.TAT.TotalMinutes)

	rec = do("viewer", "tenant-2", "trip-1")
	assert.Equal(t, http.StatusNotFound, rec.Code, "another tenant's trip must 404")
}
