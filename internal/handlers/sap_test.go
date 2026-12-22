package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/integration/sap"
	"transport-app/internal/shared"
)

func newSAPHandlerTest(t *testing.T, allowed map[string]bool) (*sql.DB, *sap.Service, *SAPHandlers, *mockAuthSvc) {
	t.Helper()
	db := handlerTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	authSvc := &mockAuthSvc{allowed: allowed}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)
	app := &App{DB: db, Templates: tmpl, AuthSrv: authSvc}
	svc := sap.NewService(db, sap.NewSAPAdapter(sap.Config{}))
	h := NewSAPHandlers(app, svc, authSvc)
	return db, svc, h, authSvc
}

func sapRequestRouter(h *SAPHandlers, tenant string) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			if tenant != "" {
				ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenant))
			}
			ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: "u-1", Role: "admin", Name: "Admin"})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Group(h.Mount)
	return r
}

func TestSAPHandler_RBAC(t *testing.T) {
	_, _, h, _ := newSAPHandlerTest(t, map[string]bool{})
	denied := sapRequestRouter(h, "tenant-a")

	get := func(router http.Handler, method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}

	require.Equal(t, http.StatusForbidden, get(denied, http.MethodGet, "/api/v1/sap/status").Code)
	require.Equal(t, http.StatusForbidden, get(denied, http.MethodPost, "/api/v1/sap/sync/out/invoice").Code)
	require.Equal(t, http.StatusForbidden, get(denied, http.MethodGet, "/accounting/sap").Code)

	_, _, allowedH, _ := newSAPHandlerTest(t, map[string]bool{
		"u-1:accounting:read": true,
		"u-1:accounting:sync": true,
	})
	allowed := sapRequestRouter(allowedH, "tenant-a")

	w := get(allowed, http.MethodGet, "/api/v1/sap/status")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"adapter":"sap"`)

	w = get(allowed, http.MethodPost, "/api/v1/sap/sync/out/invoice")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = get(allowed, http.MethodGet, "/accounting/sap")
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "SAP Integration Sync")

	w = get(allowed, http.MethodPost, "/api/v1/sap/pause/out/invoice")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = get(allowed, http.MethodPost, "/api/v1/sap/resume/out/invoice")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestSAPHandler_CrossTenantMessageIs404(t *testing.T) {
	_, svc, h, _ := newSAPHandlerTest(t, map[string]bool{"u-1:accounting:read": true})
	ctxA := shared.ContextWithTenantID(context.Background(), "tenant-a")
	ctxB := shared.ContextWithTenantID(context.Background(), "tenant-b")

	msgA, _, err := svc.Enqueue(ctxA, sap.OutboundMessage{
		EntityType: sap.EntityInvoice, EntityID: "inv-a", IdempotencyKey: "invoice:inv-a",
		Payload: []byte(`{"tenant":"a"}`),
	})
	require.NoError(t, err)
	msgB, _, err := svc.Enqueue(ctxB, sap.OutboundMessage{
		EntityType: sap.EntityInvoice, EntityID: "inv-b", IdempotencyKey: "invoice:inv-b",
		Payload: []byte(`{"tenant":"b"}`),
	})
	require.NoError(t, err)

	router := sapRequestRouter(h, "tenant-a")
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	own := get("/api/v1/sap/messages/" + msgA.ID)
	require.Equal(t, http.StatusOK, own.Code, own.Body.String())
	require.Contains(t, own.Body.String(), "invoice:inv-a")
	require.NotContains(t, own.Body.String(), "invoice:inv-b")

	cross := get("/api/v1/sap/messages/" + msgB.ID)
	unknown := get("/api/v1/sap/messages/does-not-exist")
	require.Equal(t, http.StatusNotFound, cross.Code)
	require.Equal(t, http.StatusNotFound, unknown.Code)
	require.Equal(t, unknown.Body.String(), cross.Body.String(), "cross-tenant must be indistinguishable from unknown")

	page := get("/accounting/sap")
	require.Equal(t, http.StatusOK, page.Code)
	require.NotContains(t, page.Body.String(), "invoice:inv-b", "tenant B's message must not leak into A's page")
}
