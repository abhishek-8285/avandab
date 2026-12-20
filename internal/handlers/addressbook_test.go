package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/addressbook"
	"transport-app/internal/auth"
	"transport-app/internal/config"
	"transport-app/internal/events"
	"transport-app/internal/repository/sqlite"
	"transport-app/internal/service"
	"transport-app/internal/shared"
)

func setupAddressBookTestApp(t *testing.T) (*App, *chi.Mux) {
	t.Helper()
	cwd, _ := os.Getwd()
	if filepath.Base(cwd) == "handlers" {
		t.Chdir("../..")
	}

	db := newReportsTestDB(t)
	repo := sqlite.NewRepository(db)
	bus := events.NewInMemoryBus()
	cfg := &config.Config{AppEnv: "testing", Port: "8080", ExportMaxRows: 50000}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	services := service.NewServices(repo, cfg, logger, bus)

	authSvc := &mockAuthSvc{allowed: map[string]bool{
		"reader-user:customers:read":   true,
		"writer-user:customers:read":   true,
		"writer-user:customers:create": true,
		"writer-user:customers:update": true,
		"viewer-user:customers:read":   false,
	}}
	tmpl, err := parseTemplates(authSvc)
	require.NoError(t, err)

	app := &App{DB: db, Config: cfg, Templates: tmpl, AuthSrv: authSvc, Services: services}
	handlers := NewAddressBookHandlers(app)

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			tenant := req.Header.Get("X-Test-Tenant")
			ctx := shared.ContextWithTenantID(req.Context(), shared.TenantID(tenant))
			if userID := req.Header.Get("X-Test-User"); userID != "" {
				ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: "admin"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/address-book", handlers.Routes)

	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO customers (id, tenant_id, name, phone) VALUES
		('cust-a', 'tenant-a', 'Alpha Customer', '+919000000001'),
		('cust-b', 'tenant-b', 'Beta Customer', '+919000000002')`)
	require.NoError(t, err)
	return app, r
}

func addressBookRequest(r http.Handler, method, path, tenant, user string, form url.Values) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("X-Test-Tenant", tenant)
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestAddressBookDirectory_RBACAndTenantScope(t *testing.T) {
	app, r := setupAddressBookTestApp(t)
	svc := addressbook.NewService(app.DB)
	ctx := context.Background()
	entryA, err := svc.Create(ctx, "tenant-a", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-a", Label: "Alpha only address", AddressLine1: "A street", City: "Pune",
	})
	require.NoError(t, err)
	_, err = svc.Create(ctx, "tenant-b", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-b", Label: "Beta only address", AddressLine1: "B street", City: "Mumbai",
	})
	require.NoError(t, err)

	// Allowed reader sees only their tenant.
	rec := addressBookRequest(r, http.MethodGet, "/address-book/", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Alpha only address")
	assert.NotContains(t, body, "Beta only address")

	// Denied user gets 403.
	rec = addressBookRequest(r, http.MethodGet, "/address-book/", "tenant-a", "viewer-user", nil)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// JSON twin is tenant scoped too.
	rec = addressBookRequest(r, http.MethodGet, "/address-book/api/entries", "tenant-a", "reader-user", nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var payload struct {
		Entries []addressbook.Entry `json:"entries"`
		Total   int                 `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, 1, payload.Total)
	require.Len(t, payload.Entries, 1)
	assert.Equal(t, entryA.ID, payload.Entries[0].ID)

	// Analytics page renders for the reader.
	rec = addressBookRequest(r, http.MethodGet, "/address-book/analytics", "tenant-a", "reader-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Most used")
}

func TestAddressBookEntry_CrossTenant404(t *testing.T) {
	app, r := setupAddressBookTestApp(t)
	svc := addressbook.NewService(app.DB)
	foreign, err := svc.Create(context.Background(), "tenant-b", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-b", Label: "Foreign", AddressLine1: "B street",
	})
	require.NoError(t, err)

	paths := []struct {
		method string
		path   string
		form   url.Values
	}{
		{http.MethodGet, "/address-book/" + foreign.ID + "/edit", nil},
		{http.MethodPost, "/address-book/" + foreign.ID, url.Values{"party_type": {"customer"}, "customer_id": {"cust-b"}, "label": {"hijack"}}},
		{http.MethodPost, "/address-book/" + foreign.ID + "/archive", url.Values{}},
		{http.MethodPost, "/address-book/" + foreign.ID + "/tags", url.Values{"tags": {"hijack"}}},
	}
	for _, p := range paths {
		rec := addressBookRequest(r, p.method, p.path, "tenant-a", "writer-user", p.form)
		assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s", p.method, p.path)
	}

	// The foreign row is untouched.
	got, err := svc.Get(context.Background(), "tenant-b", foreign.ID)
	require.NoError(t, err)
	assert.Equal(t, "Foreign", got.Label)
	assert.True(t, got.IsActive)
	assert.Empty(t, got.Tags)

	// The same route renders the editor for an entry of the caller's tenant.
	own, err := svc.Create(context.Background(), "tenant-a", addressbook.EntryInput{
		PartyType: addressbook.PartyCustomer, CustomerID: "cust-a", Label: "Own entry", AddressLine1: "A street", Tags: []string{"pickup"},
	})
	require.NoError(t, err)
	rec := addressBookRequest(r, http.MethodGet, "/address-book/"+own.ID+"/edit", "tenant-a", "writer-user", nil)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Own entry")
	assert.Contains(t, rec.Body.String(), "pickup")
}

func TestAddressBookCreate_DedupeAndTenantReference(t *testing.T) {
	app, r := setupAddressBookTestApp(t)
	form := url.Values{
		"party_type":    {"customer"},
		"customer_id":   {"cust-a"},
		"label":         {"Head office"},
		"address_line1": {"12 MG Road"},
		"city":          {"Bengaluru"},
		"pincode":       {"560001"},
		"tags":          {"HQ, billing"},
	}

	rec := addressBookRequest(r, http.MethodPost, "/address-book/", "tenant-a", "writer-user", form)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	var n int
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM address_book_entries WHERE tenant_id='tenant-a'`).Scan(&n))
	assert.Equal(t, 1, n)

	// Same address again is deduped.
	rec = addressBookRequest(r, http.MethodPost, "/address-book/", "tenant-a", "writer-user", form)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM address_book_entries WHERE tenant_id='tenant-a'`).Scan(&n))
	assert.Equal(t, 1, n)

	// A customer from another tenant is rejected and nothing is written.
	other := url.Values{"party_type": {"customer"}, "customer_id": {"cust-b"}, "address_line1": {"99 Elsewhere"}}
	rec = addressBookRequest(r, http.MethodPost, "/address-book/", "tenant-a", "writer-user", other)
	assert.Equal(t, http.StatusOK, rec.Code) // re-rendered form with the error
	assert.Contains(t, rec.Body.String(), "not found")
	require.NoError(t, app.DB.QueryRow(`SELECT COUNT(*) FROM address_book_entries WHERE tenant_id='tenant-a'`).Scan(&n))
	assert.Equal(t, 1, n)
}
