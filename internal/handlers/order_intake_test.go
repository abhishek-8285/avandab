package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/orderintake"
)

func newOrderIntakeApp(t *testing.T, authSrv *mockAuthSvc) (*App, *chi.Mux) {
	t.Helper()
	db := newVehiclesSelectedDB(t)
	if authSrv == nil {
		authSrv = &mockAuthSvc{}
	}
	app := newVehiclesSelectedApp(t, db, authSrv)
	app.OrderIntake = NewOrderIntakeHandlers(app, nil, "hook-secret")

	r := chi.NewRouter()
	r.Route("/order-intake", app.OrderIntake.Routes)
	app.OrderIntake.RegisterAPIRoutes(r)
	r.Post("/api/v1/webhooks/order-intake/email", app.OrderIntake.EmailWebhook)
	return app, r
}

func intakeRequest(method, target string, body *bytes.Buffer, contentType, tenant, user string) *http.Request {
	var req *http.Request
	if body != nil {
		req = httptest.NewRequest(method, target, body)
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return withVehicleTenantSession(req, tenant, user, "admin")
}

const intakeJSON = `{"order_id":"PO-H1","customer":"Acme","pickup_address":"Mumbai","drop_address":"Pune","cargo":"Steel","pickup_date":"2026-12-21"}`

func TestOrderIntake_RBAC(t *testing.T) {
	app, r := newOrderIntakeApp(t, &mockAuthSvc{allowed: map[string]bool{}})

	// No intake permission at all: the inbox is forbidden.
	req := intakeRequest(http.MethodGet, "/order-intake/", nil, "", "1", "user-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	// Read opens the page but not ingest.
	app.AuthSrv = &mockAuthSvc{allowed: map[string]bool{"user-1:order_intake:read": true}}
	req = intakeRequest(http.MethodGet, "/order-intake/", nil, "", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	req = intakeRequest(http.MethodPost, "/order-intake/ingest", bytes.NewBufferString(intakeJSON), "application/json", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	// Create permission unlocks ingest.
	app.AuthSrv = &mockAuthSvc{allowed: map[string]bool{"user-1:order_intake:create": true}}
	req = intakeRequest(http.MethodPost, "/order-intake/ingest", bytes.NewBufferString(intakeJSON), "application/json", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	// Convert without the convert permission stays forbidden.
	var out struct {
		Results []orderintake.IngestResult `json:"results"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	require.Len(t, out.Results, 1)
	req = intakeRequest(http.MethodPost, "/api/v1/order-intake/"+out.Results[0].Order.ID+"/convert", nil, "", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestOrderIntake_CrossTenant404(t *testing.T) {
	_, r := newOrderIntakeApp(t, &mockAuthSvc{})

	req := intakeRequest(http.MethodPost, "/order-intake/ingest", bytes.NewBufferString(intakeJSON), "application/json", "1", "user-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var out struct {
		Results []orderintake.IngestResult `json:"results"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
	id := out.Results[0].Order.ID

	// Same id from another tenant: the repository hides it, handler answers 404.
	req = intakeRequest(http.MethodGet, "/api/v1/order-intake/"+id, nil, "", "2", "user-2")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Owner still reads it.
	req = intakeRequest(http.MethodGet, "/api/v1/order-intake/"+id, nil, "", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestOrderIntake_EmailWebhookIdempotent(t *testing.T) {
	_, r := newOrderIntakeApp(t, &mockAuthSvc{})
	body := `{"from":"ops@acme.example","subject":"Order PO-9","body":"customer: Acme\npickup address: Mumbai\ndrop: Pune\ncargo: Steel\npickup date: 2026-12-21","message_id":"m-1","tenant_id":"1"}`

	post := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/order-intake/email", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Tenant-ID", "1")
		if token != "" {
			req.Header.Set("X-Intake-Token", token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	assert.Equal(t, http.StatusUnauthorized, post("").Code)
	assert.Equal(t, http.StatusUnauthorized, post("wrong").Code)

	first := post("hook-secret")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	second := post("hook-secret")
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())

	var a, b struct {
		Results []orderintake.IngestResult `json:"results"`
	}
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &a))
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &b))
	require.Len(t, a.Results, 1)
	require.Len(t, b.Results, 1)
	assert.Equal(t, a.Results[0].Order.ID, b.Results[0].Order.ID, "a replayed mail returns the first row")
	assert.True(t, b.Results[0].Replay)
}
