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
	"transport-app/internal/ptt"
	"transport-app/internal/shared"
	"transport-app/internal/telemetry"
)

func setupPTTTestApp(t *testing.T) (*App, *chi.Mux, ptt.Message) {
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
	_, err = db.Exec(`INSERT INTO telemetry_devices (id, tenant_id, imei, device_model, status, vehicle_id, device_secret_hash)
		VALUES ('dev-1','tenant-a','IMEI-PTT','MODEL-X','active','veh-1',$1)`,
		telemetry.HashDeviceToken(testDevicePepper, testDeviceToken))
	require.NoError(t, err)

	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
	cfg.Telemetry.DeviceSecretPepper = testDevicePepper
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:trips:read":   true,
		"writer-user:trips:read":   true,
		"writer-user:trips:create": true,
		"writer-user:trips:update": true,
		"viewer-user:trips:read":   false,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)
	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc}
	h := NewPTTHandlers(app)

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
	r.Route("/ptt", h.Routes)
	r.Route("/api/v1/ptt", h.RegisterAPIRoutes)

	m, _, err := ptt.NewService(db).Send(context.Background(), ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a", Transcript: "please call dispatch",
	})
	require.NoError(t, err)
	return app, r, m
}

func pttRequest(r http.Handler, method, path, tenant, user string, form url.Values, body string, token ...string) *httptest.ResponseRecorder {
	payload := body
	if form != nil {
		payload = form.Encode()
	}
	req := httptest.NewRequest(method, path, strings.NewReader(payload))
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

func TestPTTWeb_RBAC(t *testing.T) {
	_, r, _ := setupPTTTestApp(t)

	rec := pttRequest(r, http.MethodGet, "/ptt/", "tenant-a", "reader-user", nil, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Push-to-Talk")

	rec = pttRequest(r, http.MethodGet, "/ptt/", "tenant-a", "viewer-user", nil, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = pttRequest(r, http.MethodPost, "/ptt/messages", "tenant-a", "reader-user",
		url.Values{"vehicle_id": {"veh-1"}, "audio_url": {"https://audio.example/x.m4a"}}, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = pttRequest(r, http.MethodPost, "/ptt/messages", "tenant-a", "writer-user",
		url.Values{"vehicle_id": {"veh-1"}, "audio_url": {"https://audio.example/x.m4a"}}, "")
	assert.Equal(t, http.StatusSeeOther, rec.Code)
}

func TestPTTDetail_CrossTenant404(t *testing.T) {
	_, r, m := setupPTTTestApp(t)

	rec := pttRequest(r, http.MethodGet, "/ptt/messages/"+m.ID, "tenant-a", "reader-user", nil, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), m.ID)

	rec = pttRequest(r, http.MethodGet, "/ptt/messages/"+m.ID, "tenant-b", "reader-user", nil, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), m.ID)
}

func TestPTTDeviceAPI_BearerTenantScope(t *testing.T) {
	_, r, m := setupPTTTestApp(t)

	rec := pttRequest(r, http.MethodGet, "/api/v1/ptt/device/next?vehicle_id=veh-1", "", "", nil, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = pttRequest(r, http.MethodGet, "/api/v1/ptt/device/next?vehicle_id=veh-1", "tenant-a", "", nil, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "bearer auth alone must not impersonate a device")

	rec = pttRequest(r, http.MethodGet, "/api/v1/ptt/device/next?vehicle_id=veh-1", "tenant-b", "", nil, "", testDeviceToken)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = pttRequest(r, http.MethodGet, "/api/v1/ptt/device/next?vehicle_id=veh-1", "tenant-a", "", nil, "", testDeviceToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var claimed ptt.Message
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &claimed))
	assert.Equal(t, ptt.StatusSent, claimed.Status)
	assert.Equal(t, m.ID, claimed.ID)

	rec = pttRequest(r, http.MethodPost, "/api/v1/ptt/device/"+m.ID+"/ack", "tenant-b", "", nil, `{"status":"DELIVERED"}`)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = pttRequest(r, http.MethodPost, "/api/v1/ptt/device/"+m.ID+"/ack", "tenant-a", "", nil, `{"status":"DELIVERED"}`, testDeviceToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var acked ptt.Message
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &acked))
	assert.Equal(t, ptt.StatusDelivered, acked.Status)

	// Driver upload is idempotent on the client message id.
	upload := `{"vehicle_id":"veh-1","audio_url":"https://audio.example/in.m4a","transcript":"at gate","idempotency_key":"cab-1"}`
	rec = pttRequest(r, http.MethodPost, "/api/v1/ptt/device/messages", "tenant-a", "", nil, upload)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = pttRequest(r, http.MethodPost, "/api/v1/ptt/device/messages", "tenant-a", "", nil, upload, testDeviceToken)
	require.Equal(t, http.StatusCreated, rec.Code)
	var first struct {
		Message ptt.Message `json:"message"`
		Created bool        `json:"created"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &first))
	assert.True(t, first.Created)

	rec = pttRequest(r, http.MethodPost, "/api/v1/ptt/device/messages", "tenant-a", "", nil, upload, testDeviceToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var second struct {
		Message ptt.Message `json:"message"`
		Created bool        `json:"created"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &second))
	assert.False(t, second.Created)
	assert.Equal(t, first.Message.ID, second.Message.ID)
}
