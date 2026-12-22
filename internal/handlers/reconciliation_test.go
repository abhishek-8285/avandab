package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/reconciliation"
	"transport-app/internal/shared"
)

type stubReconRecorder struct{ calls int }

func (s *stubReconRecorder) RecordPayment(context.Context, reconciliation.MatchPayment) error {
	s.calls++
	return nil
}

// reconciliationTestRouter mounts the real Routes with per-request tenant and
// session, mirroring the production middleware stack.
func reconciliationTestRouter(t *testing.T, app *App, userID, tenantID string, allowed map[string]bool) http.Handler {
	t.Helper()
	app.AuthSrv = &mockAuthSvc{allowed: allowed}
	app.Reconciliation = &ReconciliationHandlers{App: app, Payments: &stubReconRecorder{}}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenantID))
			if userID != "" {
				ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: "admin"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/reconciliation", app.Reconciliation.Routes)
	return r
}

func doRecon(h http.Handler, method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestReconciliationRoutesRBAC(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()

	// No payments permission: both read and write surfaces are forbidden.
	none := reconciliationTestRouter(t, app, "u-none", "1", map[string]bool{})
	assert.Equal(t, http.StatusForbidden, doRecon(none, http.MethodGet, "/reconciliation/").Code)
	assert.Equal(t, http.StatusForbidden, doRecon(none, http.MethodPost, "/reconciliation/i1/proposals/p1/accept").Code)
	assert.Equal(t, http.StatusForbidden, doRecon(none, http.MethodPost, "/reconciliation/i1/match").Code)

	// payments:read opens the queue but not the decisions.
	reader := reconciliationTestRouter(t, app, "u-reader", "1", map[string]bool{"u-reader:payments:read": true})
	assert.Equal(t, http.StatusOK, doRecon(reader, http.MethodGet, "/reconciliation/").Code)
	assert.Equal(t, http.StatusOK, doRecon(reader, http.MethodGet, "/reconciliation/api/items").Code)
	assert.Equal(t, http.StatusForbidden, doRecon(reader, http.MethodPost, "/reconciliation/i1/proposals/p1/accept").Code)

	// payments:update passes the gate; the handler then reports the missing item.
	writer := reconciliationTestRouter(t, app, "u-writer", "1", map[string]bool{
		"u-writer:payments:read": true, "u-writer:payments:update": true,
	})
	assert.NotEqual(t, http.StatusForbidden,
		doRecon(writer, http.MethodPost, "/reconciliation/i1/proposals/p1/accept").Code)
	assert.Equal(t, http.StatusOK, doRecon(writer, http.MethodGet, "/reconciliation/").Code)
}

func TestReconciliationItemCrossTenant404(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()

	_, err := dbConn.Exec(`INSERT OR IGNORE INTO tenants (id, name) VALUES ('2', 'Other Tenant')`)
	require.NoError(t, err)
	_, err = dbConn.Exec(`INSERT INTO reconciliation_items
		(id, tenant_id, source, source_ref, amount_minor, occurred_at)
		VALUES ('item-t2', '2', 'bank_statement', 'UTR-X', 100, '2026-12-01T10:00:00Z')`)
	require.NoError(t, err)
	_, err = dbConn.Exec(`INSERT INTO reconciliation_proposals
		(id, tenant_id, item_id, confidence, match_type, status, target_table, target_id, score_details, decided_by, decided_at)
		VALUES ('prop-t2', '2', 'item-t2', 0.8, 'fuzzy', 'accepted', 'invoices', 'inv-x',
		        '{"reason":"amount matches"}', 'admin', '2026-12-01T11:00:00Z')`)
	require.NoError(t, err)

	// Tenant 1 must not see tenant 2's item.
	other := reconciliationTestRouter(t, app, "u-admin", "1", map[string]bool{"u-admin:payments:read": true})
	assert.Equal(t, http.StatusNotFound, doRecon(other, http.MethodGet, "/reconciliation/item-t2").Code)
	assert.Equal(t, http.StatusNotFound, doRecon(other, http.MethodGet, "/reconciliation/api/items/item-t2").Code)

	// Tenant 2 sees its own item.
	own := reconciliationTestRouter(t, app, "u-admin", "2", map[string]bool{"u-admin:payments:read": true})
	assert.Equal(t, http.StatusOK, doRecon(own, http.MethodGet, "/reconciliation/item-t2").Code)
}
