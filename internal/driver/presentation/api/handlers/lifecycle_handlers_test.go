package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	transportdb "transport-app/db"
	"transport-app/internal/auth"
	contactapp "transport-app/internal/contact/application"
	"transport-app/internal/domain"
	"transport-app/internal/driver/application"
	ocrint "transport-app/internal/integration/ocr"
	"transport-app/internal/shared"
)

// setupLifecycleTestDB applies the real migration chain to a scratch file DB
// so route/auth wiring tests run against the true schema (incl. 00131
// nullable license columns and 00132 nullable vehicle expiries).
func setupLifecycleTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "lifecycle.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })

	migFS, err := fs.Sub(transportdb.Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)
	_, err = provider.Up(context.Background())
	require.NoError(t, err)

	_, err = database.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ('t-lc', 'LC Fleet', 'lc-fleet')`)
	require.NoError(t, err)
	return database
}

func lifecycleRouter(db *sql.DB) chi.Router {
	return lifecycleRouterWith(db, nil, nil)
}

func lifecycleRouterWithFiles(db *sql.DB, files documentFileStore) chi.Router {
	return lifecycleRouterWith(db, files, nil)
}

func lifecycleRouterWith(db *sql.DB, files documentFileStore, ocrClient ocrint.Client) chi.Router {
	r := chi.NewRouter()
	NewDriverLifecycleAPIHandler(application.NewDriverAppService(db), files, contactapp.NewService(db), ocrClient).RegisterRoutes(r)
	return r
}

func lifecycleRequest(t *testing.T, r chi.Router, method, target, tenantID, userID string) *httptest.ResponseRecorder {
	return lifecycleRequestAs(t, r, method, target, tenantID, userID, "driver", "")
}

func lifecycleRequestAs(t *testing.T, r chi.Router, method, target, tenantID, userID, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	ctx := req.Context()
	if userID != "" {
		ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: role})
	}
	if tenantID != "" {
		ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenantID))
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req.WithContext(ctx))
	return rr
}

func TestGetOnboarding_Unauthenticated(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))

	rr := lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/onboarding", "", "")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

// TestGetOnboarding_MissingTenantIs401 — fail-closed contract: an
// authenticated request without a tenant is rejected at the edge with 401,
// never a 500 panic and never a silent default. (Ratchet: this replaced the
// earlier panic-based contract — panicking on request paths turned a bad
// session into a server error.)
func TestGetOnboarding_MissingTenantIs401(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))

	rr := lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/onboarding", "", "drv-1")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestGetOnboarding_ReturnsState(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)
	ctx := context.Background()

	require.NoError(t, application.NewDriverAppService(db).RegisterDriver(ctx, "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))

	rr := lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/onboarding", "t-lc", "drv-1")
	require.Equal(t, http.StatusOK, rr.Code)

	var state map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &state))
	assert.Equal(t, "drv-1", state["driver_id"])
	assert.Equal(t, "profile", state["current_step"])
}

func TestGetOnboardingFunnel_Unauthenticated(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))

	rr := lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/onboarding/funnel", "", "")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestGetOnboardingFunnel_ReturnsCounts(t *testing.T) {
	db := setupLifecycleTestDB(t)
	svc := application.NewDriverAppService(db)
	r := lifecycleRouter(db)
	ctx := context.Background()

	require.NoError(t, svc.RegisterDriver(ctx, "t-lc", "drv-f1", "Stuck Driver", "f1@test.com", "9000000101"))
	require.NoError(t, svc.RegisterDriver(ctx, "t-lc", "drv-f2", "Kyc Driver", "f2@test.com", "9000000102"))
	require.NoError(t, svc.SubmitLicense(ctx, "t-lc", "drv-f2", "DL-F2", "RTO",
		time.Now().Add(-24*time.Hour), time.Now().Add(365*24*time.Hour), nil))

	rr := lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/onboarding/funnel", "t-lc", "drv-f1")
	require.Equal(t, http.StatusOK, rr.Code)

	var funnel struct {
		TenantID    string         `json:"tenant_id"`
		Started     int            `json:"started"`
		InProgress  int            `json:"in_progress"`
		StuckByStep map[string]int `json:"stuck_by_step"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &funnel))
	assert.Equal(t, "t-lc", funnel.TenantID)
	assert.Equal(t, 2, funnel.Started)
	assert.Equal(t, 2, funnel.InProgress)
	assert.Equal(t, 1, funnel.StuckByStep["profile"])
	assert.Equal(t, 1, funnel.StuckByStep["kyc_documents"])
}

func TestGetOnboarding_TenantIsolation(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)
	ctx := context.Background()

	require.NoError(t, application.NewDriverAppService(db).RegisterDriver(ctx, "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))

	// Tenant B asking for tenant A's driver gets only the generic empty
	// state — none of tenant A's onboarding data leaks across the boundary.
	rr := lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/onboarding", "t-other", "drv-1")
	require.Equal(t, http.StatusOK, rr.Code)

	var state map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &state))
	assert.Equal(t, "profile", state["current_step"])
	assert.Empty(t, state["completed_steps"])
}

func TestReviewerEndpoints_DriverForbidden(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)
	ctx := context.Background()

	require.NoError(t, application.NewDriverAppService(db).RegisterDriver(ctx, "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))

	// A driver session must never self-approve: license verify, claim
	// verify and vehicle assignment are reviewer-only.
	rr := lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/drv-1/verify", "t-lc", "drv-1", "driver",
		`{"license_id":"lic-1","approve":true,"reason":"self approve"}`)
	assert.Equal(t, http.StatusForbidden, rr.Code)

	rr = lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/drv-1/vehicle-claims/claim-1/verify", "t-lc", "drv-1", "driver",
		`{"approve":true,"reason":"self approve"}`)
	assert.Equal(t, http.StatusForbidden, rr.Code)

	rr = lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/drv-1/vehicle-assignments", "t-lc", "drv-1", "driver",
		`{"vehicle_id":"veh-1","assignment_type":"dedicated"}`)
	assert.Equal(t, http.StatusForbidden, rr.Code)
}

func TestReviewerEndpoints_Unauthenticated(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))

	rr := lifecycleRequest(t, r, http.MethodPost, "/api/v1/drivers/drv-1/verify", "", "")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestReviewerEndpoints_AdminPassesGate(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)

	// Admin sessions reach the service layer (result code is the service's
	// business, but it must never be the role gate).
	rr := lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/drv-1/verify", "t-lc", "admin-1", "admin",
		`{"license_id":"lic-missing","approve":true,"reason":"reviewed"}`)
	assert.NotEqual(t, http.StatusForbidden, rr.Code)

	rr = lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/drv-1/verify", "t-lc", "org-1", "org_admin",
		`{"license_id":"lic-missing","approve":true,"reason":"reviewed"}`)
	assert.NotEqual(t, http.StatusForbidden, rr.Code)
}

func TestSubmitLicense_BadExpiryRejected(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)
	ctx := context.Background()

	require.NoError(t, application.NewDriverAppService(db).RegisterDriver(ctx, "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))

	// A missing/malformed expiry must fail the request, never fabricate +5y.
	rr := lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/me/license", "t-lc", "drv-1", "driver",
		`{"license_number":"DL-XYZ-1","issuing_authority":"RTO","expires_on":"not-a-date"}`)
	assert.Equal(t, http.StatusBadRequest, rr.Code)
}

func TestSubmitLicense_ValidAccepted(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)
	ctx := context.Background()

	require.NoError(t, application.NewDriverAppService(db).RegisterDriver(ctx, "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))

	rr := lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/me/license", "t-lc", "drv-1", "driver",
		`{"license_number":"DL-XYZ-1","issuing_authority":"RTO","expires_on":"2032-12-31","classes":["LMV"]}`)
	require.Equal(t, http.StatusOK, rr.Code)
}

func TestSubmitForVerification_RouteWired(t *testing.T) {
	db := setupLifecycleTestDB(t)
	svc := application.NewDriverAppService(db)
	r := lifecycleRouter(db)
	ctx := context.Background()

	// The mobile app's final onboarding step posts here: an unregistered
	// route used to 404, stranding drivers at the last step.
	rr := lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/me/verification/submit", "t-lc", "drv-1", "driver", "")
	assert.NotEqual(t, http.StatusNotFound, rr.Code, "route must be registered")

	// Unauthenticated → 401, not 404.
	rr = lifecycleRequest(t, r, http.MethodPost, "/api/v1/drivers/me/verification/submit", "", "")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)

	// No license yet → 400 (service contract, not a routing artifact).
	require.NoError(t, svc.RegisterDriver(ctx, "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))
	rr = lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/me/verification/submit", "t-lc", "drv-1", "driver", "")
	assert.Equal(t, http.StatusBadRequest, rr.Code)

	// With license → 200, onboarding submitted.
	require.NoError(t, svc.SubmitLicense(ctx, "t-lc", "drv-1", "DL-XYZ-1", "RTO",
		time.Now().Add(-24*time.Hour), time.Now().Add(365*24*time.Hour), nil))
	rr = lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/me/verification/submit", "t-lc", "drv-1", "driver", "")
	require.Equal(t, http.StatusOK, rr.Code)

	state, err := svc.GetOnboardingState(ctx, "t-lc", "drv-1")
	require.NoError(t, err)
	assert.Equal(t, "submitted", state.OverallStatus)
}

type fakeDocumentFileStore struct {
	gotType string
	gotID   string
	file    domain.File
	err     error
}

func (f *fakeDocumentFileStore) UploadFile(_ context.Context, _ *multipart.FileHeader, uploadableType, uploadableID string) (domain.File, error) {
	f.gotType, f.gotID = uploadableType, uploadableID
	return f.file, f.err
}

func TestUploadableTypeForDocument(t *testing.T) {
	assert.Equal(t, "driver_license", uploadableTypeForDocument("dl_front"))
	assert.Equal(t, "driver_license", uploadableTypeForDocument("dl_back"))
	assert.Equal(t, "vehicle_rc", uploadableTypeForDocument("vehicle_rc"))
	assert.Equal(t, "general", uploadableTypeForDocument("aadhaar_front"))
	assert.Equal(t, "general", uploadableTypeForDocument("profile_photo"))
}

// Ratchet: the mobile vault posts multipart (file + document_type + client_hash).
// Pre-fix the handler only decoded JSON and answered 400 "invalid body".
func TestSubmitDocument_MultipartStoresFileAndMetadata(t *testing.T) {
	db := setupLifecycleTestDB(t)
	store := &fakeDocumentFileStore{
		file: domain.File{ID: "file-1", MimeType: "image/png", Size: 42},
	}
	r := lifecycleRouterWithFiles(db, store)
	require.NoError(t, application.NewDriverAppService(db).RegisterDriver(context.Background(), "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "dl.png")
	require.NoError(t, err)
	_, err = fw.Write([]byte("not-a-real-png"))
	require.NoError(t, err)
	require.NoError(t, mw.WriteField("document_type", "dl_front"))
	require.NoError(t, mw.WriteField("client_hash", "abc123"))
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/v1/drivers/me/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	ctx := context.WithValue(req.Context(), auth.ContextUser, &auth.SessionData{UserID: "drv-1", Role: "driver"})
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID("t-lc"))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req.WithContext(ctx))

	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
	assert.Equal(t, "driver_license", store.gotType)
	assert.Equal(t, "drv-1", store.gotID)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["success"])
	assert.NotEmpty(t, resp["document_id"])
	assert.Equal(t, "/files/file-1", resp["storage_key"])

	var storageKey, mimeType string
	var size int64
	require.NoError(t, db.QueryRow(`SELECT storage_key, mime_type, file_size_bytes FROM driver_compliance_documents WHERE driver_id = 'drv-1'`).Scan(&storageKey, &mimeType, &size))
	assert.Equal(t, "/files/file-1", storageKey)
	assert.Equal(t, "image/png", mimeType)
	assert.EqualValues(t, 42, size)
}

func TestSubmitDocument_MultipartRequiresFileStore(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)
	require.NoError(t, application.NewDriverAppService(db).RegisterDriver(context.Background(), "t-lc", "drv-1", "Route Driver", "route@test.com", "9000000001"))

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_, err := mw.CreateFormFile("file", "dl.png")
	require.NoError(t, err)
	require.NoError(t, mw.WriteField("document_type", "dl_front"))
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/v1/drivers/me/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	ctx := context.WithValue(req.Context(), auth.ContextUser, &auth.SessionData{UserID: "drv-1", Role: "driver"})
	ctx = shared.ContextWithTenantID(ctx, shared.TenantID("t-lc"))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req.WithContext(ctx))

	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
}

func TestSupportTickets_Unauthenticated(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))

	rr := lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/support/tickets", "", "")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)

	rr = lifecycleRequest(t, r, http.MethodPost, "/api/v1/drivers/me/support/tickets", "", "")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestSupportTickets_DriverCreatesAndListsOwn(t *testing.T) {
	db := setupLifecycleTestDB(t)
	r := lifecycleRouter(db)

	rr := lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/me/support/tickets", "t-lc", "drv-1", "driver",
		`{"subject":"Fuel card blocked","category":"kharcha","message":"Card declined at pump"}`)
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())

	var created map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &created))
	ticket, _ := created["ticket"].(string)
	require.NotEmpty(t, ticket)

	rr = lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/support/tickets", "t-lc", "drv-1")
	require.Equal(t, http.StatusOK, rr.Code)

	var list struct {
		Tickets []contactapp.MyTicketRow `json:"tickets"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &list))
	require.Len(t, list.Tickets, 1)
	assert.Equal(t, ticket, list.Tickets[0].TicketNumber)
	assert.Equal(t, "kharcha", list.Tickets[0].Category)

	// A second driver in the same tenant must not see the first driver's ticket.
	rr = lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/support/tickets", "t-lc", "drv-2")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &list))
	assert.Empty(t, list.Tickets)

	// Same user under another tenant: still invisible.
	rr = lifecycleRequest(t, r, http.MethodGet, "/api/v1/drivers/me/support/tickets", "t-other", "drv-1")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &list))
	assert.Empty(t, list.Tickets)
}

func TestSupportTickets_RequiresSubjectAndMessage(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))

	rr := lifecycleRequestAs(t, r, http.MethodPost, "/api/v1/drivers/me/support/tickets", "t-lc", "drv-1", "driver",
		`{"subject":"","message":"no subject"}`)
	assert.Equal(t, http.StatusBadRequest, rr.Code)
}

// fakeTextOCR proves the handler returns exactly what the provider extracted
// and nothing it invented.
type fakeTextOCR struct {
	text   string
	err    error
	gotRef string
}

func (f *fakeTextOCR) Extract(context.Context, string) (ocrint.Result, error) {
	return ocrint.Result{}, f.err
}

func (f *fakeTextOCR) ExtractText(_ context.Context, ref string) (string, error) {
	f.gotRef = ref
	return f.text, f.err
}

const pngImageConst = "\x89PNG\r\n\x1a\nfake-image-body"

func receiptRequest(t *testing.T, r chi.Router, image []byte, tenantID, userID string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "receipt.bin")
	require.NoError(t, err)
	_, err = fw.Write(image)
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/v1/drivers/me/receipt-ocr", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	ctx := req.Context()
	if userID != "" {
		ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: "driver"})
	}
	if tenantID != "" {
		ctx = shared.ContextWithTenantID(ctx, shared.TenantID(tenantID))
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req.WithContext(ctx))
	return rr
}

func TestReceiptOCR_Unauthenticated(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))
	rr := receiptRequest(t, r, []byte(pngImageConst), "", "")
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestReceiptOCR_UnconfiguredIs503(t *testing.T) {
	db := setupLifecycleTestDB(t)

	// Mock provider = no real extraction: 503, never fake text.
	r := lifecycleRouterWith(db, &fakeDocumentFileStore{}, ocrint.NewMockClient())
	rr := receiptRequest(t, r, []byte(pngImageConst), "t-lc", "drv-1")
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)

	// No provider wired at all is also 503.
	r = lifecycleRouter(db)
	rr = receiptRequest(t, r, []byte(pngImageConst), "t-lc", "drv-1")
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
}

func TestReceiptOCR_NonImageIs400(t *testing.T) {
	r := lifecycleRouter(setupLifecycleTestDB(t))
	rr := receiptRequest(t, r, []byte("definitely not an image"), "t-lc", "drv-1")
	assert.Equal(t, http.StatusBadRequest, rr.Code)
}

func TestReceiptOCR_ReturnsProviderText(t *testing.T) {
	db := setupLifecycleTestDB(t)
	store := &fakeDocumentFileStore{file: domain.File{ID: "file-9", MimeType: "image/png", Size: int64(len(pngImageConst))}}
	provider := &fakeTextOCR{text: "TOTAL 450.00"}
	r := lifecycleRouterWith(db, store, provider)

	rr := receiptRequest(t, r, []byte(pngImageConst), "t-lc", "drv-1")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var resp map[string]string
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	assert.Equal(t, "TOTAL 450.00", resp["text"])
	assert.Equal(t, "/files/file-9", provider.gotRef)
}
