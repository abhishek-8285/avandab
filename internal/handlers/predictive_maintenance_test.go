package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPredictiveRiskAPI_TenantScopeAndRefresh(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	r := newWorkOrderAPIRouter(app)

	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-A','A','a'),('tenant-B','B','b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, insurance_expiry, fitness_expiry, permit_expiry)
		VALUES ('va','tenant-A','MH01AAA','MH01AAA','truck',10,date('now','+1 year'),date('now','+1 year'),date('now','+1 year')),
		       ('vb','tenant-B','MH01BBB','MH01BBB','truck',10,date('now','+1 year'),date('now','+1 year'),date('now','+1 year'))`)
	require.NoError(t, err)

	// vb has a score in its own tenant only.
	_, err = app.Maintenance.risk.RecomputeVehicle(context.Background(), "tenant-B", "vb")
	require.NoError(t, err)

	// List for tenant-A: empty but 200.
	w := woAPIRequest(t, r, "GET", "/api/v1/maintenance/risk", "tenant-A", "")
	require.Equal(t, http.StatusOK, w.Code)
	var list map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Empty(t, list["risk_scores"])

	// Foreign vehicle detail is a 404, never a leak.
	w = woAPIRequest(t, r, "GET", "/api/v1/maintenance/risk/vb", "tenant-A", "")
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Manual refresh creates the tenant's own score.
	w = woAPIRequest(t, r, "POST", "/api/v1/maintenance/risk/va/refresh", "tenant-A", "")
	require.Equal(t, http.StatusOK, w.Code)
	var score map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &score))
	assert.Equal(t, "va", score["vehicle_id"])
	assert.Equal(t, "tenant-A", score["tenant_id"])
	assert.NotEmpty(t, score["band"])
	assert.NotEmpty(t, score["factors"])

	w = woAPIRequest(t, r, "GET", "/api/v1/maintenance/risk/va", "tenant-A", "")
	require.Equal(t, http.StatusOK, w.Code)

	w = woAPIRequest(t, r, "GET", "/api/v1/maintenance/risk", "tenant-A", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Len(t, list["risk_scores"], 1)

	// Cross-tenant refresh is a 404.
	w = woAPIRequest(t, r, "POST", "/api/v1/maintenance/risk/vb/refresh", "tenant-A", "")
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestPredictiveRiskAPI_RBAC(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintDenyAuthSvc{})
	r := newWorkOrderAPIRouter(app)

	w := woAPIRequest(t, r, "GET", "/api/v1/maintenance/risk", "tenant-A", "")
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = woAPIRequest(t, r, "POST", "/api/v1/maintenance/risk/va/refresh", "tenant-A", "")
	assert.Equal(t, http.StatusForbidden, w.Code)
}
