package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/coaching"
	"transport-app/internal/shared"
)

func withCoachingSession(r *http.Request, userID, tenant string) *http.Request {
	ctx := context.WithValue(r.Context(), auth.ContextUser, &auth.SessionData{UserID: userID, Role: "admin"})
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenant))
	return r.WithContext(ctx)
}

func coachingTestRouter(h *CoachingHandlers) *chi.Mux {
	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)
	h.RegisterAPIRoutes(r)
	h.PublicRoutes(r)
	return r
}

func TestCoachingRoutes_RBAC(t *testing.T) {
	app := newTelemetryTestApp(t, denyAuthSvc{})
	h := NewCoachingHandlers(app)
	r := coachingTestRouter(h)

	cases := []struct{ name, method, path string }{
		{"list", http.MethodGet, "/coaching/"},
		{"detail", http.MethodGet, "/coaching/assignments/a1"},
		{"assign", http.MethodPost, "/coaching/assignments"},
		{"invite", http.MethodPost, "/coaching/assignments/a1/invitations"},
		{"revoke", http.MethodPost, "/coaching/invitations/i1/revoke"},
		{"consent", http.MethodPost, "/coaching/drivers/d1/consent"},
		{"api-list", http.MethodGet, "/api/v1/coaching/assignments"},
		{"api-get", http.MethodGet, "/api/v1/coaching/assignments/a1"},
		{"api-drivers", http.MethodGet, "/api/v1/coaching/drivers"},
		{"api-modules", http.MethodGet, "/api/v1/coaching/modules"},
		{"api-progress", http.MethodGet, "/api/v1/coaching/drivers/d1/progress"},
		{"api-assign", http.MethodPost, "/api/v1/coaching/assignments"},
		{"api-invite", http.MethodPost, "/api/v1/coaching/assignments/a1/invitations"},
		{"api-revoke", http.MethodPost, "/api/v1/coaching/invitations/i1/revoke"},
		{"api-consent", http.MethodPost, "/api/v1/coaching/drivers/d1/consent"},
		{"monitor-page", http.MethodGet, "/coaching/monitoring"},
		{"api-monitor-list", http.MethodGet, "/api/v1/coaching/monitor-windows"},
		{"api-monitor-get", http.MethodGet, "/api/v1/coaching/monitor-windows/w1"},
		{"api-monitor-evaluate", http.MethodPost, "/api/v1/coaching/monitor-windows/w1/evaluate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := withSession(httptest.NewRequest(tc.method, tc.path, nil), "viewer-1", "viewer")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, http.StatusForbidden, w.Code)
		})
	}
}

func TestCoachingRoutes_AnonymousRedirect(t *testing.T) {
	app := newTelemetryTestApp(t, denyAuthSvc{})
	h := NewCoachingHandlers(app)
	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)

	req := httptest.NewRequest(http.MethodGet, "/coaching/", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login", w.Header().Get("Location"))
}

func seedCoachingHandlerOrg(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-A','A','tenant-A'),('tenant-B','B','tenant-B')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, email, license_number, license_expiry, status, coaching_opt_in)
		VALUES ('drv-A','tenant-A','DRV-A','Ravi','Kumar','+919800000011','ravi@example.com','DL-A',date('now','+2 year'),'available',1),
		       ('drv-B','tenant-B','DRV-B','Sita','Devi','+919800000012','sita@example.com','DL-B',date('now','+2 year'),'available',1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, email, password_hash, name, role_id, tenant_id) VALUES
		('user-A','coach-h-a@example.com','x','Coach A',1,'tenant-A'),
		('user-B','coach-h-b@example.com','x','Coach B',1,'tenant-B')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coaching_modules
		(id, tenant_id, code, title, description, category, source, default_locale,
		 duration_seconds, content_json, quiz_pass_percent, acknowledgement_required, status)
		VALUES ('mod-A','tenant-A','SAFE-H','Handler module','desc','SAFETY','LIBRARY','en',60,
		'[{"type":"policy","title":"Policy","body":"Keep distance."},{"type":"quiz","title":"Check","question":"Safe gap?","options":["One second","Three seconds"],"correct_index":1},{"type":"ack","title":"Ack","body":"I will."}]',
		80, 1, 'PUBLISHED')`)
	require.NoError(t, err)
}

func TestCoachingAssignment_CreateAndList(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	seedCoachingHandlerOrg(t, db)
	h := NewCoachingHandlers(app)

	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)

	form := url.Values{"driver_id": {"drv-A"}, "module_id": {"mod-A"}}
	req := withCoachingSession(httptest.NewRequest(http.MethodPost, "/coaching/assignments", strings.NewReader(form.Encode())), "user-A", "tenant-A")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code)
	loc := w.Header().Get("Location")
	require.Contains(t, loc, "/coaching/assignments/")

	req = withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/", nil), "user-A", "tenant-A")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Handler module")
	assert.Contains(t, w.Body.String(), "Ravi Kumar")
}

func TestCoachingAssignment_TenantScoped404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	seedCoachingHandlerOrg(t, db)

	h := NewCoachingHandlers(app)
	a, err := h.service().Assign(context.Background(), "tenant-A", coaching.AssignInput{DriverID: "drv-A", ModuleID: "mod-A"})
	require.NoError(t, err)

	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)

	req := withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/assignments/"+a.ID, nil), "user-A", "tenant-A")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Handler module")

	req = withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/assignments/"+a.ID, nil), "user-B", "tenant-B")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.NotContains(t, w.Body.String(), "Handler module")
}

func TestCoachingPublic_TokenLandingQuizAndAck(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	seedCoachingHandlerOrg(t, db)
	h := NewCoachingHandlers(app)

	a, err := h.service().Assign(context.Background(), "tenant-A", coaching.AssignInput{DriverID: "drv-A", ModuleID: "mod-A"})
	require.NoError(t, err)
	_, raw, err := h.service().CreateInvitation(context.Background(), "tenant-A", a.ID, coaching.ChannelWhatsApp)
	require.NoError(t, err)

	r := coachingTestRouter(h)

	// Anonymous access to the landing page.
	req := httptest.NewRequest(http.MethodGet, "/coach/"+raw, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Handler module")

	// Wrong quiz answer keeps the page open with the score.
	form := url.Values{"q_1": {"0"}}
	req = httptest.NewRequest(http.MethodPost, "/coach/"+raw+"/quiz", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "need 80%")

	// Correct answer completes the module.
	form = url.Values{"q_1": {"1"}}
	req = httptest.NewRequest(http.MethodPost, "/coach/"+raw+"/quiz", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)

	// Acknowledgement is now offered and recorded.
	req = httptest.NewRequest(http.MethodPost, "/coach/"+raw+"/ack", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)

	got, err := h.service().GetAssignment(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	assert.Equal(t, coaching.StatusAcknowledged, got.Status)
	assert.NotNil(t, got.AcknowledgedAt)
}

func TestCoachingPublic_UnknownToken404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	h := NewCoachingHandlers(app)
	r := coachingTestRouter(h)

	req := httptest.NewRequest(http.MethodGet, "/coach/doesnotexist", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.NotContains(t, w.Body.String(), "Handler module")
}

func TestCoachingMonitoring_APIAndTenantScoped404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	seedCoachingHandlerOrg(t, db)
	h := NewCoachingHandlers(app)

	a, err := h.service().Assign(context.Background(), "tenant-A", coaching.AssignInput{DriverID: "drv-A", ModuleID: "mod-A"})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE coaching_assignments SET status = 'COMPLETED', completed_at = datetime('now','-30 days') WHERE id = $1`, a.ID)
	require.NoError(t, err)
	window, _, err := h.service().EnsureMonitorWindow(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	require.NotNil(t, window)

	r := coachingTestRouter(h)
	call := func(user, tenant, method, path string) *httptest.ResponseRecorder {
		req := withCoachingSession(httptest.NewRequest(method, path, nil), user, tenant)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Console page renders the window.
	w := call("user-A", "tenant-A", http.MethodGet, "/coaching/monitoring")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), window.ID)

	// API list + detail scoped to the tenant.
	w = call("user-A", "tenant-A", http.MethodGet, "/api/v1/coaching/monitor-windows")
	require.Equal(t, http.StatusOK, w.Code)
	var list struct {
		Windows []coaching.MonitorWindow `json:"windows"`
		Total   int                      `json:"total"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, 1, list.Total)

	// Cross-tenant probes are 404, never another org's window.
	w = call("user-B", "tenant-B", http.MethodGet, "/api/v1/coaching/monitor-windows/"+window.ID)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = call("user-B", "tenant-B", http.MethodPost, "/api/v1/coaching/monitor-windows/"+window.ID+"/evaluate")
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Owner can evaluate (window is long finished).
	w = call("user-A", "tenant-A", http.MethodPost, "/api/v1/coaching/monitor-windows/"+window.ID+"/evaluate")
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestCoachingAssignmentDetail_ShowsTriggerAndMonitorOutcome(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	seedCoachingHandlerOrg(t, db)
	h := NewCoachingHandlers(app)

	a, err := h.service().Assign(context.Background(), "tenant-A", coaching.AssignInput{
		DriverID: "drv-A", ModuleID: "mod-A", Source: coaching.SourceRiskEvent, TriggerEventID: "evt-risk-1",
	})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE coaching_assignments SET status = 'COMPLETED', completed_at = datetime('now','-31 days') WHERE id = $1`, a.ID)
	require.NoError(t, err)
	window, _, err := h.service().EnsureMonitorWindow(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE coaching_monitor_windows SET outcome = 'IMPROVED' WHERE id = $1`, window.ID)
	require.NoError(t, err)

	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)
	req := withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/assignments/"+a.ID, nil), "user-A", "tenant-A")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "evt-risk-1")
	assert.Contains(t, w.Body.String(), "IMPROVED")
	assert.Contains(t, w.Body.String(), "30d pre / 30d post")
}
