package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
)

func seedSecondaryHandlerTrip(t *testing.T, h *TripHandlers, id, tenantID, parentID, legType string, sequence int) {
	t.Helper()
	if parentID == "" {
		_, err := h.DB.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, status, tenant_id)
			VALUES (?, ?, 'r-sec', '2026-09-15 08:00:00', 'assigned', ?)`, id, "TR-"+id, tenantID)
		require.NoError(t, err)
		return
	}
	_, err := h.DB.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, status, tenant_id, parent_trip_id, leg_type, leg_sequence)
		VALUES (?, ?, 'r-sec', '2026-09-15 09:00:00', 'assigned', ?, ?, ?, ?)`, id, "TR-"+id, tenantID, parentID, legType, sequence)
	require.NoError(t, err)
}

func secondaryHandler(t *testing.T, allowed map[string]bool) (*TripHandlers, chi.Router) {
	t.Helper()
	db := handlerTestDB(t)
	_, err := db.Exec(`INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id)
		VALUES ('r-sec', 'Hub', 'Spoke', 40, 2, 1000, '1')`)
	require.NoError(t, err)
	h := &TripHandlers{App: &App{DB: db, AuthSrv: &mockAuthSvc{allowed: allowed}}}
	r := chi.NewRouter()
	r.Route("/trips", h.Routes)
	return h, r
}

func secondaryRequest(r chi.Router, method, path, body, tenantID string, user *auth.SessionData) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenantID))
	if user != nil {
		ctx = context.WithValue(ctx, auth.ContextUser, user) //nolint:staticcheck // existing handler contract
	}
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestSecondaryLegRoutes_RBAC(t *testing.T) {
	_, r := secondaryHandler(t, map[string]bool{})
	user := &auth.SessionData{UserID: "u-1", Role: "manager"}

	// Authenticated but without trips:create -> 403.
	rec := secondaryRequest(r, http.MethodPost, "/trips/tr-any/legs", `{"route_id":"r-sec","leg_type":"feeder"}`, "1", user)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// No session -> redirect to login.
	rec = secondaryRequest(r, http.MethodPost, "/trips/tr-any/legs", `{"route_id":"r-sec"}`, "1", nil)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Contains(t, rec.Header().Get("Location"), "/login")
}

func TestSecondaryJobAnalytics_JSONRefreshAndRBAC(t *testing.T) {
	h, r := secondaryHandler(t, map[string]bool{
		"u-1:trips:read": true, "u-1:trips:update": true,
	})
	user := &auth.SessionData{UserID: "u-1", Role: "manager"}

	// One primary job and one feeder leg departed today.
	_, err := h.DB.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, status, tenant_id, estimated_margin)
		VALUES ('tr-today','TR-TODAY','r-sec',datetime('now'),'completed','1',250)`)
	require.NoError(t, err)
	_, err = h.DB.Exec(`INSERT INTO trips (id, trip_number, route_id, departure_time, status, tenant_id, parent_trip_id, leg_type, leg_sequence)
		VALUES ('tr-today-leg','TR-TODAY-LEG','r-sec',datetime('now'),'assigned','1','tr-today','feeder',1)`)
	require.NoError(t, err)

	rec := secondaryRequest(r, http.MethodPost, "/trips/analytics/refresh", "", "1", user)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	rec = secondaryRequest(r, http.MethodGet, "/trips/analytics", "", "1", user)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var payload struct {
		Rollups []map[string]any `json:"rollups"`
		Totals  struct {
			JobCount int64 `json:"job_count"`
		} `json:"totals"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.GreaterOrEqual(t, payload.Totals.JobCount, int64(2), "primary + feeder counted once each")
	assert.NotEmpty(t, payload.Rollups)

	// Refresh needs trips:update.
	_, deniedRouter := secondaryHandler(t, map[string]bool{"u-1:trips:read": true})
	rec = secondaryRequest(deniedRouter, http.MethodPost, "/trips/analytics/refresh", "", "1", user)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestCreateLeg_CrossTenantParentIs404(t *testing.T) {
	h, r := secondaryHandler(t, map[string]bool{"u-1:trips:create": true, "u-1:trips:read": true})
	seedSecondaryHandlerTrip(t, h, "tr-owner", "1", "", "", 0)
	user := &auth.SessionData{UserID: "u-1", Role: "manager"}

	rec := secondaryRequest(r, http.MethodPost, "/trips/tr-owner/legs", `{"route_id":"r-sec","leg_type":"feeder"}`, "2", user)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Same request in the owning tenant succeeds.
	rec = secondaryRequest(r, http.MethodPost, "/trips/tr-owner/legs", `{"route_id":"r-sec","leg_type":"feeder"}`, "1", user)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.Equal(t, "tr-owner", created["parent_trip_id"])

	// List: cross tenant is 404, owner sees the leg.
	rec = secondaryRequest(r, http.MethodGet, "/trips/tr-owner/legs", "", "2", user)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = secondaryRequest(r, http.MethodGet, "/trips/tr-owner/legs", "", "1", user)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var listed struct {
		Legs  []map[string]any `json:"legs"`
		Total int              `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.Equal(t, 1, listed.Total)
}
