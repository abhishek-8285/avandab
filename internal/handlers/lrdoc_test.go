package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/shared"
)

func setupLRDocTestApp(t *testing.T) (*App, *chi.Mux) {
	t.Helper()
	db := newReportsTestDB(t)
	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"authorized-user:documents:read":   true,
		"authorized-user:documents:upload": true,
		"viewer-user:documents:read":       true,
		"viewer-user:documents:upload":     false,
	}}
	app := &App{
		DB:      db,
		Config:  &config.Config{AppEnv: "testing"},
		AuthSrv: authSvc,
	}
	app.LRDocs = NewLRDocHandlers(app)

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			userID := req.Header.Get("X-Test-User")
			tenant := req.Header.Get("X-Test-Tenant")
			if tenant == "" {
				tenant = string(shared.DefaultTenant)
			}
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			if userID != "" {
				ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: "dispatcher"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	app.LRDocs.RegisterAPIRoutes(r)
	return app, r
}

func doDocReq(t *testing.T, r http.Handler, method, path, user, tenant string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	req.Header.Set("X-Test-Tenant", tenant)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestLRDocAPI_RBACAndCrossTenant404(t *testing.T) {
	app, r := setupLRDocTestApp(t)
	_, err := app.DB.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-lr-a', 'A', 'lr-a'), ('tenant-lr-b', 'B', 'lr-b')`)
	require.NoError(t, err)

	body := []byte(`{"consignor_name":"Shipper","consignee_name":"Receiver","material_description":"Coils","packages":2,"weight_kg":10,"freight_amount":500}`)

	// Viewer has read but not upload -> 403 on create.
	rec := doDocReq(t, r, http.MethodPost, "/api/v1/transport-documents/lr", "viewer-user", "tenant-lr-a", body)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Authorized create.
	rec = doDocReq(t, r, http.MethodPost, "/api/v1/transport-documents/lr", "authorized-user", "tenant-lr-a", body)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var created struct {
		LR struct {
			ID       string `json:"id"`
			LRNumber string `json:"lr_number"`
		} `json:"lr"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&created))
	require.NotEmpty(t, created.LR.ID)

	// Same tenant can read.
	rec = doDocReq(t, r, http.MethodGet, "/api/v1/transport-documents/lr/"+created.LR.ID, "authorized-user", "tenant-lr-a", nil)
	require.Equal(t, http.StatusOK, rec.Code)

	// Another tenant gets 404, never the document.
	rec = doDocReq(t, r, http.MethodGet, "/api/v1/transport-documents/lr/"+created.LR.ID, "authorized-user", "tenant-lr-b", nil)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	// Cross-tenant lifecycle move is also 404.
	rec = doDocReq(t, r, http.MethodPost, "/api/v1/transport-documents/lr/"+created.LR.ID+"/status", "authorized-user", "tenant-lr-b", []byte(`{"status":"ISSUED"}`))
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	// Tenant B's list is empty.
	rec = doDocReq(t, r, http.MethodGet, "/api/v1/transport-documents/lr", "authorized-user", "tenant-lr-b", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var list struct {
		Total int `json:"total"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&list))
	require.Zero(t, list.Total)

	// Unknown type is a 400, not a panic.
	rec = doDocReq(t, r, http.MethodGet, "/api/v1/transport-documents/unknown", "authorized-user", "tenant-lr-a", nil)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}
