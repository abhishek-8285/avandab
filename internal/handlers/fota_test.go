package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/fota"
	"transport-app/internal/shared"
	"transport-app/internal/telemetry"
)

func setupFOTATestApp(t *testing.T) (*App, *chi.Mux, fota.Job) {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	db := newReportsTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)

	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
	cfg.Telemetry.DeviceSecretPepper = testDevicePepper
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:telemetry:read":   true,
		"writer-user:telemetry:read":   true,
		"writer-user:telemetry:create": true,
		"writer-user:telemetry:update": true,
		"viewer-user:telemetry:read":   false,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)

	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc}
	h := NewFOTAHandlers(app)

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
	r.Route("/fota", h.Routes)
	r.Route("/api/v1/fota", h.RegisterAPIRoutes)

	// Seed one active device and one fully materialized campaign/job.
	_, err = db.Exec(`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity,
		insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ('veh-1','REG-1','REG-1','truck',1000,'2030-01-01','2030-01-01','2030-01-01','tenant-a')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO telemetry_devices (id, tenant_id, imei, device_model, status, vehicle_id, firmware_version, device_secret_hash)
		VALUES ('dev-ok','tenant-a','IMEI-1','MODEL-X','active','veh-1','1.0.0',$1)`,
		telemetry.HashDeviceToken(testDevicePepper, testDeviceToken))
	require.NoError(t, err)

	svc := fota.NewService(db)
	rel, err := svc.CreateRelease(context.Background(), fota.ReleaseInput{
		TenantID: "tenant-a", DeviceModel: "MODEL-X", Version: "2.0.0", ChecksumSHA256: strings.Repeat("a", 64),
	})
	require.NoError(t, err)
	_, err = svc.PublishRelease(context.Background(), "tenant-a", rel.ID)
	require.NoError(t, err)
	pct := 100
	camp, err := svc.CreateCampaign(context.Background(), fota.CampaignInput{
		TenantID: "tenant-a", Name: "rollout", ReleaseID: rel.ID, RolloutPercent: &pct,
	})
	require.NoError(t, err)
	_, _, err = svc.StartCampaign(context.Background(), "tenant-a", camp.ID)
	require.NoError(t, err)
	jobs, err := svc.ListCampaignJobs(context.Background(), "tenant-a", camp.ID)
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	return app, r, jobs[0]
}

func fotaRequest(r http.Handler, method, path, tenant, user string, form url.Values, body string, token ...string) *httptest.ResponseRecorder {
	var reader *strings.Reader
	if form != nil {
		reader = strings.NewReader(form.Encode())
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("X-Test-Tenant", tenant)
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if len(token) > 0 {
		req.Header.Set("X-Device-Token", token[0])
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestFOTAWeb_RBAC(t *testing.T) {
	_, r, _ := setupFOTATestApp(t)

	rec := fotaRequest(r, http.MethodGet, "/fota/", "tenant-a", "reader-user", nil, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Firmware Updates")

	rec = fotaRequest(r, http.MethodGet, "/fota/", "tenant-a", "viewer-user", nil, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Read permission does not grant create.
	rec = fotaRequest(r, http.MethodPost, "/fota/releases", "tenant-a", "reader-user",
		url.Values{"device_model": {"MODEL-X"}, "version": {"3.0.0"}, "checksum_sha256": {"sum"}}, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = fotaRequest(r, http.MethodPost, "/fota/releases", "tenant-a", "writer-user",
		url.Values{"device_model": {"MODEL-X"}, "version": {"3.0.0"}, "checksum_sha256": {"sum"}}, "")
	assert.Equal(t, http.StatusSeeOther, rec.Code)
}

func TestFOTAJobDetail_CrossTenant404(t *testing.T) {
	_, r, job := setupFOTATestApp(t)

	rec := fotaRequest(r, http.MethodGet, "/fota/jobs/"+job.ID, "tenant-a", "reader-user", nil, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), job.ID)

	rec = fotaRequest(r, http.MethodGet, "/fota/jobs/"+job.ID, "tenant-b", "reader-user", nil, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), job.ID)
}

func TestFOTADeviceAPI_BearerTenantScope(t *testing.T) {
	_, r, job := setupFOTATestApp(t)

	// No resolved tenant -> 401, never a default tenant.
	rec := fotaRequest(r, http.MethodGet, "/api/v1/fota/device/jobs?device_id=dev-ok", "", "", nil, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// A bearer token alone is not a device: the token is required.
	rec = fotaRequest(r, http.MethodGet, "/api/v1/fota/device/jobs?device_id=dev-ok", "tenant-a", "", nil, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// Foreign tenant cannot read another tenant's device.
	rec = fotaRequest(r, http.MethodGet, "/api/v1/fota/device/jobs?device_id=dev-ok", "tenant-b", "", nil, "", testDeviceToken)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// Owner fetch dispatches the pending job (attempt recorded).
	rec = fotaRequest(r, http.MethodGet, "/api/v1/fota/device/jobs?device_id=dev-ok", "tenant-a", "", nil, "", testDeviceToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var list struct {
		Jobs []fota.Job `json:"jobs"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Jobs, 1)
	assert.Equal(t, 1, list.Jobs[0].Attempts)

	// Illegal transition is rejected by the state machine.
	rec = fotaRequest(r, http.MethodPost, "/api/v1/fota/device/jobs/"+job.ID+"/progress", "tenant-a", "",
		nil, `{"device_id":"dev-ok","status":"INSTALLING"}`, testDeviceToken)
	assert.Equal(t, http.StatusConflict, rec.Code)

	rec = fotaRequest(r, http.MethodPost, "/api/v1/fota/device/jobs/"+job.ID+"/progress", "tenant-a", "",
		nil, `{"device_id":"dev-ok","status":"DOWNLOADING","progress_pct":10}`, testDeviceToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var updated fota.Job
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updated))
	assert.Equal(t, fota.JobDownloading, updated.Status)

	// Another device id cannot report on this job.
	rec = fotaRequest(r, http.MethodPost, "/api/v1/fota/device/jobs/"+job.ID+"/progress", "tenant-a", "",
		nil, `{"device_id":"dev-other","status":"READY"}`, testDeviceToken)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}
