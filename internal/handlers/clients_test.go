package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	clientapp "transport-app/internal/client"
)

func clientRouter(t *testing.T, authSrv *mockAuthSvc) (*App, chi.Router) {
	t.Helper()
	db := newCustomersSelectedDB(t)
	app := newCustomersSelectedApp(t, db, authSrv)
	r := chi.NewRouter()
	r.Route("/clients", NewClientHandlers(app).Routes)
	return app, r
}

func TestClientHandlersRBACAndTenantIsolation(t *testing.T) {
	allowed := &mockAuthSvc{allowed: map[string]bool{"user-1:customers:read": true, "user-1:customers:create": true}}
	app, r := clientRouter(t, allowed)

	c, err := clientapp.NewService(app.DB).Create(t.Context(), "1", clientapp.CreateClientInput{
		Code: "ACME", Name: "Acme 3PL", BillingCycle: "monthly", CreditLimit: 5000,
	})
	require.NoError(t, err)

	t.Run("list JSON with permission", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/clients/", nil)
		req.Header.Set("Accept", "application/json")
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, withTenantSession(req, "1", "user-1", "admin"))
		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Contains(t, rr.Body.String(), "Acme 3PL")
	})

	t.Run("list without permission is forbidden", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/clients/", nil)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, withTenantSession(req, "1", "user-2", "admin"))
		assert.Equal(t, http.StatusForbidden, rr.Code)
	})

	t.Run("cross-tenant detail is 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/clients/"+c.ID, nil)
		req.Header.Set("Accept", "application/json")
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, withTenantSession(req, "2", "user-1", "admin"))
		assert.Equal(t, http.StatusNotFound, rr.Code)
	})

	t.Run("cross-tenant list is empty", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/clients/", nil)
		req.Header.Set("Accept", "application/json")
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, withTenantSession(req, "2", "user-1", "admin"))
		assert.Equal(t, http.StatusOK, rr.Code)
		var body struct {
			Clients []clientapp.Client `json:"clients"`
			Total   int                `json:"total"`
		}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
		assert.Zero(t, body.Total)
		assert.Empty(t, body.Clients)
	})

	t.Run("create JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/clients/", strings.NewReader(`{"code":"BETA","name":"Beta 3PL","billing_cycle":"quarterly","credit_limit":2500}`))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, withTenantSession(req, "1", "user-1", "admin"))
		assert.Equal(t, http.StatusCreated, rr.Code)
		assert.Contains(t, rr.Body.String(), "Beta 3PL")
	})
}
