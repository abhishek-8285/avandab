package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/accounting"
	"transport-app/internal/auth"
	"transport-app/internal/shared"
)

func newBooksTestApp(t *testing.T, allowed map[string]bool) (*App, *accounting.Service) {
	t.Helper()
	db := newTenantsTestDB(t)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('t1','Tenant 1','t1'), ('t2','Tenant 2','t2')`)
	require.NoError(t, err)
	app := newTenantsTestApp(t, db, &mockAuthSvc{allowed: allowed}, false)
	svc := accounting.NewService(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return app, svc
}

func newBooksRouter(app *App) *chi.Mux {
	r := chi.NewRouter()
	h := NewBooksHandlers(app)
	r.Route("/accounting", h.Routes)
	r.Route("/api/v1/books", h.APIRoutes)
	return r
}

func booksRequest(method, target, tenant, user string, body string) *http.Request {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	ctx := shared.ContextWithTenantID(context.Background(), shared.TenantID(tenant))
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: user})
	return req.WithContext(ctx)
}

func TestBooks_API_ReadRequiresAccountingRead(t *testing.T) {
	app, _ := newBooksTestApp(t, map[string]bool{
		"u-noperm:accounting:sync": true,
	})
	r := newBooksRouter(app)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, booksRequest(http.MethodGet, "/api/v1/books/balance-sheet", "t1", "u-noperm", ""))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// With the seeded read permission the same call succeeds.
	app2, _ := newBooksTestApp(t, map[string]bool{"u-read:accounting:read": true})
	r2 := newBooksRouter(app2)
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, booksRequest(http.MethodGet, "/api/v1/books/balance-sheet", "t1", "u-read", ""))
	assert.Equal(t, http.StatusOK, rec.Code)

	var sheet accounting.BalanceSheet
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &sheet))
	assert.True(t, sheet.Balanced)
}

func TestBooks_API_WriteRequiresAccountingSync(t *testing.T) {
	app, _ := newBooksTestApp(t, map[string]bool{"u-read:accounting:read": true})
	r := newBooksRouter(app)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, booksRequest(http.MethodPost, "/api/v1/books/accounts", "t1", "u-read",
		`{"code":"9000","name":"Nope","account_type":"asset"}`))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	app2, _ := newBooksTestApp(t, map[string]bool{"u-write:accounting:sync": true})
	r2 := newBooksRouter(app2)
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, booksRequest(http.MethodPost, "/api/v1/books/accounts", "t1", "u-write",
		`{"code":"9000","name":"Allowed","account_type":"asset"}`))
	assert.Equal(t, http.StatusCreated, rec.Code)
}

func TestBooks_CrossTenant_AccountIs404(t *testing.T) {
	app, svc := newBooksTestApp(t, map[string]bool{"u-read:accounting:read": true})
	ctx1 := shared.ContextWithTenantID(context.Background(), shared.TenantID("t1"))
	require.NoError(t, svc.EnsureDefaultChart(ctx1))
	accounts, err := svc.ListAccounts(ctx1)
	require.NoError(t, err)
	require.NotEmpty(t, accounts)

	r := newBooksRouter(app)
	rec := httptest.NewRecorder()
	// Tenant 2 asks for tenant 1's account: must look like it does not exist.
	r.ServeHTTP(rec, booksRequest(http.MethodGet,
		"/api/v1/books/accounts/"+accounts[0].ID+"/ledger", "t2", "u-read", ""))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), accounts[0].Name)
}

func TestBooks_API_PostVoucherValidationAndIdempotency(t *testing.T) {
	app, svc := newBooksTestApp(t, map[string]bool{"u-write:accounting:sync": true})
	ctx1 := shared.ContextWithTenantID(context.Background(), shared.TenantID("t1"))
	require.NoError(t, svc.EnsureDefaultChart(ctx1))
	accounts, err := svc.ListAccounts(ctx1)
	require.NoError(t, err)
	byCode := map[string]string{}
	for _, a := range accounts {
		byCode[a.Code] = a.ID
	}
	r := newBooksRouter(app)

	unbalanced := `{"entry_date":"2026-01-10","lines":[
		{"account_id":"` + byCode[accounting.CodeBank] + `","debit_minor":100},
		{"account_id":"` + byCode[accounting.CodeServiceRevenue] + `","credit_minor":90}]}`
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, booksRequest(http.MethodPost, "/api/v1/books/vouchers", "t1", "u-write", unbalanced))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// posted_by and source_* are server-owned: the client fields are ignored.
	balanced := `{"entry_date":"2026-01-10","posted_by":"someone-else","source_table":"payments","source_id":"p-9","lines":[
		{"account_id":"` + byCode[accounting.CodeBank] + `","debit_minor":100},
		{"account_id":"` + byCode[accounting.CodeServiceRevenue] + `","credit_minor":100}]}`
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, booksRequest(http.MethodPost, "/api/v1/books/vouchers", "t1", "u-write", balanced))
	assert.Equal(t, http.StatusCreated, rec.Code)
	var v accounting.Voucher
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v))
	assert.Equal(t, "u-write", v.PostedBy, "posted_by comes from the session")
	assert.Empty(t, v.SourceTable, "client source_table is ignored")
	assert.Empty(t, v.SourceID, "client source_id is ignored")

	// Without a server-side source document the manual API is not idempotent:
	// a second identical request is a second voucher, not a replay.
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, booksRequest(http.MethodPost, "/api/v1/books/vouchers", "t1", "u-write", balanced))
	assert.Equal(t, http.StatusCreated, rec.Code)
	var v2 accounting.Voucher
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &v2))
	assert.NotEqual(t, v.ID, v2.ID)
	assert.False(t, v2.AlreadyPosted)
}

func TestBooks_HTMLPagesRender(t *testing.T) {
	app, svc := newBooksTestApp(t, map[string]bool{"u-read:accounting:read": true})
	ctx1 := shared.ContextWithTenantID(context.Background(), shared.TenantID("t1"))
	require.NoError(t, svc.EnsureDefaultChart(ctx1))

	r := newBooksRouter(app)
	for _, path := range []string{
		"/accounting/balance-sheet",
		"/accounting/trial-balance",
		"/accounting/accounts",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, booksRequest(http.MethodGet, path, "t1", "u-read", ""))
		assert.Equalf(t, http.StatusOK, rec.Code, "%s: %s", path, rec.Body.String())
	}
}

func TestBooks_ClosePeriodHTTP(t *testing.T) {
	app, svc := newBooksTestApp(t, map[string]bool{"u-write:accounting:sync": true})
	ctx1 := shared.ContextWithTenantID(context.Background(), shared.TenantID("t1"))
	require.NoError(t, svc.EnsureDefaultChart(ctx1))
	accounts, err := svc.ListAccounts(ctx1)
	require.NoError(t, err)
	byCode := map[string]string{}
	for _, a := range accounts {
		byCode[a.Code] = a.ID
	}
	_, err = svc.PostVoucher(ctx1, accounting.PostVoucherInput{
		EntryDate: "2026-09-01",
		Lines: []accounting.VoucherLine{
			{AccountID: byCode[accounting.CodeBank], DebitMinor: 500},
			{AccountID: byCode[accounting.CodeServiceRevenue], CreditMinor: 500},
		},
	})
	require.NoError(t, err)
	periods, err := svc.ListPeriods(ctx1)
	require.NoError(t, err)
	require.Len(t, periods, 1)

	r := newBooksRouter(app)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, booksRequest(http.MethodPost,
		"/api/v1/books/periods/"+periods[0].ID+"/close", "t1", "u-write", ""))
	assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var res accounting.CloseResult
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	assert.Equal(t, int64(500), res.NetProfitMinor)

	// Posting into the closed period now conflicts.
	rec = httptest.NewRecorder()
	body := `{"entry_date":"2026-09-15","lines":[
		{"account_id":"` + byCode[accounting.CodeBank] + `","debit_minor":10},
		{"account_id":"` + byCode[accounting.CodeServiceRevenue] + `","credit_minor":10}]}`
	r.ServeHTTP(rec, booksRequest(http.MethodPost, "/api/v1/books/vouchers", "t1", "u-write", body))
	assert.Equal(t, http.StatusConflict, rec.Code)
}
