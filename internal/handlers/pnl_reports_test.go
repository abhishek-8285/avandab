package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
)

// TestPnLPage_RouteVehicleTabsAndAIReports proves the P&L page renders the
// dimension tabs with rollup rows and the saved AI report list, tenant-scoped.
func TestPnLPage_RouteVehicleTabsAndAIReports(t *testing.T) {
	db := newTenantsTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('t1', 'Tenant 1', 't1'), ('t2', 'Tenant 2', 't2')`)
	require.NoError(t, err)
	app := newTenantsTestApp(t, db, &mockAuthSvc{}, false)
	h := NewFounderHandlers(app, nil, nil, &mockAuthSvc{})

	_, err = db.Exec(`INSERT INTO pnl_dimension_daily
		(id, tenant_id, snapshot_date, dimension, dimension_id, dimension_label,
		 revenue, direct_cost, margin, trip_count)
		VALUES ('d1', 't1', '2026-01-05', 'route', 'r1', 'Delhi → Jaipur', 15000, 2800, 12200, 2),
		       ('d2', 't1', '2026-01-05', 'vehicle', 'v1', 'MH-01-AA-1111', 15000, 2800, 12200, 2),
		       ('d3', 't2', '2026-01-05', 'route', 'r9', 'Other Tenant Route', 77777, 0, 77777, 1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO pnl_ai_reports
		(id, tenant_id, title, from_date, to_date, snapshot_hash, model, ai_available, narrative, status)
		VALUES ('a1', 't1', 'P&L January', '2026-01-01', '2026-01-31', 'hash-abc', 'test-model', 1,
		        'Jaipur route carries the month.', 'pending_approval'),
		       ('a2', 't2', 'Other Tenant Report', '2026-01-01', '2026-01-31', 'hash-xyz', 'm', 0, '', 'pending_approval')`)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/pnl/dashboard?tab=route&from=2026-01-01&to=2026-01-31", nil)
	ctx := shared.ContextWithTenantID(context.Background(), shared.TenantID("t1"))
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u1", Name: "Admin", Role: "admin"})
	rec := httptest.NewRecorder()
	h.PNLDashboardPage(rec, req.WithContext(ctx))

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Delhi → Jaipur", "route rollup row renders")
	assert.Contains(t, body, "AI P&amp;L Reports")
	assert.Contains(t, body, "Jaipur route carries the month.")
	assert.NotContains(t, body, "Other Tenant Route", "no cross-tenant rollup")
	assert.NotContains(t, body, "Other Tenant Report", "no cross-tenant saved report")
}

// TestPnLPage_VehicleTab proves ?tab=vehicle switches the rollup table.
func TestPnLPage_VehicleTab(t *testing.T) {
	db := newTenantsTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ('t1', 'Tenant 1', 't1')`)
	require.NoError(t, err)
	app := newTenantsTestApp(t, db, &mockAuthSvc{}, false)
	h := NewFounderHandlers(app, nil, nil, &mockAuthSvc{})
	_, err = db.Exec(`INSERT INTO pnl_dimension_daily
		(id, tenant_id, snapshot_date, dimension, dimension_id, dimension_label, revenue, margin, trip_count)
		VALUES ('d1', 't1', '2026-01-05', 'vehicle', 'v1', 'MH-01-AA-1111', 15000, 12200, 2)`)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/pnl/dashboard?tab=vehicle&from=2026-01-01&to=2026-01-31", nil)
	ctx := shared.ContextWithTenantID(context.Background(), shared.TenantID("t1"))
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u1", Name: "Admin"})
	rec := httptest.NewRecorder()
	h.PNLDashboardPage(rec, req.WithContext(ctx))

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "MH-01-AA-1111")
}
