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
	"transport-app/internal/collection"
	"transport-app/internal/shared"
)

func collectionsTestRouter(t *testing.T, app *App, session *auth.SessionData, tenant string) http.Handler {
	t.Helper()
	authSvc, err := auth.NewCasbinAuthorizationService(app.DB)
	require.NoError(t, err)
	app.AuthSrv = authSvc
	if app.Collections == nil {
		app.Collections = NewCollectionHandlers(app, collection.NewService(app.DB))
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
	r.Route("/collections", app.Collections.Routes)
	return r
}

func seedCollectionRBACUsers(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT OR IGNORE INTO users
		(id, name, email, password_hash, role_id, status, tenant_id)
		VALUES ('u-admin','Admin','admin@coll.test','hash',1,'active','tenant-a'),
		       ('u-disp','Dispatcher','disp@coll.test','hash',2,'active','tenant-a'),
		       ('u-acct','Accountant','acct@coll.test','hash',3,'active','tenant-a'),
		       ('u-view','Viewer','view@coll.test','hash',4,'active','tenant-a')`)
	require.NoError(t, err)
}

func seedCollectionCase(t *testing.T, db *sql.DB, tenant, caseID, invID, customerID, number string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO customers (id, name, phone, tenant_id) VALUES (?, ?, '+919000000002', ?)`,
		customerID, "Customer "+customerID, tenant)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO invoices
		(id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total,
		 payment_status, tenant_id, paid_amount, due_date, status)
		VALUES (?, ?, ?, ?, 1000, 0, 0, 1000, 'pending', ?, 0, NULL, 'outstanding')`,
		invID, number, "bk-"+invID, customerID, tenant)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO collection_cases
		(id, tenant_id, invoice_id, customer_id, status, priority, outstanding_minor)
		VALUES (?, ?, ?, ?, 'open', 'normal', 100000)`, caseID, tenant, invID, customerID)
	require.NoError(t, err)
}

func doCollection(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestCollectionRoutes_RBAC pins the reused permission gates: invoices:read
// for the desk, invoices:update for writes, settings:update (admin-only) for
// the sweep trigger.
func TestCollectionRoutes_RBAC(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedCollectionRBACUsers(t, dbConn)

	dispatcher := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-disp", Role: "dispatcher"}, "tenant-a")
	assert.Equal(t, http.StatusForbidden, doCollection(t, dispatcher, http.MethodGet, "/collections/").Code,
		"dispatcher has no invoices:read")

	viewer := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	assert.Equal(t, http.StatusOK, doCollection(t, viewer, http.MethodGet, "/collections/").Code)
	assert.Equal(t, http.StatusForbidden, doCollection(t, viewer, http.MethodPost, "/collections/cases/x/promise").Code,
		"viewer has invoices:read but not invoices:update")
	assert.Equal(t, http.StatusForbidden, doCollection(t, viewer, http.MethodPost, "/collections/sweep").Code)

	accountant := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-acct", Role: "accountant"}, "tenant-a")
	assert.NotEqual(t, http.StatusForbidden, doCollection(t, accountant, http.MethodPost, "/collections/cases/x/promise").Code,
		"accountant holds invoices:update (handler then reports the missing case)")
	assert.Equal(t, http.StatusForbidden, doCollection(t, accountant, http.MethodPost, "/collections/sweep").Code,
		"sweep is admin-only")

	admin := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-admin", Role: "admin"}, "tenant-a")
	assert.NotEqual(t, http.StatusForbidden, doCollection(t, admin, http.MethodPost, "/collections/sweep").Code,
		"admin holds settings:update")
}

// TestCollectionListJSON_TenantScoped proves the desk never returns another
// organization's cases even when ids are guessable.
func TestCollectionListJSON_TenantScoped(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedCollectionRBACUsers(t, dbConn)
	seedCollectionCase(t, dbConn, "tenant-a", "case-a", "inv-a", "cust-a", "INV-A")
	seedCollectionCase(t, dbConn, "tenant-b", "case-b", "inv-b", "cust-b", "INV-B")

	viewer := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	rec := doCollection(t, viewer, http.MethodGet, "/collections/api/cases")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "case-a")
	assert.Contains(t, body, "INV-A")
	assert.NotContains(t, body, "case-b")
	assert.NotContains(t, body, "INV-B")

	// Detail is tenant-scoped too: tenant B's case is a 404 for tenant A.
	assert.Equal(t, http.StatusNotFound,
		doCollection(t, viewer, http.MethodGet, "/collections/cases/case-b").Code)

	other := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-b")
	rec = doCollection(t, other, http.MethodGet, "/collections/api/cases")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.True(t, strings.Contains(rec.Body.String(), "case-b"))
	assert.False(t, strings.Contains(rec.Body.String(), "case-a"))
}
