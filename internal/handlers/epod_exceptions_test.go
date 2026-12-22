package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/epod"
	"transport-app/internal/shared"
)

func epodTestRouter(t *testing.T, app *App, session *auth.SessionData, tenant string) http.Handler {
	t.Helper()
	authSvc, err := auth.NewCasbinAuthorizationService(app.DB)
	require.NoError(t, err)
	app.AuthSrv = authSvc
	if app.EPODExceptions == nil {
		app.EPODExceptions = NewEPODExceptionHandlers(app, epod.NewService(app.DB))
	}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			if session != nil {
				ctx = context.WithValue(ctx, auth.ContextUser, session)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/epod-exceptions", app.EPODExceptions.Routes)
	return r
}

func seedEPODRBACUsers(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT OR IGNORE INTO users
		(id, name, email, password_hash, role_id, status, tenant_id)
		VALUES ('u-admin','Admin','admin@epod.test','hash',1,'active','tenant-a'),
		       ('u-disp','Dispatcher','disp@epod.test','hash',2,'active','tenant-a'),
		       ('u-acct','Accountant','acct@epod.test','hash',3,'active','tenant-a'),
		       ('u-view','Viewer','view@epod.test','hash',4,'active','tenant-a')`)
	require.NoError(t, err)
}

func seedEPODException(t *testing.T, db *sql.DB, tenant, id, dedupe string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO epod_exceptions
		(id, tenant_id, trip_id, stop_id, exception_type, severity, status, assigned_to,
		 evidence_json, dedupe_key, sla_hours, due_at)
		VALUES (?, ?, 'trip-a', 'stop-a', 'missing_signature', 'medium', 'open', 'consignee',
			'{"pod_url":"/uploads/pod/x.jpg"}', ?, 24, datetime('now', '+1 day'))`,
		id, tenant, dedupe)
	require.NoError(t, err)
}

func doEPOD(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestEPODExceptionRoutesRBAC pins the reused trip permissions: trips:read for
// the queue/API, trips:update for every decision.
func TestEPODExceptionRoutesRBAC(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedEPODRBACUsers(t, dbConn)

	accountant := epodTestRouter(t, app, &auth.SessionData{UserID: "u-acct", Role: "accountant"}, "tenant-a")
	assert.Equal(t, http.StatusForbidden, doEPOD(t, accountant, http.MethodGet, "/epod-exceptions/").Code,
		"accountant holds no trips:read")

	viewer := epodTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	assert.Equal(t, http.StatusOK, doEPOD(t, viewer, http.MethodGet, "/epod-exceptions/").Code)
	assert.Equal(t, http.StatusForbidden, doEPOD(t, viewer, http.MethodPost, "/epod-exceptions/x/ack").Code,
		"viewer has trips:read but not trips:update")
	assert.Equal(t, http.StatusForbidden, doEPOD(t, viewer, http.MethodPost, "/epod-exceptions/escalate").Code)

	dispatcher := epodTestRouter(t, app, &auth.SessionData{UserID: "u-disp", Role: "dispatcher"}, "tenant-a")
	assert.NotEqual(t, http.StatusForbidden,
		doEPOD(t, dispatcher, http.MethodPost, "/epod-exceptions/x/ack").Code,
		"dispatcher holds trips:update (handler then reports the missing case)")
}

// TestEPODExceptionCrossTenant404 proves a guessable exception id from another
// organization is indistinguishable from a missing one, on page and API.
func TestEPODExceptionCrossTenant404(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedEPODRBACUsers(t, dbConn)
	seedEPODException(t, dbConn, "tenant-b", "ex-b", "stop-b:missing_signature")

	router := epodTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	assert.Equal(t, http.StatusNotFound, doEPOD(t, router, http.MethodGet, "/epod-exceptions/ex-b").Code)
	assert.Equal(t, http.StatusNotFound, doEPOD(t, router, http.MethodGet, "/epod-exceptions/api/exceptions/ex-b").Code)

	seedEPODException(t, dbConn, "tenant-a", "ex-a", "stop-a:missing_signature")
	assert.Equal(t, http.StatusOK, doEPOD(t, router, http.MethodGet, "/epod-exceptions/ex-a").Code)

	rec := doEPOD(t, router, http.MethodGet, "/epod-exceptions/api/exceptions")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "ex-a")
	assert.NotContains(t, rec.Body.String(), "ex-b", "tenant B's exception never leaks into tenant A's API")
}

// TestEPODExceptionResolveAudit drives the write path end to end.
func TestEPODExceptionResolveAudit(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedEPODRBACUsers(t, dbConn)
	seedEPODException(t, dbConn, "tenant-a", "ex-a", "stop-a:missing_signature")

	router := epodTestRouter(t, app, &auth.SessionData{UserID: "u-disp", Role: "dispatcher"}, "tenant-a")
	req := httptest.NewRequest(http.MethodPost, "/epod-exceptions/ex-a/resolve",
		strings.NewReader("action=accept&reason=ok"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusSeeOther, rec.Code)

	var status string
	require.NoError(t, dbConn.QueryRow(`SELECT status FROM epod_exceptions WHERE id='ex-a'`).Scan(&status))
	assert.Equal(t, "resolved", status)
	var actions int
	require.NoError(t, dbConn.QueryRow(`SELECT COUNT(*) FROM epod_exception_actions
		WHERE exception_id='ex-a' AND action='accept'`).Scan(&actions))
	assert.Equal(t, 1, actions)
}
