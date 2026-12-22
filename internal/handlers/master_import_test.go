package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newImportApp(t *testing.T, authSrv *mockAuthSvc) (*App, *sql.DB) {
	t.Helper()
	db := newVehiclesSelectedDB(t)
	if authSrv == nil {
		authSrv = &mockAuthSvc{}
	}
	app := newVehiclesSelectedApp(t, db, authSrv)
	app.MasterImport = NewMasterImportHandlers(app)
	app.FreightAudit = &FreightAuditHandlers{App: app}
	return app, db
}

func importRouter(app *App) *chi.Mux {
	r := chi.NewRouter()
	r.Route("/imports", app.MasterImport.Routes)
	return r
}

func importRequest(method, target string, body *bytes.Buffer, contentType, tenant, user string) *http.Request {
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

func createImportTemplate(t *testing.T, r *chi.Mux, tenant, user string) string {
	t.Helper()
	form := url.Values{"name": {"Fleet"}, "entity_type": {"vehicle"}, "date_format": {"YYYY-MM-DD"}, "update_mode": {"skip"}}
	req := importRequest(http.MethodPost, "/imports/templates", bytes.NewBufferString(form.Encode()), "application/x-www-form-urlencoded", tenant, user)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	return "ok"
}

func uploadCSV(t *testing.T, r *chi.Mux, templateID, tenant, user, csv string) string {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	require.NoError(t, mw.WriteField("template_id", templateID))
	fw, err := mw.CreateFormFile("file", "fleet.csv")
	require.NoError(t, err)
	_, err = fw.Write([]byte(csv))
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := importRequest(http.MethodPost, "/imports/upload", &body, mw.FormDataContentType(), tenant, user)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc := w.Header().Get("Location")
	require.True(t, strings.HasPrefix(loc, "/imports/jobs/"), loc)
	return strings.TrimPrefix(loc, "/imports/jobs/")
}

func TestMasterImport_RBAC(t *testing.T) {
	app, _ := newImportApp(t, &mockAuthSvc{allowed: map[string]bool{}})
	r := importRouter(app)

	// No import permission at all -> forbidden before anything runs.
	req := importRequest(http.MethodGet, "/imports/", nil, "", "1", "user-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	// Read-only user can open the page but cannot create a template.
	app.AuthSrv = &mockAuthSvc{allowed: map[string]bool{"user-1:vehicles:read": true}}
	req = importRequest(http.MethodGet, "/imports/", nil, "", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	form := url.Values{"name": {"Fleet"}, "entity_type": {"vehicle"}}
	req = importRequest(http.MethodPost, "/imports/templates", bytes.NewBufferString(form.Encode()), "application/x-www-form-urlencoded", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	// Create permission unlocks it.
	app.AuthSrv = &mockAuthSvc{allowed: map[string]bool{"user-1:vehicles:create": true}}
	createImportTemplate(t, r, "1", "user-1")
}

func TestMasterImport_UploadAndJobDetail(t *testing.T) {
	app, _ := newImportApp(t, &mockAuthSvc{})
	r := importRouter(app)
	createImportTemplate(t, r, "1", "user-1")

	csv := "Registration Number,Insurance Expiry,Fitness Expiry,Permit Expiry\nMH01AA1111,2030-01-01,2030-01-01,2030-01-01\nMH02BB2222,bad-date,2030-01-01,2030-01-01\n"
	jobID := uploadCSV(t, r, firstTemplateID(t, app), "1", "user-1", csv)

	req := importRequest(http.MethodGet, "/imports/jobs/"+jobID, nil, "", "1", "user-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "fleet.csv")
	assert.Contains(t, body, "insurance_expiry")
	assert.Contains(t, body, "MH02BB2222")
}

func firstTemplateID(t *testing.T, app *App) string {
	t.Helper()
	tpls, err := app.MasterImport.svc.ListTemplates(context.Background(), "1", "")
	require.NoError(t, err)
	require.NotEmpty(t, tpls)
	return tpls[0].ID
}

func TestMasterImport_JSONAndCrossTenant404(t *testing.T) {
	app, _ := newImportApp(t, &mockAuthSvc{})
	r := importRouter(app)

	payload := `{"name":"Fleet JSON","entity_type":"vehicle","options":{"date_format":"YYYY-MM-DD"}}`
	req := importRequest(http.MethodPost, "/imports/api/templates", bytes.NewBufferString(payload), "application/json", "1", "user-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var tpl struct {
		ID string `json:"ID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tpl))
	require.NotEmpty(t, tpl.ID)

	csv := "Registration Number,Insurance Expiry,Fitness Expiry,Permit Expiry\nMH01AA1111,2030-01-01,2030-01-01,2030-01-01\n"
	jsonUpload := `{"template_id":"` + tpl.ID + `","file_name":"fleet.csv","content":` + strconvQuote(csv) + `}`
	req = importRequest(http.MethodPost, "/imports/api/upload", bytes.NewBufferString(jsonUpload), "application/json", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var job struct {
		ID string `json:"ID"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &job))
	require.NotEmpty(t, job.ID)

	// Same id, other tenant: 404, never the row.
	req = importRequest(http.MethodGet, "/imports/api/jobs/"+job.ID, nil, "application/json", "2", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	req = importRequest(http.MethodGet, "/imports/jobs/"+job.ID, nil, "", "2", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Tenant 1 still sees it.
	req = importRequest(http.MethodGet, "/imports/api/jobs/"+job.ID, nil, "application/json", "1", "user-1")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestMasterImport_CommitCreatesVehicleIdempotently(t *testing.T) {
	app, db := newImportApp(t, &mockAuthSvc{})
	r := importRouter(app)
	createImportTemplate(t, r, "1", "user-1")

	csv := "Registration Number,Insurance Expiry,Fitness Expiry,Permit Expiry\nMH01AA1111,2030-01-01,2030-01-01,2030-01-01\n"
	jobID := uploadCSV(t, r, firstTemplateID(t, app), "1", "user-1", csv)

	commit := func() {
		req := importRequest(http.MethodPost, "/imports/jobs/"+jobID+"/commit", nil, "", "1", "user-1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	}
	commit()
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM vehicles WHERE registration_number = 'MH01AA1111'`).Scan(&count))
	assert.Equal(t, 1, count)

	// Replaying commit must not create a second vehicle.
	commit()
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM vehicles WHERE registration_number = 'MH01AA1111'`).Scan(&count))
	assert.Equal(t, 1, count)
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
