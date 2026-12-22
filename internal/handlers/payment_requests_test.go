package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
)

func payReqTestRouter(t *testing.T, app *App, session *auth.SessionData, tenant string) http.Handler {
	t.Helper()
	authSvc, err := auth.NewCasbinAuthorizationService(app.DB)
	require.NoError(t, err)
	app.AuthSrv = authSvc
	if app.Invoices == nil {
		app.Invoices = &InvoiceHandlers{App: app}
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
	r.Route("/invoices", app.Invoices.Routes)
	return r
}

func seedPayReqInvoice(t *testing.T, db *sql.DB, tenant, invID, custID, number string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO customers (id, name, email, phone, tenant_id)
		VALUES (?, ?, ?, '+919000000010', ?)`, custID, "Customer "+custID, custID+"@test.example", tenant)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO invoices
		(id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total,
		 payment_status, tenant_id, paid_amount, due_date, status)
		VALUES (?, ?, ?, ?, 1000, 0, 0, 1000, 'pending', ?, 0, '2026-02-01', 'outstanding')`,
		invID, number, "bk-"+invID, custID, tenant)
	require.NoError(t, err)
}

func doPayReq(t *testing.T, h http.Handler, method, target, body, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestPaymentRequestRoutes_RBAC pins the reused gates: invoices:read to view,
// invoices:update to send, settings:update (admin-only) to change cadence.
func TestPaymentRequestRoutes_RBAC(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedCollectionRBACUsers(t, dbConn)
	seedPayReqInvoice(t, dbConn, "tenant-a", "inv-pr-a", "cust-pr-a", "INV-PR-A")

	viewer := payReqTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	assert.Equal(t, http.StatusOK, doPayReq(t, viewer, http.MethodGet, "/invoices/inv-pr-a/payment-requests", "", "").Code)
	assert.Equal(t, http.StatusOK, doPayReq(t, viewer, http.MethodGet, "/invoices/payment-request-settings", "", "").Code)
	assert.Equal(t, http.StatusForbidden, doPayReq(t, viewer, http.MethodPost, "/invoices/inv-pr-a/payment-requests", "channel=email", "application/x-www-form-urlencoded").Code)
	assert.Equal(t, http.StatusForbidden, doPayReq(t, viewer, http.MethodPost, "/invoices/payment-request-settings", "enabled=true", "application/x-www-form-urlencoded").Code)

	accountant := payReqTestRouter(t, app, &auth.SessionData{UserID: "u-acct", Role: "accountant"}, "tenant-a")
	rec := doPayReq(t, accountant, http.MethodPost, "/invoices/inv-pr-a/payment-requests", "channel=email", "application/x-www-form-urlencoded")
	assert.Equal(t, http.StatusCreated, rec.Code)
	rec = doPayReq(t, accountant, http.MethodPost, "/invoices/inv-pr-a/payment-requests", "channel=email", "application/x-www-form-urlencoded")
	assert.Equal(t, http.StatusOK, rec.Code, "same invoice+channel+day returns the existing row")
	assert.Contains(t, rec.Body.String(), `"duplicate":true`)

	admin := payReqTestRouter(t, app, &auth.SessionData{UserID: "u-admin", Role: "admin"}, "tenant-a")
	rec = doPayReq(t, admin, http.MethodPost, "/invoices/payment-request-settings",
		url.Values{"enabled": {"true"}, "before_due_days": {"2"}, "overdue_cadence_days": {"5"}, "channels": {"email"}}.Encode(),
		"application/x-www-form-urlencoded")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"before_due_days":2`)
}

// TestPaymentRequestRoutes_CrossTenant404 proves ids are not an
// authorization boundary: another org's invoice is a 404, never a send.
func TestPaymentRequestRoutes_CrossTenant404(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedCollectionRBACUsers(t, dbConn)
	seedPayReqInvoice(t, dbConn, "tenant-b", "inv-pr-b", "cust-pr-b", "INV-PR-B")

	viewer := payReqTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	assert.Equal(t, http.StatusNotFound, doPayReq(t, viewer, http.MethodGet, "/invoices/inv-pr-b/payment-requests", "", "").Code)

	accountant := payReqTestRouter(t, app, &auth.SessionData{UserID: "u-acct", Role: "accountant"}, "tenant-a")
	assert.Equal(t, http.StatusNotFound, doPayReq(t, accountant, http.MethodPost, "/invoices/inv-pr-b/payment-requests", "channel=email", "application/x-www-form-urlencoded").Code)
}
