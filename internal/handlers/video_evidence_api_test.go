package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/videotelematics"
)

// TestVideoEvidenceAPI_RBACAndTenantIsolation drives the evidence JSON API:
// review archives a snapshot, reads/export need video:read, legal hold needs
// video:write, and a foreign tenant id answers 404 like a missing one.
func TestVideoEvidenceAPI_RBACAndTenantIsolation(t *testing.T) {
	app, r := setupVideoTelematicsTestApp(t)

	tenantA := "tenant-evidence-a"
	tenantB := "tenant-evidence-b"
	_, err := app.DB.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ($1, 'Evidence A', 'evidence-a'), ($2, 'Evidence B', 'evidence-b')`, tenantA, tenantB)
	require.NoError(t, err)
	_, err = app.DB.Exec(`INSERT OR IGNORE INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, insurance_expiry, fitness_expiry, permit_expiry, current_mileage)
		VALUES ('veh-ev-1', $1, 'DL-01-EV-1001', 'EV-001', 'truck', 10.0, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), 1000.0)`, tenantA)
	require.NoError(t, err)
	_, err = app.DB.Exec(`INSERT OR IGNORE INTO drivers (id, tenant_id, driver_id, first_name, last_name, phone, license_number, license_expiry, status)
		VALUES ('drv-ev-1', $1, 'DRV-EV1', 'Evidence', 'Driver', '+919900000001', 'DL-EV-1', date('now','+2 years'), 'available')`, tenantA)
	require.NoError(t, err)

	call := func(user, tenant, method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-User", user)
		req.Header.Set("X-Test-Tenant", tenant)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	driverID := "drv-ev-1"
	body, _ := json.Marshal(videotelematics.IngestSafetyEventInput{
		VehicleID:    "veh-ev-1",
		DriverID:     &driverID,
		EventType:    videotelematics.EventTypeDrowsiness,
		MediaClipURL: "/media/clips/api-evidence.mp4",
		ThumbnailURL: "/media/thumbs/api-evidence.jpg",
	})
	rec := call("admin-user", tenantA, http.MethodPost, "/api/v1/video/events", body)
	require.Equal(t, http.StatusCreated, rec.Code)
	var event videotelematics.VideoSafetyEvent
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &event))

	review, _ := json.Marshal(videotelematics.ReviewSafetyEventInput{
		ReviewStatus: videotelematics.ReviewEscalated,
		CoachingNote: "Flagged for evidence archive.",
	})
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/video/events/"+event.ID+"/review", review)
	require.Equal(t, http.StatusOK, rec.Code)

	// Evidence list: read permission, tenant-scoped.
	rec = call("viewer-user", tenantA, http.MethodGet, "/api/v1/video/evidence", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var list struct {
		Evidence []videotelematics.VideoEvidence `json:"evidence"`
		Total    int                             `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Equal(t, 1, list.Total)
	evidenceID := list.Evidence[0].ID

	rec = call("viewer-user", tenantB, http.MethodGet, "/api/v1/video/evidence", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	assert.Zero(t, list.Total, "foreign tenant sees no evidence")

	// Detail: chain verified; cross-tenant probe is 404.
	rec = call("viewer-user", tenantA, http.MethodGet, "/api/v1/video/evidence/"+evidenceID, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var bundle videotelematics.EvidenceBundle
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bundle))
	assert.True(t, bundle.ChainValid)
	require.NotEmpty(t, bundle.Chain)

	rec = call("viewer-user", tenantB, http.MethodGet, "/api/v1/video/evidence/"+evidenceID, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Legal hold: write permission required; cross-tenant is 404.
	hold, _ := json.Marshal(videotelematics.LegalHoldInput{Hold: true, Reason: "Court order"})
	rec = call("viewer-user", tenantA, http.MethodPost, "/api/v1/video/evidence/"+evidenceID+"/hold", hold)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = call("admin-user", tenantB, http.MethodPost, "/api/v1/video/evidence/"+evidenceID+"/hold", hold)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/video/evidence/"+evidenceID+"/hold", hold)
	require.Equal(t, http.StatusOK, rec.Code)
	var held videotelematics.VideoEvidence
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &held))
	assert.True(t, held.LegalHold)

	// Missing reason is a 400, not a silent hold.
	badHold, _ := json.Marshal(videotelematics.LegalHoldInput{Hold: true})
	rec = call("admin-user", tenantA, http.MethodPost, "/api/v1/video/evidence/"+evidenceID+"/hold", badHold)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Export: read permission; cross-tenant is 404; body is a zip.
	rec = call("viewer-user", tenantA, http.MethodGet, "/api/v1/video/evidence/"+evidenceID+"/export", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/zip", rec.Header().Get("Content-Type"))
	assert.Contains(t, rec.Header().Get("Content-Disposition"), ".zip")
	assert.NotEmpty(t, rec.Body.Bytes())

	rec = call("viewer-user", tenantB, http.MethodGet, "/api/v1/video/evidence/"+evidenceID+"/export", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// Dashboard renders the evidence tab and the archived row.
	rec = call("admin-user", tenantA, http.MethodGet, "/video", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Evidence Archive")
	assert.Contains(t, rec.Body.String(), evidenceID)
}

// TestVideoFaceMatchAPI_DriverMismatch proves the JSON endpoint reports the
// non-biometric mismatch (no driver on the event) and stays tenant-scoped.
func TestVideoFaceMatchAPI_DriverMismatch(t *testing.T) {
	app, r := setupVideoTelematicsTestApp(t)

	tenantA := "tenant-face-a"
	tenantB := "tenant-face-b"
	_, err := app.DB.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ($1, 'Face A', 'face-a'), ($2, 'Face B', 'face-b')`, tenantA, tenantB)
	require.NoError(t, err)
	_, err = app.DB.Exec(`INSERT OR IGNORE INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity, insurance_expiry, fitness_expiry, permit_expiry, current_mileage)
		VALUES ('veh-face-1', $1, 'DL-01-FC-1001', 'FC-001', 'truck', 10.0, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), 1000.0)`, tenantA)
	require.NoError(t, err)

	call := func(user, tenant, method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-User", user)
		req.Header.Set("X-Test-Tenant", tenant)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	// No driver on the event is an honest, explicit mismatch.
	body, _ := json.Marshal(videotelematics.IngestSafetyEventInput{
		VehicleID: "veh-face-1",
		EventType: videotelematics.EventTypeFaceMismatch,
	})
	rec := call("admin-user", tenantA, http.MethodPost, "/api/v1/video/events", body)
	require.Equal(t, http.StatusCreated, rec.Code)
	var event videotelematics.VideoSafetyEvent
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &event))

	rec = call("viewer-user", tenantA, http.MethodGet, "/api/v1/video/events/"+event.ID+"/face-match", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var assessment videotelematics.FaceMatchAssessment
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &assessment))
	assert.True(t, assessment.DriverMismatch)
	assert.Equal(t, videotelematics.FaceMatchReasonNoDriver, assessment.Reason)
	assert.False(t, assessment.BiometricMatch)
	assert.Equal(t, videotelematics.FaceMatchNote, assessment.Note)

	// The mismatch reached the canonical alerts pipeline.
	var alertCount int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM alerts
		WHERE tenant_id = $1 AND alert_type = 'driver_mismatch'`, tenantA).Scan(&alertCount))
	assert.Equal(t, 1, alertCount)

	rec = call("viewer-user", tenantB, http.MethodGet, "/api/v1/video/events/"+event.ID+"/face-match", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
