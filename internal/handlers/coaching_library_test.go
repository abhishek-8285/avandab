package handlers

import (
	"bytes"
	"context"
	"encoding/json"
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

	"transport-app/internal/coaching"
	"transport-app/internal/config"
)

func seedLibraryTenants(t *testing.T, h *CoachingHandlers) {
	t.Helper()
	_, err := h.DB.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('tenant-A','A','tenant-A'),('tenant-B','B','tenant-B')`)
	require.NoError(t, err)
}

func createLibraryModule(t *testing.T, h *CoachingHandlers, tenant, code string) *coaching.Module {
	t.Helper()
	m, err := h.service().CreateModule(context.Background(), tenant, "user-A", coaching.ModuleInput{
		Code: code, Title: "Module " + code, Category: coaching.CategorySafety,
		DefaultLocale: "en", DurationSeconds: 60, QuizPassPercent: 80,
		ContentJSON: `[{"type":"policy","title":"Policy","body":"Keep distance."},
			{"type":"quiz","title":"Check","question":"Safe gap?","options":["One","Three"],"correct_index":1}]`,
	})
	require.NoError(t, err)
	return m
}

func TestCoachingLibraryRoutes_RBAC(t *testing.T) {
	app := newTelemetryTestApp(t, denyAuthSvc{})
	h := NewCoachingHandlers(app)
	r := coachingTestRouter(h)

	cases := []struct{ name, method, path string }{
		{"library", http.MethodGet, "/coaching/library/"},
		{"seed", http.MethodPost, "/coaching/library/seed"},
		{"new", http.MethodGet, "/coaching/library/modules/new"},
		{"create", http.MethodPost, "/coaching/library/modules"},
		{"editor", http.MethodGet, "/coaching/library/modules/m1"},
		{"update", http.MethodPost, "/coaching/library/modules/m1"},
		{"status", http.MethodPost, "/coaching/library/modules/m1/status"},
		{"localizations", http.MethodGet, "/coaching/library/modules/m1/localizations"},
		{"localize", http.MethodPost, "/coaching/library/modules/m1/localizations"},
		{"localize-delete", http.MethodPost, "/coaching/library/modules/m1/localizations/delete"},
		{"risk-map", http.MethodPost, "/coaching/library/modules/m1/risk-events"},
		{"risk-unmap", http.MethodPost, "/coaching/library/modules/m1/risk-events/delete"},
		{"asset-upload", http.MethodPost, "/coaching/library/modules/m1/assets"},
		{"asset-delete", http.MethodPost, "/coaching/library/modules/m1/assets/a1/delete"},
		{"api-list", http.MethodGet, "/api/v1/coaching/library/modules"},
		{"api-get", http.MethodGet, "/api/v1/coaching/library/modules/m1"},
		{"api-create", http.MethodPost, "/api/v1/coaching/library/modules"},
		{"api-update", http.MethodPut, "/api/v1/coaching/library/modules/m1"},
		{"api-status", http.MethodPost, "/api/v1/coaching/library/modules/m1/status"},
		{"api-localize", http.MethodPost, "/api/v1/coaching/library/modules/m1/localizations"},
		{"api-risk", http.MethodPost, "/api/v1/coaching/library/modules/m1/risk-events"},
		{"api-risk-delete", http.MethodPost, "/api/v1/coaching/library/modules/m1/risk-events/delete"},
		{"api-asset", http.MethodPost, "/api/v1/coaching/library/modules/m1/assets"},
		{"api-seed", http.MethodPost, "/api/v1/coaching/library/seed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := withSession(httptest.NewRequest(tc.method, tc.path, nil), "viewer-1", "viewer")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, http.StatusForbidden, w.Code)
		})
	}
}

func TestCoachingLibrary_HTMLAuthoringFlow(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	app.Config = &config.Config{UploadDir: t.TempDir()}
	h := NewCoachingHandlers(app)
	seedLibraryTenants(t, h)
	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)

	// Seed the built-in library.
	req := withCoachingSession(httptest.NewRequest(http.MethodPost, "/coaching/library/seed", nil), "user-A", "tenant-A")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code)

	// Create a custom module with ordered steps.
	form := url.Values{
		"code": {"CUSTOM-H"}, "title": {"Handler module"}, "description": {"desc"},
		"category": {"SAFETY"}, "default_locale": {"en"}, "duration_seconds": {"90"},
		"quiz_pass_percent": {"80"}, "acknowledgement_required": {"1"},
		"step_type":          {"policy", "quiz", "ack"},
		"step_title":         {"Policy", "Check", "Ack"},
		"step_body":          {"Keep distance.", "", "I will."},
		"step_question":      {"", "Safe gap?", ""},
		"step_options":       {"", "One,Three", ""},
		"step_correct_index": {"0", "1", "0"},
	}
	req = withCoachingSession(httptest.NewRequest(http.MethodPost, "/coaching/library/modules", strings.NewReader(form.Encode())), "user-A", "tenant-A")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc := w.Header().Get("Location")
	require.Contains(t, loc, "/coaching/library/modules/")
	moduleID := strings.TrimPrefix(loc, "/coaching/library/modules/")

	// Library grid lists it.
	req = withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/library/", nil), "user-A", "tenant-A")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Handler module")
	assert.Contains(t, w.Body.String(), "Safe following distance", "seeded library is listed")

	// Editor renders the steps.
	req = withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/library/modules/"+moduleID, nil), "user-A", "tenant-A")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Safe gap?")

	// Publish, localize, map a risk event and register an asset.
	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/coaching/library/modules/" + moduleID + "/status", url.Values{"status": {"PUBLISHED"}}},
		{"/coaching/library/modules/" + moduleID + "/localizations", url.Values{"locale": {"hi"}, "title": {"Hindi"}, "content_json": {"[]"}}},
		{"/coaching/library/modules/" + moduleID + "/risk-events", url.Values{"event_source": {"VIDEO"}, "event_type": {"DROWSINESS"}}},
		{"/coaching/library/modules/" + moduleID + "/assets", url.Values{"asset_type": {"VIDEO"}, "storage_key": {"coaching/" + moduleID + "/clip.mp4"}, "locale": {"en"}}},
	} {
		req = withCoachingSession(httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.form.Encode())), "user-A", "tenant-A")
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusSeeOther, w.Code, "POST %s: %s", tc.path, w.Body.String())
	}

	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM coaching_modules WHERE id = $1`, moduleID).Scan(&status))
	assert.Equal(t, coaching.ModulePublished, status)
	var riskCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM coaching_module_risk_events WHERE module_id = $1`, moduleID).Scan(&riskCount))
	assert.Equal(t, 1, riskCount)
	var assetCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM coaching_module_assets WHERE module_id = $1`, moduleID).Scan(&assetCount))
	assert.Equal(t, 1, assetCount)

	// Localization tab lists the variant.
	req = withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/library/modules/"+moduleID+"/localizations", nil), "user-A", "tenant-A")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Hindi")
}

func TestCoachingLibrary_AssetFileUpload(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	uploadDir := t.TempDir()
	app.Config = &config.Config{UploadDir: uploadDir}
	h := NewCoachingHandlers(app)
	seedLibraryTenants(t, h)
	m := createLibraryModule(t, h, "tenant-A", "UPLOAD-1")
	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	require.NoError(t, mw.WriteField("asset_type", coaching.AssetSubtitle))
	require.NoError(t, mw.WriteField("locale", "en"))
	part, err := mw.CreateFormFile("file", "captions.vtt")
	require.NoError(t, err)
	_, err = part.Write([]byte("WEBVTT\n\n00:00.000 --> 00:01.000\nKeep distance.\n"))
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := withCoachingSession(httptest.NewRequest(http.MethodPost, "/coaching/library/modules/"+m.ID+"/assets", &body), "user-A", "tenant-A")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code)
	for _, c := range w.Result().Cookies() {
		if c.Name == "flash_error" {
			t.Fatalf("asset upload failed: %s", c.Value)
		}
	}

	var storageKey, mime string
	require.NoError(t, db.QueryRow(`SELECT storage_key, mime_type FROM coaching_module_assets WHERE module_id = $1`, m.ID).Scan(&storageKey, &mime))
	assert.True(t, strings.HasPrefix(storageKey, "coaching/"))
	assert.True(t, strings.HasPrefix(mime, "text/plain"))
	_, statErr := os.Stat(filepath.Join(uploadDir, filepath.FromSlash(storageKey)))
	assert.NoError(t, statErr, "bytes are stored under the uploads dir")
	var files int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM files WHERE path = $1 AND tenant_id = 'tenant-A'`, storageKey).Scan(&files))
	assert.Equal(t, 1, files, "the blob is registered for the tenant /uploads ACL")
}

func TestCoachingLibrary_CrossTenant404(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	h := NewCoachingHandlers(app)
	seedLibraryTenants(t, h)
	m := createLibraryModule(t, h, "tenant-A", "ISO-H-1")

	r := chi.NewRouter()
	r.Route("/coaching", h.Routes)

	req := withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/library/modules/"+m.ID, nil), "user-B", "tenant-B")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.NotContains(t, w.Body.String(), "Module ISO-H-1")

	req = withCoachingSession(httptest.NewRequest(http.MethodGet, "/coaching/library/modules/"+m.ID, nil), "user-A", "tenant-A")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestCoachingLibrary_JSONAPI(t *testing.T) {
	db := newMaintHandlerTestDB(t)
	app := newMaintHandlerApp(t, db, maintAllowAuthSvc{})
	h := NewCoachingHandlers(app)
	seedLibraryTenants(t, h)
	r := coachingTestRouter(h)

	do := func(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := withCoachingSession(httptest.NewRequest(method, path, strings.NewReader(body)), "user-A", "tenant-A")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := do(t, http.MethodPost, "/api/v1/coaching/library/modules",
		`{"code":"API-1","title":"API module","category":"SAFETY","default_locale":"en","quiz_pass_percent":75,
		  "steps":[{"type":"policy","title":"Policy","body":"Keep distance."},
		           {"type":"quiz","title":"Check","question":"Safe gap?","options":["One","Three"],"correct_index":1}]}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created coaching.Module
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotEmpty(t, created.ID)
	assert.Equal(t, coaching.ModuleDraft, created.Status)

	w = do(t, http.MethodPost, "/api/v1/coaching/library/modules/"+created.ID+"/status", `{"status":"PUBLISHED"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = do(t, http.MethodPost, "/api/v1/coaching/library/modules/"+created.ID+"/localizations",
		`{"locale":"hi","title":"Hindi","steps":[{"type":"policy","title":"नीति","body":"दूरी"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w = do(t, http.MethodPost, "/api/v1/coaching/library/modules/"+created.ID+"/risk-events", `{"event_source":"VIDEO","event_type":"DROWSINESS"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"mapped":true`)
	w = do(t, http.MethodPost, "/api/v1/coaching/library/modules/"+created.ID+"/risk-events", `{"event_source":"VIDEO","event_type":"DROWSINESS"}`)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"mapped":false`)

	w = do(t, http.MethodPost, "/api/v1/coaching/library/modules/"+created.ID+"/assets",
		`{"asset_type":"IMAGE","storage_key":"coaching/api-1/img.png","mime_type":"image/png","size_bytes":10}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w = do(t, http.MethodGet, "/api/v1/coaching/library/modules/"+created.ID, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Hindi")
	assert.Contains(t, w.Body.String(), "DROWSINESS")

	w = do(t, http.MethodGet, "/api/v1/coaching/library/modules?status=PUBLISHED", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "API module")

	// Duplicate code is a 400, not a 500.
	w = do(t, http.MethodPost, "/api/v1/coaching/library/modules", `{"code":"API-1","title":"dup"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Cross-tenant module is a 404.
	w = do(t, http.MethodGet, "/api/v1/coaching/library/modules/"+created.ID, "")
	assert.Equal(t, http.StatusOK, w.Code) // same tenant sanity
	req := withCoachingSession(httptest.NewRequest(http.MethodGet, "/api/v1/coaching/library/modules/"+created.ID, nil), "user-B", "tenant-B")
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}
