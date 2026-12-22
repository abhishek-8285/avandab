package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/docverify"
)

const docVerifyHashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestDocVerifyWeb_RBAC(t *testing.T) {
	db := newMaintHandlerTestDB(t)

	allow := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	allow.DocVerify = &DocVerifyHandlers{App: allow}
	r := chi.NewRouter()
	r.Route("/doc-verify", allow.DocVerify.Routes)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, withInspectionSession(httptest.NewRequest(http.MethodGet, "/doc-verify", nil), "u1", "admin", "1"))
	assert.Equal(t, http.StatusOK, w.Code)

	deny := newMaintHandlerApp(t, db, maintDenyAuthSvc{})
	deny.DocVerify = &DocVerifyHandlers{App: deny}
	r = chi.NewRouter()
	r.Route("/doc-verify", deny.DocVerify.Routes)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, withInspectionSession(httptest.NewRequest(http.MethodGet, "/doc-verify", nil), "u1", "viewer", "1"))
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestDocVerifyAPI_SubmitListAndCrossTenant404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-A','A','a'), ('tenant-B','B','b')`)
	require.NoError(t, err)

	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	app.DocVerify = &DocVerifyHandlers{App: app}
	r := chi.NewRouter()
	app.DocVerify.RegisterAPIRoutes(r)

	// Write path RBAC: a user without documents:upload cannot submit.
	deny := newMaintHandlerApp(t, db, maintDenyAuthSvc{})
	deny.DocVerify = &DocVerifyHandlers{App: deny}
	denyRouter := chi.NewRouter()
	deny.DocVerify.RegisterAPIRoutes(denyRouter)
	w := woAPIRequest(t, denyRouter, "POST", "/api/v1/doc-verifications", "tenant-A", `{"doc_type":"lr","document_number":"LR-1"}`)
	assert.Equal(t, http.StatusForbidden, w.Code)

	// Submit a clean POD: no GSTIN/vehicle, hash present => offline PASS.
	w = woAPIRequest(t, r, "POST", "/api/v1/doc-verifications", "tenant-A", `{"doc_type":"pod","document_number":"POD-1","attachment_hash":"`+docVerifyHashA+`"}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var run docverify.Run
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &run))
	assert.Equal(t, docverify.VerdictPass, run.Verdict)
	assert.Equal(t, "tenant-A", run.TenantID)
	assert.NotEmpty(t, run.InputHash)

	// List is tenant-scoped.
	w = woAPIRequest(t, r, "GET", "/api/v1/doc-verifications", "tenant-A", "")
	require.Equal(t, http.StatusOK, w.Code)
	var list struct {
		Items []docverify.Run `json:"items"`
		Total int             `json:"total"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, 1, list.Total)
	w = woAPIRequest(t, r, "GET", "/api/v1/doc-verifications", "tenant-B", "")
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, 0, list.Total, "another tenant never sees the run")

	// Cross-tenant detail is 404, both API and HTML.
	w = woAPIRequest(t, r, "GET", "/api/v1/doc-verifications/"+run.ID, "tenant-A", "")
	assert.Equal(t, http.StatusOK, w.Code)
	w = woAPIRequest(t, r, "GET", "/api/v1/doc-verifications/"+run.ID, "tenant-B", "")
	assert.Equal(t, http.StatusNotFound, w.Code)

	webRouter := chi.NewRouter()
	webRouter.Route("/doc-verify", app.DocVerify.Routes)
	w = httptest.NewRecorder()
	webRouter.ServeHTTP(w, withInspectionSession(httptest.NewRequest(http.MethodGet, "/doc-verify/"+run.ID, nil), "u1", "admin", "tenant-A"))
	assert.Equal(t, http.StatusOK, w.Code)
	w = httptest.NewRecorder()
	webRouter.ServeHTTP(w, withInspectionSession(httptest.NewRequest(http.MethodGet, "/doc-verify/"+run.ID, nil), "u1", "admin", "tenant-B"))
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Invalid JSON and invalid doc type are 400s.
	w = woAPIRequest(t, r, "POST", "/api/v1/doc-verifications", "tenant-A", `{bad`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = woAPIRequest(t, r, "POST", "/api/v1/doc-verifications", "tenant-A", `{"doc_type":"passport","document_number":"X"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestDocVerifyWeb_SubmitFormRedirectsToDetail(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	app.DocVerify = &DocVerifyHandlers{App: app}
	r := chi.NewRouter()
	r.Route("/doc-verify", app.DocVerify.Routes)

	form := url.Values{"doc_type": {"lr"}, "document_number": {"LR-FORM-1"}}
	req := httptest.NewRequest(http.MethodPost, "/doc-verify", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, withInspectionSession(req, "u1", "admin", "1"))
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "/doc-verify/")
}
