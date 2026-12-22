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
	"transport-app/internal/calljobs"
	"transport-app/internal/config"
	driverapp "transport-app/internal/driver/application"
	"transport-app/internal/shared"
)

type fakeCallProvider struct{}

func (fakeCallProvider) Name() string { return "fake" }

func (fakeCallProvider) PlaceCall(_ context.Context, _ calljobs.CallRequest) (string, error) {
	return "CA-handler-1", nil
}

func (fakeCallProvider) ValidateWebhook(_ string, _ map[string]string, signature string) error {
	if signature != "valid" {
		return calljobs.ErrInvalidWebhookSignature
	}
	return nil
}

func setupCallJobsTestApp(t *testing.T) (*App, *chi.Mux) {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	db := newReportsTestDB(t)
	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:dispatch:read":   true,
		"writer-user:dispatch:read":   true,
		"writer-user:dispatch:create": true,
		"writer-user:dispatch:update": true,
		"viewer-user:dispatch:read":   false,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)

	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc}
	svc := calljobs.NewService(db, calljobs.Options{
		Provider:       fakeCallProvider{},
		DriverCommands: driverapp.NewDriverAppService(db),
	})
	h := &CallJobsHandlers{App: app, Svc: svc}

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
	r.Route("/call-jobs", h.Routes)
	r.Post("/api/v1/call-jobs/webhook/twilio", h.TwilioWebhook)

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return app, r
}

func seedCallJob(t *testing.T, app *App, id, tenant, status string) {
	t.Helper()
	_, err := app.DB.Exec(`INSERT INTO call_jobs
		(id, tenant_id, purpose, recipient_type, recipient_id, recipient_name, recipient_phone,
		 phone_resolution_source, provider, status, attempts, next_attempt_at, created_at, updated_at)
		VALUES ($1, $2, 'dispatch_ai', 'driver', 'drv-1', 'Test Driver', '+919876543210',
		 'driver_profile', 'fake', $3, 0, datetime('now'), datetime('now'), datetime('now'))`,
		id, tenant, status)
	require.NoError(t, err)
}

func seedCallAttempt(t *testing.T, app *App, id, tenant, jobID, providerCallID, status string) {
	t.Helper()
	_, err := app.DB.Exec(`INSERT INTO call_attempts
		(id, tenant_id, job_id, attempt_no, provider_call_id, status, started_at, created_at)
		VALUES ($1, $2, $3, 1, $4, $5, datetime('now'), datetime('now'))`,
		id, tenant, jobID, providerCallID, status)
	require.NoError(t, err)
}

func callJobRequest(r http.Handler, method, path, tenant, user string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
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
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestCallJobsQueue_RBACAndTenantScope(t *testing.T) {
	app, r := setupCallJobsTestApp(t)
	seedCallJob(t, app, "cj-a1", "tenant-a", "queued")
	seedCallJob(t, app, "cj-b1", "tenant-b", "queued")

	rec := callJobRequest(r, http.MethodGet, "/call-jobs/", "tenant-a", "reader-user", nil, nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "cj-a1")
	assert.NotContains(t, body, "cj-b1")

	rec = callJobRequest(r, http.MethodGet, "/call-jobs/", "tenant-a", "viewer-user", nil, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = callJobRequest(r, http.MethodGet, "/call-jobs/api/jobs", "tenant-a", "reader-user", nil, nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "cj-a1")
	assert.NotContains(t, rec.Body.String(), "cj-b1")
}

func TestCallJobsDetail_CrossTenant404(t *testing.T) {
	app, r := setupCallJobsTestApp(t)
	seedCallJob(t, app, "cj-a1", "tenant-a", "queued")
	seedCallJob(t, app, "cj-b1", "tenant-b", "queued")

	rec := callJobRequest(r, http.MethodGet, "/call-jobs/cj-a1", "tenant-a", "reader-user", nil, nil)
	assert.Equal(t, http.StatusOK, rec.Code)

	rec = callJobRequest(r, http.MethodGet, "/call-jobs/cj-b1", "tenant-a", "reader-user", nil, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = callJobRequest(r, http.MethodGet, "/call-jobs/api/jobs/cj-b1", "tenant-a", "reader-user", nil, nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestCallJobsActions_RBACDialAndCancel(t *testing.T) {
	app, r := setupCallJobsTestApp(t)
	seedCallJob(t, app, "cj-a1", "tenant-a", "queued")

	// Read-only user cannot dial.
	rec := callJobRequest(r, http.MethodPost, "/call-jobs/cj-a1/dial", "tenant-a", "reader-user", url.Values{}, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Create permission dials (fake provider) and redirects to the detail page.
	rec = callJobRequest(r, http.MethodPost, "/call-jobs/cj-a1/dial", "tenant-a", "writer-user", url.Values{}, nil)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Contains(t, rec.Header().Get("Location"), "/call-jobs/cj-a1")

	var status string
	require.NoError(t, app.DB.QueryRow(`SELECT status FROM call_jobs WHERE id = 'cj-a1'`).Scan(&status))
	assert.Equal(t, calljobs.JobDialing, status)

	// Update permission cancels; read-only cannot.
	rec = callJobRequest(r, http.MethodPost, "/call-jobs/cj-a1/cancel", "tenant-a", "reader-user", url.Values{}, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = callJobRequest(r, http.MethodPost, "/call-jobs/cj-a1/cancel", "tenant-a", "writer-user", url.Values{}, nil)
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	require.NoError(t, app.DB.QueryRow(`SELECT status FROM call_jobs WHERE id = 'cj-a1'`).Scan(&status))
	assert.Equal(t, calljobs.JobCancelled, status)
}

func TestCallJobsWebhook_SignatureIdempotencyAndUnknownCall(t *testing.T) {
	app, r := setupCallJobsTestApp(t)
	seedCallJob(t, app, "cj-a1", "tenant-a", "dialing")
	seedCallAttempt(t, app, "ca-a1", "tenant-a", "cj-a1", "CA-h1", "ringing")

	form := url.Values{"CallSid": {"CA-h1"}, "CallStatus": {"in-progress"}}
	rec := callJobRequest(r, http.MethodPost, "/api/v1/call-jobs/webhook/twilio", "", "", form, nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	headers := map[string]string{"X-Twilio-Signature": "valid"}
	rec = callJobRequest(r, http.MethodPost, "/api/v1/call-jobs/webhook/twilio", "", "", form, headers)
	assert.Equal(t, http.StatusOK, rec.Code)

	var attemptStatus, jobStatus string
	require.NoError(t, app.DB.QueryRow(`SELECT status FROM call_attempts WHERE id = 'ca-a1'`).Scan(&attemptStatus))
	require.NoError(t, app.DB.QueryRow(`SELECT status FROM call_jobs WHERE id = 'cj-a1'`).Scan(&jobStatus))
	assert.Equal(t, calljobs.AttemptAnswered, attemptStatus)
	assert.Equal(t, calljobs.JobInProgress, jobStatus)

	// Duplicate delivery is harmless.
	rec = callJobRequest(r, http.MethodPost, "/api/v1/call-jobs/webhook/twilio", "", "", form, headers)
	assert.Equal(t, http.StatusOK, rec.Code)

	// Unknown provider call id is a 404, not a silent success.
	rec = callJobRequest(r, http.MethodPost, "/api/v1/call-jobs/webhook/twilio", "", "",
		url.Values{"CallSid": {"CA-unknown"}, "CallStatus": {"ringing"}}, headers)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
