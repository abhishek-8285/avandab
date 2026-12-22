package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/tyre"
)

func TestTyresRFIDAPI_RBACCrossTenantAndAlertDedupe(t *testing.T) {
	app, r := setupTyreTestApp(t)
	app.AlertsRepo = alertsqlite.NewAlertRepository(app.DB)

	tenantA := "tenant-rfid-a"
	tenantB := "tenant-rfid-b"
	_, err := app.DB.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ($1, 'RFID A', 'rfid-a'), ($2, 'RFID B', 'rfid-b')`, tenantA, tenantB)
	require.NoError(t, err)
	_, err = app.DB.Exec(`INSERT INTO vehicles (id, tenant_id, vehicle_number, registration_number, vehicle_type, capacity, current_mileage)
		VALUES ('veh-rfid-1', $1, 'DL01RF0001', 'DL01RF0001', 'truck', 12000, 50000)`, tenantA)
	require.NoError(t, err)

	call := func(user, tenant, method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if user != "" {
			req.Header.Set("X-Test-User", user)
		}
		req.Header.Set("X-Test-Tenant", tenant)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// 1. RBAC: reader registration needs tyres:write.
	readerBody := []byte(`{"code":"GATE-01","reader_type":"gate"}`)
	rec := call("viewer-user", tenantA, http.MethodPost, "/api/v1/tyres/rfid/readers", readerBody)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres/rfid/readers", readerBody)
	require.Equal(t, http.StatusCreated, rec.Code)
	var reader tyre.RFIDReader
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &reader))
	assert.NotEmpty(t, reader.ID)

	// 2. Tyre + tag binding.
	tyreBody := []byte(`{"serial_number":"RFID-API-1","brand":"MRF","size":"295/80R22.5"}`)
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres", tyreBody)
	require.Equal(t, http.StatusCreated, rec.Code)
	var tyreResp struct {
		Tyre tyre.Tyre `json:"tyre"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &tyreResp))
	createdTyre := tyreResp.Tyre

	mountBody := []byte(`{"vehicle_id":"veh-rfid-1","axle_position":"FL","mount_odometer_km":50000}`)
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres/"+createdTyre.ID+"/mount", mountBody)
	require.Equal(t, http.StatusOK, rec.Code)

	bindBody, _ := json.Marshal(tyre.BindRFIDTagInput{TyreID: createdTyre.ID, EPC: "EPC-API-1"})
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres/rfid/tags", bindBody)
	require.Equal(t, http.StatusCreated, rec.Code)
	var tag tyre.RFIDTag
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &tag))
	assert.Equal(t, "EPC-API-1", tag.EPC)

	// Duplicate EPC on another tyre conflicts (one active binding per EPC).
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres", []byte(`{"serial_number":"RFID-API-2","brand":"MRF","size":"295/80R22.5"}`))
	require.Equal(t, http.StatusCreated, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &tyreResp))
	bindOther, _ := json.Marshal(tyre.BindRFIDTagInput{TyreID: tyreResp.Tyre.ID, EPC: "EPC-API-1"})
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres/rfid/tags", bindOther)
	assert.Equal(t, http.StatusConflict, rec.Code)

	// 3. Ingest a mismatched read twice (different read_at) -> one deduped alert.
	readAt1 := time.Now().UTC().Add(-2 * time.Minute)
	readAt2 := readAt1.Add(30 * time.Second)
	readIn := tyre.IngestRFIDReadInput{ReaderID: reader.ID, EPC: "EPC-API-1", VehicleID: "veh-other", ReadAt: &readAt1}
	readBody, _ := json.Marshal(readIn)
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres/rfid/reads", readBody)
	require.Equal(t, http.StatusCreated, rec.Code)
	var readResp struct {
		Read     tyre.RFIDRead `json:"read"`
		Inserted bool          `json:"inserted"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &readResp))
	assert.True(t, readResp.Inserted)
	assert.Equal(t, tyre.RFIDMismatchTyreOnOtherVehicle, readResp.Read.MismatchReason)
	require.NotNil(t, readResp.Read.AlertID, "mismatch goes through the alerts pipeline")

	readIn.ReadAt = &readAt2
	readBody, _ = json.Marshal(readIn)
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres/rfid/reads", readBody)
	require.Equal(t, http.StatusCreated, rec.Code)

	var alertCount, occurrences int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*), COALESCE(MAX(occurrences), 0) FROM alerts
		WHERE tenant_id = $1 AND alert_type = 'rfid_mismatch'`, tenantA).Scan(&alertCount, &occurrences))
	assert.Equal(t, 1, alertCount, "pipeline dedupes by source:type:EPC")
	assert.Equal(t, 2, occurrences)

	// Gateway retry of the same (reader, EPC, read_at) collapses to 200.
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/tyres/rfid/reads", readBody)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &readResp))
	assert.False(t, readResp.Inserted)

	// 4. Exception queue is tenant-scoped.
	rec = call("viewer-user", tenantA, http.MethodGet, "/api/v1/tyres/rfid/reads", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var queue struct {
		Reads []tyre.RFIDRead `json:"reads"`
		Total int             `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &queue))
	assert.Equal(t, 2, queue.Total)

	rec = call("admin-user", tenantB, http.MethodGet, "/api/v1/tyres/rfid/reads", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &queue))
	assert.Equal(t, 0, queue.Total)

	// 5. Cross-tenant mutations are 404, not 200/500.
	statusBody := []byte(`{"status":"inactive"}`)
	rec = call("admin-user", tenantB, http.MethodPost, "/api/v1/tyres/rfid/readers/"+reader.ID+"/status", statusBody)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = call("admin-user", tenantB, http.MethodPost, "/api/v1/tyres/rfid/tags/"+tag.ID+"/retire", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = call("admin-user", tenantB, http.MethodPost, "/api/v1/tyres/rfid/reads", readBody)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// 6. The dashboard renders the RFID panels without a template error.
	rec = call("viewer-user", tenantA, http.MethodGet, "/tyres", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "RFID Exception Queue")
}
