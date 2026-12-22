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
	"transport-app/internal/incabvoice"
	"transport-app/internal/shared"
	"transport-app/internal/telemetry"
)

func setupVoiceTestApp(t *testing.T) (*App, *chi.Mux, incabvoice.QueueItem) {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}
	db := newReportsTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity,
		insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ('veh-1','REG-1','REG-1','truck',1000,'2030-01-01','2030-01-01','2030-01-01','tenant-a')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers (id, driver_id, first_name, last_name, phone, license_number,
		license_expiry, tenant_id, preferred_language)
		VALUES ('drv-1','drv-1','Test','Driver','+919000000000','LIC-1','2030-01-01','tenant-a','hi')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO telemetry_devices (id, tenant_id, imei, device_model, status, vehicle_id, device_secret_hash)
		VALUES ('dev-1','tenant-a','IMEI-VOICE','MODEL-X','active','veh-1',$1)`,
		telemetry.HashDeviceToken(testDevicePepper, testDeviceToken))
	require.NoError(t, err)

	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
	cfg.Telemetry.DeviceSecretPepper = testDevicePepper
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
	h := NewVoiceAlertHandlers(app)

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
	r.Route("/voice-alerts", h.Routes)
	r.Route("/api/v1/voice-alerts", h.RegisterAPIRoutes)

	svc := incabvoice.NewService(db)
	_, err = svc.UpsertTemplate(context.Background(), incabvoice.TemplateInput{
		TenantID: "tenant-a", AlertCode: "ALERT", Language: "en-IN", BodyTemplate: "alert {{.what}}",
	})
	require.NoError(t, err)
	item, _, err := svc.Enqueue(context.Background(), incabvoice.EnqueueInput{
		TenantID: "tenant-a", VehicleID: "veh-1", DriverID: "drv-1", AlertCode: "ALERT",
		Vars: map[string]string{"what": "speeding"},
	})
	require.NoError(t, err)
	return app, r, item
}

func voiceRequest(r http.Handler, method, path, tenant, user string, form url.Values, body string, token ...string) *httptest.ResponseRecorder {
	var payload *strings.Reader
	if form != nil {
		payload = strings.NewReader(form.Encode())
	} else {
		payload = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, payload)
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

func TestVoiceAlertsWeb_RBAC(t *testing.T) {
	_, r, _ := setupVoiceTestApp(t)

	rec := voiceRequest(r, http.MethodGet, "/voice-alerts/", "tenant-a", "reader-user", nil, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "In-Cab Voice Alerts")

	rec = voiceRequest(r, http.MethodGet, "/voice-alerts/", "tenant-a", "viewer-user", nil, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = voiceRequest(r, http.MethodPost, "/voice-alerts/templates", "tenant-a", "reader-user",
		url.Values{"alert_code": {"X"}, "body_template": {"y"}}, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = voiceRequest(r, http.MethodPost, "/voice-alerts/templates", "tenant-a", "writer-user",
		url.Values{"alert_code": {"X"}, "body_template": {"hello {{.name}}"}, "language": {"en-IN"}, "enabled": {"1"}}, "")
	assert.Equal(t, http.StatusSeeOther, rec.Code)
}

func TestVoiceQueueDetail_CrossTenant404(t *testing.T) {
	_, r, item := setupVoiceTestApp(t)

	rec := voiceRequest(r, http.MethodGet, "/voice-alerts/queue/"+item.ID, "tenant-a", "reader-user", nil, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), item.ID)

	rec = voiceRequest(r, http.MethodGet, "/voice-alerts/queue/"+item.ID, "tenant-b", "reader-user", nil, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), item.ID)
}

func TestVoiceDeviceAPI_BearerTenantScope(t *testing.T) {
	_, r, item := setupVoiceTestApp(t)

	rec := voiceRequest(r, http.MethodGet, "/api/v1/voice-alerts/device/next?vehicle_id=veh-1", "", "", nil, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = voiceRequest(r, http.MethodGet, "/api/v1/voice-alerts/device/next?vehicle_id=veh-1", "tenant-a", "", nil, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "bearer auth alone must not impersonate a device")

	rec = voiceRequest(r, http.MethodGet, "/api/v1/voice-alerts/device/next?vehicle_id=veh-1", "tenant-b", "", nil, "", testDeviceToken)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = voiceRequest(r, http.MethodGet, "/api/v1/voice-alerts/device/next?vehicle_id=veh-1", "tenant-a", "", nil, "", testDeviceToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var playing incabvoice.QueueItem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &playing))
	assert.Equal(t, incabvoice.StatusPlaying, playing.Status)
	assert.Equal(t, "alert speeding", playing.RenderedText)

	rec = voiceRequest(r, http.MethodPost, "/api/v1/voice-alerts/device/"+item.ID+"/ack", "tenant-b", "", nil, `{"status":"ACKED"}`)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = voiceRequest(r, http.MethodPost, "/api/v1/voice-alerts/device/"+item.ID+"/ack", "tenant-a", "", nil, `{"status":"ACKED"}`, testDeviceToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var acked incabvoice.QueueItem
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &acked))
	assert.Equal(t, incabvoice.StatusAcked, acked.Status)
	assert.NotEmpty(t, acked.AckedAt)

	rec = voiceRequest(r, http.MethodPost, "/api/v1/voice-alerts/device/"+item.ID+"/ack", "tenant-a", "", nil, `{"status":"PLAYED"}`, testDeviceToken)
	assert.Equal(t, http.StatusConflict, rec.Code)
}
