package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

// seedCoachingHandlerOrg creates two tenants and one generated report for
// tenant-A, returning that report's id.
func seedCoachingHandlerOrg(t *testing.T, db *sql.DB) string {
	t.Helper()
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('tenant-A', 'Coaching Handler A', 'tenant-A'),
		('tenant-B', 'Coaching Handler B', 'tenant-B')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, email, license_number, license_expiry, status)
		VALUES
		('drv-A1', 'tenant-A', 'DRV-HA1', 'Ravi', 'Kumar', '+919800000021', 'ravi-h@example.com', 'DL-HA-1', date('now','+2 year'), 'available'),
		('drv-B1', 'tenant-B', 'DRV-HB1', 'Sita', 'Devi', '+919800000022', 'sita-h@example.com', 'DL-HB-1', date('now','+2 year'), 'available')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, email, password_hash, name, role_id, tenant_id) VALUES
		('user-A', 'coach-h-a@example.com', 'x', 'Coach Admin A', 1, 'tenant-A'),
		('user-B', 'coach-h-b@example.com', 'x', 'Coach Admin B', 1, 'tenant-B')`)
	require.NoError(t, err)

	svc := coaching.NewReportService(coaching.NewReportRepository(db)).
		WithClock(func() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) })
	run, _, err := svc.GenerateWeekly(context.Background(), "tenant-A",
		time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), "TEST")
	require.NoError(t, err)
	reports, _, err := svc.ListReports(context.Background(), "tenant-A",
		coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A1"})
	require.NoError(t, err)
	require.Len(t, reports, 1)
	return reports[0].ID
}

func TestCoachingReportRoutes_RBAC(t *testing.T) {
	app := newTelemetryTestApp(t, denyAuthSvc{})
	ch := NewCoachingReportHandlers(app)

	r := chi.NewRouter()
	r.Route("/coaching-reports", ch.Routes)
	ch.RegisterAPIRoutes(r)

	cases := []struct{ name, method, path string }{
		{"dashboard", http.MethodGet, "/coaching-reports/"},
		{"report-view", http.MethodGet, "/coaching-reports/reports/r1"},
		{"generate", http.MethodPost, "/coaching-reports/generate"},
		{"retry", http.MethodPost, "/coaching-reports/reports/r1/retry"},
		{"api-runs", http.MethodGet, "/api/v1/coaching-reports/runs"},
		{"api-reports", http.MethodGet, "/api/v1/coaching-reports/reports"},
		{"api-report", http.MethodGet, "/api/v1/coaching-reports/reports/r1"},
		{"api-generate", http.MethodPost, "/api/v1/coaching-reports/generate"},
		{"api-retry", http.MethodPost, "/api/v1/coaching-reports/reports/r1/retry"},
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

func TestCoachingReports_CrossTenant404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	ch := NewCoachingReportHandlers(app)
	reportID := seedCoachingHandlerOrg(t, db)

	r := chi.NewRouter()
	ch.RegisterAPIRoutes(r)

	do := func(method, path, tenant, user string) *httptest.ResponseRecorder {
		req := withCoachingSession(httptest.NewRequest(method, path, nil), user, tenant)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Owning tenant can read the report.
	assert.Equal(t, http.StatusOK, do(http.MethodGet, "/api/v1/coaching-reports/reports/"+reportID, "tenant-A", "user-A").Code)
	// Another tenant gets 404 on read and retry (not an existence oracle).
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "/api/v1/coaching-reports/reports/"+reportID, "tenant-B", "user-B").Code)
	assert.Equal(t, http.StatusNotFound, do(http.MethodPost, "/api/v1/coaching-reports/reports/"+reportID+"/retry", "tenant-B", "user-B").Code)
	// Unknown id is the same 404.
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "/api/v1/coaching-reports/reports/nope", "tenant-A", "user-A").Code)
}

func TestCoachingReports_DashboardAndAPIList(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	ch := NewCoachingReportHandlers(app)
	seedCoachingHandlerOrg(t, db)

	r := chi.NewRouter()
	r.Route("/coaching-reports", ch.Routes)
	ch.RegisterAPIRoutes(r)

	req := withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching-reports/", nil), "user-A", "tenant-A")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Coaching Reports")
	assert.Contains(t, w.Body.String(), "Ravi Kumar")

	// API list is tenant-scoped: tenant-B has no reports.
	req = withCoachingSession(httptest.NewRequest(http.MethodGet, "/api/v1/coaching-reports/reports", nil), "user-B", "tenant-B")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"total":0`)
}
