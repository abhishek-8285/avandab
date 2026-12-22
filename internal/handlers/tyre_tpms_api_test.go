package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/tyre"
)

func TestTPMSAPI_RBACCrossTenantAndIdempotency(t *testing.T) {
	app, r := setupTyreTestApp(t)
	tenantA, tenantB := "tenant-tpms-a", "tenant-tpms-b"
	_, err := app.DB.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ($1, 'TPMS A', 'tpms-a'), ($2, 'TPMS B', 'tpms-b')`, tenantA, tenantB)
	require.NoError(t, err)

	created, err := app.Tyres.service().CreateTyre(t.Context(), tenantA, tyre.CreateTyreInput{
		SerialNumber: "TPMS-API-1", Brand: "MRF", Size: "295/80R22.5",
	})
	require.NoError(t, err)

	frame := fmt.Sprintf(`{"sensor_id":"S-api","tyre_id":%q,"pressure_kpa":690,"temp_c":41,"observed_at":"2026-12-21T10:00:00Z"}`, created.ID)

	// RBAC: viewer holds tyres:read only.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tyres/tpms/frames", bytes.NewBufferString(frame))
	req.Header.Set("X-Test-User", "viewer-user")
	req.Header.Set("X-Test-Tenant", tenantA)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	postFrame := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tyres/tpms/frames", bytes.NewBufferString(frame))
		req.Header.Set("X-Test-User", "admin-user")
		req.Header.Set("X-Test-Tenant", tenantA)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	w = postFrame()
	require.Equal(t, http.StatusCreated, w.Code)
	var ingest struct {
		Inserted bool             `json:"inserted"`
		Reading  tyre.TPMSReading `json:"reading"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ingest))
	assert.True(t, ingest.Inserted)
	assert.Equal(t, created.ID, ingest.Reading.TyreID)

	// Replay is accepted but writes nothing new.
	w = postFrame()
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ingest))
	assert.False(t, ingest.Inserted)

	// Unknown fields fail closed.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tyres/tpms/frames",
		bytes.NewBufferString(`{"sensor_id":"S-api","pressure_kpa":690,"temp_c":41,"observed_at":"2026-12-21T10:00:00Z","junk":true}`))
	req.Header.Set("X-Test-User", "admin-user")
	req.Header.Set("X-Test-Tenant", tenantA)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Latest projection is tenant scoped.
	list := func(tenant string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tyres/tpms", nil)
		req.Header.Set("X-Test-User", "viewer-user")
		req.Header.Set("X-Test-Tenant", tenant)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var out struct {
			Total int `json:"total"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.Total
	}
	assert.Equal(t, 1, list(tenantA))
	assert.Equal(t, 0, list(tenantB))

	// A foreign tyre id is a 404 on the per-tyre TPMS read.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/tyres/"+created.ID+"/tpms", nil)
	req.Header.Set("X-Test-User", "admin-user")
	req.Header.Set("X-Test-Tenant", tenantB)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Spec write needs tyres:write; the owner can set it and read it back.
	spec := `{"sensor_id":"S-api","recommended_kpa":690,"min_kpa":550,"max_temp_c":80,"offline_after_seconds":86400}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tyres/"+created.ID+"/tpms/spec", bytes.NewBufferString(spec))
	req.Header.Set("X-Test-User", "viewer-user")
	req.Header.Set("X-Test-Tenant", tenantA)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	req = httptest.NewRequest(http.MethodPost, "/api/v1/tyres/"+created.ID+"/tpms/spec", bytes.NewBufferString(spec))
	req.Header.Set("X-Test-User", "admin-user")
	req.Header.Set("X-Test-Tenant", tenantA)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tyres/"+created.ID+"/tpms", nil)
	req.Header.Set("X-Test-User", "viewer-user")
	req.Header.Set("X-Test-Tenant", tenantA)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var history struct {
		Total int `json:"total"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &history))
	assert.Equal(t, 1, history.Total)
}
