package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/payroll"
	"transport-app/internal/shared"
)

// seedPayrollHandlerRun inserts a tenant-1 driver and one draft salary run.
func seedPayrollHandlerRun(t *testing.T, db *sql.DB) string {
	t.Helper()
	_, err := db.Exec(`
		INSERT OR IGNORE INTO tenants (id, name) VALUES ('1', 'Default'), ('2', 'Other');
		INSERT INTO drivers (id, driver_id, first_name, last_name, phone, tenant_id, status)
		VALUES ('drv-h1', 'DRV-H1', 'Asha', 'Rao', '9000000000', '1', 'available');
		INSERT INTO payroll_salary_runs (id, tenant_id, driver_id, period, net_amount, status, created_by)
		VALUES ('sal-h1', '1', 'drv-h1', '2026-01', 15000, 'draft', 'maker');`)
	require.NoError(t, err)
	return "sal-h1"
}

// newPayrollRouter mounts the real payroll handler on a tenant/session
// injecting router, mirroring the settlement desk test harness.
func newPayrollRouter(t *testing.T, db *sql.DB, allowed map[string]bool, tenant string) *chi.Mux {
	t.Helper()
	authSvc := &mockAuthSvc{allowed: allowed}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)
	app := &App{Templates: tmpl, AuthSrv: authSvc, DB: db}
	h := NewPayrollHandlers(app, payroll.NewService(payroll.NewRepository(db), nil, nil))

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u-1", Role: "admin"})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.RegisterAPIRoutes(r)
	r.Route("/payroll", h.Routes)
	return r
}

func TestPayrollHandler_RBAC(t *testing.T) {
	db := newSettlementUITestDB(t)
	seedPayrollHandlerRun(t, db)

	t.Run("page denied without settlements:read", func(t *testing.T) {
		r := newPayrollRouter(t, db, map[string]bool{}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/payroll", nil))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("page allowed with settlements:read", func(t *testing.T) {
		r := newPayrollRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/payroll", nil))
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "Driver Payroll")
		assert.Contains(t, w.Body.String(), "Attendance grid")
	})

	t.Run("create denied without settlements:write", func(t *testing.T) {
		r := newPayrollRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/payroll/runs", nil))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("approve denied without settlements:approve", func(t *testing.T) {
		r := newPayrollRouter(t, db, map[string]bool{
			"u-1:settlements:read": true, "u-1:settlements:write": true,
		}, "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/payroll/runs/sal-h1/approve", nil))
		assert.Equal(t, http.StatusForbidden, w.Code)
	})
}

func TestPayrollHandler_CrossTenantIs404(t *testing.T) {
	db := newSettlementUITestDB(t)
	seedPayrollHandlerRun(t, db)

	// The run belongs to tenant 1: tenant 2 must see a 404, never the row.
	r := newPayrollRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "2")

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/payroll/runs/sal-h1", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.NotContains(t, w.Body.String(), "drv-h1")

	wPage := httptest.NewRecorder()
	r.ServeHTTP(wPage, httptest.NewRequest("GET", "/payroll/runs/sal-h1", nil))
	assert.Equal(t, http.StatusNotFound, wPage.Code)
	assert.NotContains(t, wPage.Body.String(), "15000")
}

func TestPayrollHandler_JSONListAndTenantScopedRead(t *testing.T) {
	db := newSettlementUITestDB(t)
	seedPayrollHandlerRun(t, db)

	r := newPayrollRouter(t, db, map[string]bool{"u-1:settlements:read": true}, "1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/payroll/runs?period=2026-01", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"count":1`)
	assert.Contains(t, w.Body.String(), "sal-h1")

	wDetail := httptest.NewRecorder()
	r.ServeHTTP(wDetail, httptest.NewRequest("GET", "/api/v1/payroll/runs/sal-h1", nil))
	assert.Equal(t, http.StatusOK, wDetail.Code)
	assert.Contains(t, wDetail.Body.String(), "drv-h1")
}
