package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/collection"
)

func doCollectionJSON(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestMultiBillLinkHandlersRBAC pins the reused invoices permission gates.
func TestMultiBillLinkHandlersRBAC(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedCollectionRBACUsers(t, dbConn)
	seedCollectionCase(t, dbConn, "tenant-a", "case-a", "inv-a", "cust-a", "INV-A")

	viewer := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	assert.Equal(t, http.StatusOK, doCollection(t, viewer, http.MethodGet, "/collections/links/new").Code)
	assert.Equal(t, http.StatusForbidden,
		doCollectionJSON(t, viewer, http.MethodPost, "/collections/api/links", `{}`).Code,
		"viewer has invoices:read but not invoices:update")

	accountant := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-acct", Role: "accountant"}, "tenant-a")
	rec := doCollectionJSON(t, accountant, http.MethodPost, "/collections/api/links", `{}`)
	assert.NotEqual(t, http.StatusForbidden, rec.Code,
		"accountant holds invoices:update (handler then reports the missing ids)")

	dispatcher := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-disp", Role: "dispatcher"}, "tenant-a")
	assert.Equal(t, http.StatusForbidden,
		doCollection(t, dispatcher, http.MethodGet, "/collections/links/new").Code,
		"dispatcher has no invoices:read")
}

// TestMultiBillLinkHandlersFlow creates a link over JSON, allocates a payment
// with TDS, records a dispute and proves cross-tenant ids are a 404.
func TestMultiBillLinkHandlersFlow(t *testing.T) {
	dbConn, app, _ := setupMobileAPITestEnv(t)
	defer dbConn.Close()
	seedCollectionRBACUsers(t, dbConn)
	seedCollectionCase(t, dbConn, "tenant-a", "case-a", "inv-a", "cust-a", "INV-A")
	seedCollectionCase(t, dbConn, "tenant-b", "case-b", "inv-b", "cust-b", "INV-B")

	accountant := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-acct", Role: "accountant"}, "tenant-a")
	rec := doCollectionJSON(t, accountant, http.MethodPost, "/collections/api/links",
		`{"customer_id":"cust-a","invoice_ids":["inv-a"],"allocation_mode":"fifo"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var link collection.PaymentLink
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &link))
	require.NotEmpty(t, link.ID)
	assert.Equal(t, int64(100000), link.TotalMinor)

	viewer := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-a")
	rec = doCollection(t, viewer, http.MethodGet, "/collections/api/links/"+link.ID)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), link.LinkCode)
	assert.Equal(t, http.StatusOK, doCollection(t, viewer, http.MethodGet, "/collections/links/"+link.ID).Code)

	foreign := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-view", Role: "viewer"}, "tenant-b")
	assert.Equal(t, http.StatusNotFound,
		doCollection(t, foreign, http.MethodGet, "/collections/api/links/"+link.ID).Code)
	assert.Equal(t, http.StatusNotFound,
		doCollection(t, foreign, http.MethodGet, "/collections/links/"+link.ID).Code)

	rec = doCollectionJSON(t, accountant, http.MethodPost, "/collections/api/links/"+link.ID+"/pay",
		`{"amount_minor":50000,"tds_minor":5000,"method":"upi","reference":"UTR-1","tds_section":"194C"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var paid collection.PaymentLink
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &paid))
	assert.Equal(t, int64(45000), paid.PaidMinor, "net cash is gross minus TDS")
	assert.Equal(t, int64(5000), paid.TDSMinor)
	assert.Equal(t, int64(50000), paid.OpenBalanceMinor)
	assert.Equal(t, "partially_paid", paid.Status)

	rec = doCollectionJSON(t, accountant, http.MethodPost, "/collections/api/links/"+link.ID+"/dispute",
		`{"reason":"Freight charged twice"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "Freight charged twice")
	assert.Contains(t, rec.Body.String(), `"status":"disputed"`)

	// A foreign tenant cannot pay or dispute the link either: the tenant guard
	// runs before any row is trusted (404, never a peek).
	foreignWriter := collectionsTestRouter(t, app, &auth.SessionData{UserID: "u-acct", Role: "accountant"}, "tenant-b")
	rec = doCollectionJSON(t, foreignWriter, http.MethodPost, "/collections/api/links/"+link.ID+"/pay",
		`{"amount_minor":100,"method":"cash"}`)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
