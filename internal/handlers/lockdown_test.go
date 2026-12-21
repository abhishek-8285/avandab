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
	"transport-app/internal/config"
	"transport-app/internal/lockdown"
	"transport-app/internal/shared"
)

func setupLockdownTestApp(t *testing.T) (*App, *chi.Mux) {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	db := newReportsTestDB(t)
	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:vehicles:read":     true,
		"writer-user:vehicles:read":     true,
		"writer-user:vehicles:update":   true,
		"approver-user:vehicles:read":   true,
		"approver-user:vehicles:update": true,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)

	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc}
	h := NewLockdownHandlers(app)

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
	r.Route("/lockdowns", h.Routes)

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity, status, tenant_id)
		VALUES ('veh-h', 'MH12HH1', 'MH12HH1', 'truck', 1000, 'available', 'tenant-a')`)
	require.NoError(t, err)
	return app, r
}

func lockdownRequest(r http.Handler, method, path, tenant, user string, form url.Values) *httptest.ResponseRecorder {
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

func TestLockdowns_RBACApprovalDispatchAckAndUnlock(t *testing.T) {
	app, r := setupLockdownTestApp(t)

	// Read-only user can view but not request.
	rec := lockdownRequest(r, http.MethodGet, "/lockdowns/", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/", "tenant-a", "reader-user", url.Values{"vehicle_id": {"veh-h"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Default is the approval gate: pending, not dispatchable yet.
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/", "tenant-a", "writer-user",
		url.Values{"vehicle_id": {"veh-h"}, "reason": {"tamper"}, "safe_stop": {"on"}})
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	var cmdID, approval, status, params string
	require.NoError(t, app.DB.QueryRow(`SELECT id, COALESCE(approval_status,''), status, parameters_json
		FROM vehicle_commands WHERE vehicle_id = 'veh-h' AND request_mode = 'LOCKDOWN'`).
		Scan(&cmdID, &approval, &status, &params))
	assert.Equal(t, lockdown.ApprovalPending, approval)
	assert.Equal(t, lockdown.StatusPending, status)
	assert.Contains(t, params, `"safe_stop":true`)

	// Page shows the pending command.
	rec = lockdownRequest(r, http.MethodGet, "/lockdowns/", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), cmdID)

	// Dispatch before approval is refused.
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/"+cmdID+"/dispatch", "tenant-a", "writer-user", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)

	// Maker-checker: the requester cannot approve their own command.
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/"+cmdID+"/approve", "tenant-a", "writer-user", url.Values{"note": {"self"}})
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/"+cmdID+"/approve", "tenant-a", "approver-user", url.Values{"note": {"ok"}})
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/"+cmdID+"/dispatch", "tenant-a", "writer-user", nil)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/"+cmdID+"/ack", "tenant-a", "writer-user",
		url.Values{"device_command_id": {"dev-1"}, "result_code": {"OK"}})
	assert.Equal(t, http.StatusSeeOther, rec.Code)

	var stateStatus string
	require.NoError(t, app.DB.QueryRow(`SELECT status FROM vehicle_lockdown_states WHERE vehicle_id = 'veh-h'`).Scan(&stateStatus))
	assert.Equal(t, lockdown.StateLocked, stateStatus)

	// Unlock override from the locked projection.
	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/vehicles/veh-h/unlock", "tenant-a", "writer-user",
		url.Values{"reason": {"release"}})
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	var override string
	require.NoError(t, app.DB.QueryRow(`SELECT COALESCE(override_of_command_id,'') FROM vehicle_commands
		WHERE vehicle_id = 'veh-h' AND request_mode = 'UNLOCK'`).Scan(&override))
	assert.Equal(t, cmdID, override)

	// Tenant isolation: foreign tenant cannot read the command detail.
	rec = lockdownRequest(r, http.MethodGet, "/lockdowns/"+cmdID+"/api/detail", "tenant-b", "reader-user", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = lockdownRequest(r, http.MethodGet, "/lockdowns/api/commands", "tenant-b", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), cmdID)
}

func TestLockdowns_AutoApproveRemovedAndExpireRoute(t *testing.T) {
	app, r := setupLockdownTestApp(t)
	// auto_approve is no longer a form field: it must not skip the gate.
	rec := lockdownRequest(r, http.MethodPost, "/lockdowns/", "tenant-a", "writer-user",
		url.Values{"vehicle_id": {"veh-h"}, "safe_stop": {"on"}, "auto_approve": {"on"}})
	assert.Equal(t, http.StatusSeeOther, rec.Code)

	var approval string
	require.NoError(t, app.DB.QueryRow(`SELECT COALESCE(approval_status,'') FROM vehicle_commands
		WHERE vehicle_id = 'veh-h' AND request_mode = 'LOCKDOWN'`).Scan(&approval))
	assert.Equal(t, lockdown.ApprovalPending, approval)

	rec = lockdownRequest(r, http.MethodPost, "/lockdowns/expire", "tenant-a", "writer-user", nil)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
}
