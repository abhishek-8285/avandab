package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/shared"
	"transport-app/internal/voiceescalation"
)

func setupVoiceEscalationTestApp(t *testing.T) (*App, *chi.Mux, string) {
	t.Helper()
	db := newReportsTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a','Tenant A','tenant-a'), ('tenant-b','Tenant B','tenant-b')`)
	require.NoError(t, err)
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	_, err = db.Exec(`INSERT INTO alerts
		(id, source, alert_type, severity, status, dedup_key, tenant_id, ack_status,
		 severity_rank, money_at_risk, title, message, occurrences, first_seen_at, last_seen_at,
		 escalation_step, metadata, created_at, updated_at)
		VALUES ('alert-1','fuel','low_fuel','warning','open','fuel:low_fuel:veh-1','tenant-a','open',
		 4,0,'Low fuel','Low fuel',1,$1,$1,0,'{}',$1,$1)`, now)
	require.NoError(t, err)

	cfg := &config.Config{AppEnv: "testing", Port: "8080", PublicBaseURL: "https://example.test"}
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
	h := NewVoiceEscalationHandlers(app)
	app.VoiceEscalation = h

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
	r.Route("/voice-escalation", h.Routes)

	_, err = h.svc().UpsertLevel(context.Background(), voiceescalation.LevelInput{
		TenantID: "tenant-a", AlertType: "low_fuel", Severity: "warning",
		Level: 1, AfterSeconds: 0, Action: "NOTIFY",
	})
	require.NoError(t, err)
	return app, r, "alert-1"
}

func escalationRequest(r http.Handler, method, path, tenant, user string, form url.Values) *httptest.ResponseRecorder {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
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

func TestVoiceEscalationWeb_RBAC(t *testing.T) {
	_, r, alertID := setupVoiceEscalationTestApp(t)

	rec := escalationRequest(r, http.MethodGet, "/voice-escalation/", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Voice Escalation Ladder")

	rec = escalationRequest(r, http.MethodGet, "/voice-escalation/", "tenant-a", "viewer-user", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = escalationRequest(r, http.MethodPost, "/voice-escalation/levels", "tenant-a", "reader-user",
		url.Values{"alert_type": {"low_fuel"}, "level": {"2"}, "after_seconds": {"120"}, "action": {"NOTIFY"}})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = escalationRequest(r, http.MethodPost, "/voice-escalation/api/evaluate/"+alertID, "tenant-a", "reader-user", url.Values{})
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = escalationRequest(r, http.MethodPost, "/voice-escalation/levels", "tenant-a", "writer-user",
		url.Values{"alert_type": {"low_fuel"}, "level": {"2"}, "after_seconds": {"120"}, "action": {"NOTIFY"}, "enabled": {"1"}})
	assert.Equal(t, http.StatusOK, rec.Code)

	rec = escalationRequest(r, http.MethodPost, "/voice-escalation/api/evaluate/"+alertID, "tenant-a", "writer-user", url.Values{})
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"status"`)
}

func TestVoiceEscalationLogDetail_CrossTenant404(t *testing.T) {
	app, r, alertID := setupVoiceEscalationTestApp(t)
	log, err := app.VoiceEscalation.svc().Evaluate(context.Background(), "tenant-a", alertID)
	require.NoError(t, err)
	require.NotNil(t, log)

	rec := escalationRequest(r, http.MethodGet, "/voice-escalation/api/log/"+log.ID, "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), log.ID)

	rec = escalationRequest(r, http.MethodGet, "/voice-escalation/api/log/"+log.ID, "tenant-b", "reader-user", nil)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), log.ID)
}
