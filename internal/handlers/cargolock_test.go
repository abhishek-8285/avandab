package handlers

import (
	"context"
	"io"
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
	"transport-app/internal/cargolock"
	"transport-app/internal/config"
	"transport-app/internal/shared"
)

func setupCargoLockTestApp(t *testing.T) (*App, *chi.Mux, *CargoLockHandlers) {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	db := newReportsTestDB(t)
	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:vehicles:read":   true,
		"writer-user:vehicles:read":   true,
		"writer-user:vehicles:update": true,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)

	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc}
	h := &CargoLockHandlers{App: app, Svc: cargolock.NewService(db, cargolock.Options{})}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			tenant := req.Header.Get("X-Test-Tenant")
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			if userID := req.Header.Get("X-Test-User"); userID != "" {
				ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: "admin"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/cargo-locks", h.Routes)

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return app, r, h
}

func cargoLockRequest(r http.Handler, method, path, tenant, user string, form url.Values) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("X-Test-Tenant", tenant)
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCargoLocks_RBACRegisterAndTenantScope(t *testing.T) {
	app, r, _ := setupCargoLockTestApp(t)

	// Read-only user can list but not register.
	rec := cargoLockRequest(r, http.MethodGet, "/cargo-locks/", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	rec = cargoLockRequest(r, http.MethodPost, "/cargo-locks/", "tenant-a", "reader-user",
		url.Values{"serial_number": {"SN-RBAC"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = cargoLockRequest(r, http.MethodPost, "/cargo-locks/", "tenant-a", "writer-user",
		url.Values{"serial_number": {"SN-A1"}, "pin": {"4321"}})
	assert.Equal(t, http.StatusSeeOther, rec.Code)

	var id string
	require.NoError(t, app.DB.QueryRow(`SELECT id FROM cargo_lock_devices WHERE serial_number = 'SN-A1' AND tenant_id = 'tenant-a'`).Scan(&id))

	// Detail page renders the serial for the owning tenant.
	rec = cargoLockRequest(r, http.MethodGet, "/cargo-locks/"+id, "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "SN-A1")

	// Another tenant reads it as 404 and sees nothing in its list.
	rec = cargoLockRequest(r, http.MethodGet, "/cargo-locks/"+id, "tenant-b", "reader-user", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = cargoLockRequest(r, http.MethodGet, "/cargo-locks/api/locks", "tenant-b", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "SN-A1")
}

func TestCargoLocks_EventIngestIdempotentAndUnlockGate(t *testing.T) {
	app, r, h := setupCargoLockTestApp(t)
	ctx := context.Background()

	dev, err := h.Svc.RegisterDevice(ctx, cargolock.RegisterInput{TenantID: "tenant-a", SerialNumber: "SN-T1", PIN: "1111"})
	require.NoError(t, err)
	_, err = app.DB.Exec(`INSERT INTO geofences (id, tenant_id, name, kind, shape, center_lat, center_lng, radius_m, is_active)
		VALUES ('gf-h', 'tenant-a', 'Yard', 'depot', 'circle', 0, 0, 1000, 1)`)
	require.NoError(t, err)
	_, err = h.Svc.AddRule(ctx, cargolock.RuleInput{TenantID: "tenant-a", LockID: dev.ID, GeofenceID: "gf-h", Action: cargolock.RuleRequirePIN})
	require.NoError(t, err)

	form := url.Values{"event_type": {"TAMPER_DETECTED"}, "device_event_id": {"evt-7"}}
	rec := cargoLockRequest(r, http.MethodPost, "/cargo-locks/"+dev.ID+"/events", "tenant-a", "writer-user", form)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	rec = cargoLockRequest(r, http.MethodPost, "/cargo-locks/"+dev.ID+"/events", "tenant-a", "writer-user", form)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	var count int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM cargo_lock_events WHERE lock_id = $1`, dev.ID).Scan(&count))
	assert.Equal(t, 1, count, "replayed device event must not duplicate")

	// Wrong PIN is refused with 422.
	rec = cargoLockRequest(r, http.MethodPost, "/cargo-locks/"+dev.ID+"/unlock", "tenant-a", "writer-user",
		url.Values{"latitude": {"0"}, "longitude": {"0"}, "pin": {"9999"}})
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)

	// Correct PIN inside the fence unlocks (303 back to detail).
	rec = cargoLockRequest(r, http.MethodPost, "/cargo-locks/"+dev.ID+"/unlock", "tenant-a", "writer-user",
		url.Values{"latitude": {"0"}, "longitude": {"0"}, "pin": {"1111"}})
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	var unlocked int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM cargo_lock_events WHERE lock_id = $1 AND event_type = 'UNLOCKED'`, dev.ID).Scan(&unlocked))
	assert.Equal(t, 1, unlocked)
}
