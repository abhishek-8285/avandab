package handlers

import (
	"bytes"
	"context"
	"mime/multipart"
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

	"transport-app/internal/inspection"
)

func inspectionWebRequest(r chi.Router, method, path, tenant string, form url.Values) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req = withInspectionSession(req, "u1", "admin", tenant)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func inspectionMultipartRequest(t *testing.T, r chi.Router, path, tenant, itemID string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	require.NoError(t, mw.WriteField("item_id", itemID))
	require.NoError(t, mw.WriteField("media_type", "photo"))
	fw, err := mw.CreateFormFile("photo", "evidence.png")
	require.NoError(t, err)
	_, err = fw.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01"))
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req = withInspectionSession(req, "u1", "admin", tenant)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestInspectionWeb_PagesRenderAndFlow(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	svc := inspection.NewService(inspection.NewSQLRepository(db))
	tpl, insp := seedInspectionOrg(t, db, svc, "tenant-A")

	app := newInspectionHandlerApp(t, db, maintAllowAuthSvc{})
	app.Config.UploadDir = t.TempDir()
	r := chi.NewRouter()
	r.Route("/inspections", app.Inspections.Routes)

	for _, path := range []string{
		"/inspections",
		"/inspections/new",
		"/inspections/templates",
		"/inspections/templates/new",
		"/inspections/templates/" + tpl.ID + "/edit",
		"/inspections/" + insp.ID,
	} {
		w := inspectionWebRequest(r, http.MethodGet, path, "tenant-A", nil)
		assert.Equal(t, http.StatusOK, w.Code, path)
	}

	// Start a run from the form.
	w := inspectionWebRequest(r, http.MethodPost, "/inspections", "tenant-A", url.Values{
		"template_id": {tpl.ID}, "vehicle_id": {"veh-tenant-A"},
	})
	require.Equal(t, http.StatusSeeOther, w.Code)
	location := w.Header().Get("Location")
	require.True(t, strings.HasPrefix(location, "/inspections/"))
	runID := strings.TrimPrefix(location, "/inspections/")
	run, err := svc.GetInspection(context.Background(), "tenant-A", runID)
	require.NoError(t, err)

	// Template editor: create through the form.
	w = inspectionWebRequest(r, http.MethodPost, "/inspections/templates", "tenant-A", url.Values{
		"name":             {"Form template"},
		"asset_class":      {"prime_mover"},
		"inspection_type":  {"pre_trip"},
		"item_count":       {"2"},
		"item_label_1":     {"Brakes"},
		"item_type_1":      {"pass_fail"},
		"item_severity_1":  {"high"},
		"item_mandatory_1": {"on"},
		"item_label_2":     {"Horn"},
		"item_type_2":      {"pass_fail"},
		"item_severity_2":  {"low"},
	})
	assert.Equal(t, http.StatusSeeOther, w.Code)

	// A used template cannot be edited; the handler flashes and redirects.
	w = inspectionWebRequest(r, http.MethodPost, "/inspections/templates/"+tpl.ID, "tenant-A", url.Values{
		"name": {"Renamed"}, "item_count": {"1"}, "item_label_1": {"Brakes"},
	})
	assert.Equal(t, http.StatusSeeOther, w.Code)

	// Render the live form again.
	w = inspectionWebRequest(r, http.MethodGet, location, "tenant-A", nil)
	assert.Equal(t, http.StatusOK, w.Code)

	// Save a draft.
	w = inspectionWebRequest(r, http.MethodPost, location+"/draft", "tenant-A", url.Values{
		"passed_" + run.Items[0].ID: {"pass"},
	})
	assert.Equal(t, http.StatusSeeOther, w.Code)

	// Photo evidence through the multipart upload path.
	w = inspectionMultipartRequest(t, r, location+"/media", "tenant-A", run.Items[1].ID)
	require.Equal(t, http.StatusSeeOther, w.Code)
	run, err = svc.GetInspection(context.Background(), "tenant-A", runID)
	require.NoError(t, err)
	require.NotEmpty(t, run.Media)
	mediaURL := run.Media[0].FileURL
	require.True(t, strings.HasPrefix(mediaURL, "/uploads/inspections/"))
	_, statErr := os.Stat(filepath.Join(app.Config.UploadDir, strings.TrimPrefix(mediaURL, "/uploads/")))
	assert.NoError(t, statErr, "upload written under the configured dir")

	// Submit with signatures.
	w = inspectionWebRequest(r, http.MethodPost, location+"/submit", "tenant-A", url.Values{
		"passed_" + run.Items[0].ID: {"pass"},
		"passed_" + run.Items[1].ID: {"pass"},
		"inspector_signature_url":   {"/uploads/inspections/sig.png"},
		"driver_signature_url":      {""},
	})
	assert.Equal(t, http.StatusSeeOther, w.Code)

	// Review queue now lists it and the decision is recorded.
	w = inspectionWebRequest(r, http.MethodGet, "/inspections/review", "tenant-A", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	w = inspectionWebRequest(r, http.MethodPost, location+"/review", "tenant-A", url.Values{
		"decision": {"approve"}, "review_notes": {"fine"},
	})
	assert.Equal(t, http.StatusSeeOther, w.Code)
	run, err = svc.GetInspection(context.Background(), "tenant-A", runID)
	require.NoError(t, err)
	assert.Equal(t, "approved", run.Status)
}
