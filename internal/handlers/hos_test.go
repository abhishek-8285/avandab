package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
)

func withHOSRequest(r *http.Request, tenant, driverID, body string) *http.Request {
	rctx := chi.NewRouteContext()
	if driverID != "" {
		rctx.URLParams.Add("id", driverID)
	}
	ctx := context.WithValue(r.Context(), chi.RouteCtxKey, rctx)
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenant))
	return r.WithContext(ctx)
}

func seedHOSTenants(t *testing.T, app *App) {
	t.Helper()
	for _, tn := range []string{"tenant-a", "tenant-b"} {
		_, err := app.DB.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES (?, ?, ?)`, tn, tn, tn)
		require.NoError(t, err)
	}
	_, err := app.DB.Exec(`INSERT INTO drivers
		(id, driver_id, tenant_id, first_name, last_name, phone, license_number, license_expiry, status)
		VALUES ('drv-a','drv-a','tenant-a','A','Driver','111','DL-A','2030-01-01','available'),
		       ('drv-b','drv-b','tenant-b','B','Driver','222','DL-B','2030-01-01','available')`)
	require.NoError(t, err)
}

// TestHOSHandlers_TenantIsolation: a driver in another org must be
// indistinguishable from a missing one, on reads and writes.
func TestHOSHandlers_TenantIsolation(t *testing.T) {
	db := newInvoiceLineTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	seedHOSTenants(t, app)
	h := NewHOSHandlers(app)

	// Tenant A records a driving status for its own driver.
	started := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	req := withHOSRequest(httptest.NewRequest(http.MethodPost, "/api/v1/hos/drivers/drv-a/status",
		strings.NewReader(`{"status":"driving","source":"manual","started_at":"`+started+`"}`)), "tenant-a", "drv-a", "")
	w := httptest.NewRecorder()
	h.APISetStatus(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Tenant B cannot read A's driver: 404, not 403 (no existence leak).
	req = withHOSRequest(httptest.NewRequest(http.MethodGet, "/api/v1/hos/drivers/drv-a", nil), "tenant-b", "drv-a", "")
	w = httptest.NewRecorder()
	h.APIDriver(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Tenant B cannot write A's driver either.
	req = withHOSRequest(httptest.NewRequest(http.MethodPost, "/api/v1/hos/drivers/drv-a/status",
		strings.NewReader(`{"status":"off_duty"}`)), "tenant-b", "drv-a", "")
	w = httptest.NewRecorder()
	h.APISetStatus(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Board is tenant-scoped: B sees only its own driver and no violations.
	req = withHOSRequest(httptest.NewRequest(http.MethodGet, "/api/v1/hos/board", nil), "tenant-b", "", "")
	w = httptest.NewRecorder()
	h.APIBoard(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var board struct {
		Drivers    []map[string]any `json:"drivers"`
		Violations []any            `json:"violations"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &board))
	require.Len(t, board.Drivers, 1)
	assert.Equal(t, "drv-b", board.Drivers[0]["driver_id"])
	assert.Empty(t, board.Violations)

	// A's board shows the recorded driving state.
	req = withHOSRequest(httptest.NewRequest(http.MethodGet, "/api/v1/hos/board", nil), "tenant-a", "", "")
	w = httptest.NewRecorder()
	h.APIBoard(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &board))
	require.Len(t, board.Drivers, 1)
	assert.Equal(t, "driving", board.Drivers[0]["status"])
}

// TestHOSHandlers_RBAC: both the HTML board and the JSON API are guarded by
// the drivers resource, and a denied user gets 403, not a rendered page.
func TestHOSHandlers_RBAC(t *testing.T) {
	db := newInvoiceLineTestDB(t)
	app := newMaintHandlerApp(t, db, maintDenyAuthSvc{})
	h := NewHOSHandlers(app)

	router := chi.NewRouter()
	h.Routes(router)
	h.RegisterAPIRoutes(router)

	withUser := func(r *http.Request) *http.Request {
		ctx := context.WithValue(r.Context(), auth.ContextUser, &auth.SessionData{UserID: "u-deny", Role: "viewer"})
		return r.WithContext(ctx)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, withUser(httptest.NewRequest(http.MethodGet, "/", nil)))
	assert.Equal(t, http.StatusForbidden, w.Code)

	w = httptest.NewRecorder()
	router.ServeHTTP(w, withUser(httptest.NewRequest(http.MethodGet, "/api/v1/hos/board", nil)))
	assert.Equal(t, http.StatusForbidden, w.Code)
}

// TestHOSHandlers_BadInput: unknown status and backdated writes are rejected
// with a 4xx, never silently stored.
func TestHOSHandlers_BadInput(t *testing.T) {
	db := newInvoiceLineTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	seedHOSTenants(t, app)
	h := NewHOSHandlers(app)

	req := withHOSRequest(httptest.NewRequest(http.MethodPost, "/api/v1/hos/drivers/drv-a/status",
		strings.NewReader(`{"status":"napping"}`)), "tenant-a", "drv-a", "")
	w := httptest.NewRecorder()
	h.APISetStatus(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	req = withHOSRequest(httptest.NewRequest(http.MethodPost, "/api/v1/hos/drivers/drv-a/status",
		strings.NewReader(`{"status":"driving","started_at":"`+time.Now().UTC().Format(time.RFC3339)+`"}`)), "tenant-a", "drv-a", "")
	w = httptest.NewRecorder()
	h.APISetStatus(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	req = withHOSRequest(httptest.NewRequest(http.MethodPost, "/api/v1/hos/drivers/drv-a/status",
		strings.NewReader(`{"status":"off_duty","started_at":"2020-01-01T00:00:00Z"}`)), "tenant-a", "drv-a", "")
	w = httptest.NewRecorder()
	h.APISetStatus(w, req)
	assert.Equal(t, http.StatusConflict, w.Code)
}
