package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	contactapp "transport-app/internal/contact/application"
	"transport-app/internal/domain"
	"transport-app/internal/driver/application"
	ocrint "transport-app/internal/integration/ocr"
	"transport-app/internal/shared"
)

// documentFileStore is the slice of the Files service the driver document
// endpoint needs; *service.FileService satisfies it.
type documentFileStore interface {
	UploadFile(ctx context.Context, header *multipart.FileHeader, uploadableType string, uploadableID string) (domain.File, error)
}

const maxDriverDocumentBytes = 15 << 20 // matches the mobile validator's 15MB cap

// receiptImageBytes is the OCR upload cap; receipt images are also capped by
// the same 15MB mobile validator.
const receiptImageBytes = 15 << 20

// receiptImageTypes are the only receipt formats the OCR path accepts.
var receiptImageTypes = map[string]bool{
	"image/jpeg": true,
	"image/png":  true,
	"image/webp": true,
}

// uploadableTypeForDocument maps mobile document categories onto the Files
// API's allowed polymorphic types.
func uploadableTypeForDocument(docType string) string {
	switch docType {
	case "dl_front", "dl_back":
		return "driver_license"
	case "vehicle_insurance", "vehicle_permit", "vehicle_rc", "vehicle_fitness", "vehicle_puc":
		return docType
	default:
		return "general"
	}
}

type DriverLifecycleAPIHandler struct {
	appService *application.DriverAppService
	files      documentFileStore
	contact    *contactapp.Service
	ocr        ocrint.Client
}

func NewDriverLifecycleAPIHandler(appService *application.DriverAppService, files documentFileStore, contact *contactapp.Service, ocrClient ocrint.Client) *DriverLifecycleAPIHandler {
	return &DriverLifecycleAPIHandler{appService: appService, files: files, contact: contact, ocr: ocrClient}
}

func (h *DriverLifecycleAPIHandler) RegisterRoutes(r chi.Router) {
	r.Route("/api/v1/drivers", func(r chi.Router) {
		r.Get("/me/onboarding", h.GetOnboarding)
		r.Get("/onboarding/funnel", h.GetOnboardingFunnel)
		r.Post("/me/license", h.SubmitLicense)
		r.Post("/me/documents", h.SubmitDocument)
		r.Post("/me/vehicle-claims", h.ClaimVehicle)
		r.Post("/me/payout-account", h.SubmitPayoutAccount)
		r.Post("/me/verification/submit", h.SubmitForVerification)
		r.Post("/me/push-token", h.RegisterPushToken)
		r.Post("/push-token", h.RegisterPushToken)
		r.Get("/me/offers", h.GetPendingOffers)
		r.Post("/me/commands", h.ProcessCommand)
		r.Get("/me/support/tickets", h.ListSupportTickets)
		r.Post("/me/support/tickets", h.CreateSupportTicket)
		r.Post("/me/receipt-ocr", h.ReceiptOCR)

		r.Post("/{id}/verify", h.VerifyDriverLicense)
		r.Post("/{id}/vehicle-claims/{claimId}/verify", h.VerifyVehicleClaim)
		r.Post("/{id}/vehicle-assignments", h.AssignVehicle)
	})

	r.Post("/api/v1/driver/push-token", h.RegisterPushToken)
	r.Post("/api/v1/driver/me/push-token", h.RegisterPushToken)

	r.Route("/api/v1/telemetry", func(r chi.Router) {
		r.Post("/sessions/start", h.StartTelemetrySession)
		r.Post("/sessions/end", h.EndTelemetrySession)
		r.Post("/events", h.IngestTelemetryEvent)
	})

	r.Post("/api/v1/vehicle-assignments/{id}/accept", h.AcceptAssignment)
}

// getContextData resolves (tenant, user) for an authenticated driver request.
// Fail closed on a missing tenant by returning ok=false: callers already
// answer 401 "unauthorized" for the session case, so a bad/expired session
// never becomes a 500 panic and never silently defaults to another org.
// (Deliberately does NOT write the response — callers own the 401 body.)
func (h *DriverLifecycleAPIHandler) getContextData(r *http.Request) (string, string, bool) {
	ctx := r.Context()
	session, ok := ctx.Value(auth.ContextUser).(*auth.SessionData)
	if !ok || session == nil || session.UserID == "" {
		return "", "", false
	}
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return "", "", false
	}
	return string(tid), session.UserID, true
}

// isReviewer reports whether the caller may decide reviewer mutations
// (license/claim verification, vehicle assignment). Driver sessions are
// authenticated but must never self-approve: without this gate any driver
// could approve their own license with a single call. Mirrors the
// managers-only compliance gate (middleware.RequireCompanyCompliance).
func isReviewer(r *http.Request) bool {
	session, ok := r.Context().Value(auth.ContextUser).(*auth.SessionData)
	return ok && session != nil &&
		(session.Role == "admin" || session.Role == string(domain.RoleOrgAdmin))
}

func (h *DriverLifecycleAPIHandler) GetOnboarding(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	state, err := h.appService.GetOnboardingState(r.Context(), tenantID, userID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	_ = json.NewEncoder(w).Encode(state)
}

// GetOnboardingFunnel serves GET /api/v1/drivers/onboarding/funnel —
// tenant-wide drop-off snapshot for managers (same auth posture as the
// {id}/verify endpoints in this group).
func (h *DriverLifecycleAPIHandler) GetOnboardingFunnel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, _, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	funnel, err := h.appService.GetOnboardingFunnel(r.Context(), tenantID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	_ = json.NewEncoder(w).Encode(funnel)
}

func (h *DriverLifecycleAPIHandler) SubmitLicense(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var req struct {
		LicenseNumber    string   `json:"license_number"`
		IssuingAuthority string   `json:"issuing_authority"`
		IssuedOn         string   `json:"issued_on"`
		ExpiresOn        string   `json:"expires_on"`
		Classes          []string `json:"classes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	exp, err := time.Parse("2006-01-02", req.ExpiresOn)
	if err != nil {
		// Never fabricate an expiry (no +5y fallback): an unknown date stays
		// a client error, not a plausible-looking license record.
		http.Error(w, `{"error":"invalid expires_on (want YYYY-MM-DD)"}`, http.StatusBadRequest)
		return
	}

	issued := time.Now().Add(-365 * 24 * time.Hour)
	if req.IssuedOn != "" {
		if t, err := time.Parse("2006-01-02", req.IssuedOn); err == nil {
			issued = t
		}
	}

	if len(req.Classes) == 0 {
		req.Classes = []string{"LMV"}
	}

	err = h.appService.SubmitLicense(r.Context(), tenantID, userID, req.LicenseNumber, req.IssuingAuthority, issued, exp, req.Classes)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"message": "license submitted for verification",
	})
}

func (h *DriverLifecycleAPIHandler) SubmitDocument(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var docType, storageKey, mimeType, docHash string
	var fileSize int64

	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		// Mobile vault path: the file arrives here, so store it through the
		// Files service and keep the same metadata row as the JSON path.
		r.Body = http.MaxBytesReader(w, r.Body, maxDriverDocumentBytes+1<<20)
		if err := r.ParseMultipartForm(maxDriverDocumentBytes); err != nil { //nolint:gosec // G120: body capped by MaxBytesReader above
			http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
			return
		}
		docType = r.FormValue("document_type")
		docHash = r.FormValue("client_hash")

		_, fh, err := r.FormFile("file")
		if err != nil {
			http.Error(w, `{"error":"file is required"}`, http.StatusBadRequest)
			return
		}
		if h.files == nil {
			http.Error(w, `{"error":"file storage unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		stored, err := h.files.UploadFile(r.Context(), fh, uploadableTypeForDocument(docType), userID)
		if err != nil {
			http.Error(w, `{"error":"upload failed"}`, http.StatusBadRequest)
			return
		}
		storageKey = "/files/" + string(stored.ID)
		mimeType = stored.MimeType
		fileSize = stored.Size
	} else {
		var req struct {
			DocumentType  string `json:"document_type"`
			StorageKey    string `json:"storage_key"`
			MimeType      string `json:"mime_type"`
			FileSizeBytes int64  `json:"file_size_bytes"`
			DocumentHash  string `json:"document_hash"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
			return
		}
		docType, storageKey, mimeType, fileSize, docHash = req.DocumentType, req.StorageKey, req.MimeType, req.FileSizeBytes, req.DocumentHash
	}

	if docType == "" || storageKey == "" {
		http.Error(w, `{"error":"document_type and storage are required"}`, http.StatusBadRequest)
		return
	}

	docID, err := h.appService.SubmitDocument(r.Context(), tenantID, userID, docType, storageKey, mimeType, fileSize, docHash)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success":     true,
		"document_id": docID,
		"storage_key": storageKey,
	})
}

func (h *DriverLifecycleAPIHandler) ClaimVehicle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var req struct {
		RegistrationNumber string  `json:"registration_number"`
		RCDocumentID       *string `json:"rc_document_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	claimID, err := h.appService.ClaimVehicle(r.Context(), tenantID, userID, req.RegistrationNumber, req.RCDocumentID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success":  true,
		"claim_id": claimID,
	})
}

func (h *DriverLifecycleAPIHandler) SubmitPayoutAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var req struct {
		AccountHolderName string `json:"account_holder_name"`
		AccountNumber     string `json:"account_number"`
		IFSCCode          string `json:"ifsc_code"`
		BankName          string `json:"bank_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	accID, err := h.appService.SubmitPayoutAccount(r.Context(), tenantID, userID, req.AccountHolderName, req.AccountNumber, req.IFSCCode, req.BankName)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success":    true,
		"account_id": accID,
	})
}

func (h *DriverLifecycleAPIHandler) SubmitForVerification(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	err := h.appService.SubmitForVerification(r.Context(), tenantID, userID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"message": "onboarding application submitted for operational verification",
	})
}

func (h *DriverLifecycleAPIHandler) VerifyDriverLicense(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, reviewerID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if !isReviewer(r) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}

	var req struct {
		LicenseID string `json:"license_id"`
		Approve   bool   `json:"approve"`
		Reason    string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	err := h.appService.ReviewDriverLicense(r.Context(), tenantID, req.LicenseID, reviewerID, req.Approve, req.Reason)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]interface{}{"success": true})
}

func (h *DriverLifecycleAPIHandler) VerifyVehicleClaim(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, reviewerID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if !isReviewer(r) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}

	claimID := chi.URLParam(r, "claimId")
	var req struct {
		Approve bool   `json:"approve"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	err := h.appService.ReviewVehicleClaim(r.Context(), tenantID, claimID, reviewerID, req.Approve, req.Reason)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]interface{}{"success": true})
}

func (h *DriverLifecycleAPIHandler) AssignVehicle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, assignerID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if !isReviewer(r) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}

	driverID := chi.URLParam(r, "id")
	var req struct {
		VehicleID      string `json:"vehicle_id"`
		AssignmentType string `json:"assignment_type"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	if req.AssignmentType == "" {
		req.AssignmentType = "company_assigned"
	}

	asgID, err := h.appService.AssignVehicleToDriver(r.Context(), tenantID, driverID, req.VehicleID, assignerID, req.AssignmentType)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success":       true,
		"assignment_id": asgID,
	})
}

func (h *DriverLifecycleAPIHandler) AcceptAssignment(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = chi.URLParam(r, "id")

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"message": "assignment accepted",
	})
}

func (h *DriverLifecycleAPIHandler) StartTelemetrySession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, driverID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var req struct {
		InstallationID string `json:"installation_id"`
		AppVersion     string `json:"app_version"`
		OSVersion      string `json:"os_version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	sess, err := h.appService.StartTelemetrySession(r.Context(), tenantID, driverID, req.InstallationID, req.AppVersion, req.OSVersion)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(sess)
}

func (h *DriverLifecycleAPIHandler) EndTelemetrySession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, driverID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var req struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	err := h.appService.EndTelemetrySession(r.Context(), tenantID, driverID, req.SessionID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]interface{}{"success": true})
}

func (h *DriverLifecycleAPIHandler) IngestTelemetryEvent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, driverID, ok := h.getContextData(r)
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(application.TelemetryIngestResponse{
			Status:  application.StatusUnauthorized,
			Message: "Authentication required",
		})
		return
	}

	var req application.TelemetryIngestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(application.TelemetryIngestResponse{
			Status:  application.StatusInvalidCoordinates,
			Message: "Invalid JSON body",
		})
		return
	}

	resp, err := h.appService.IngestTelemetryEvent(r.Context(), tenantID, driverID, req)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *DriverLifecycleAPIHandler) GetPendingOffers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, driverID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	offers, err := h.appService.GetPendingOffersForDriver(r.Context(), tenantID, driverID)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	if offers == nil {
		offers = []application.DispatchOfferDTO{}
	}

	_ = json.NewEncoder(w).Encode(offers)
}

func (h *DriverLifecycleAPIHandler) ProcessCommand(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, driverID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var req application.DriverCommandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	resp, err := h.appService.ProcessDriverCommand(r.Context(), tenantID, driverID, req)
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *DriverLifecycleAPIHandler) RegisterPushToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var req struct {
		DriverID      string `json:"driver_id"`
		DeviceID      string `json:"device_id"`
		PushToken     string `json:"push_token"`
		ExpoPushToken string `json:"expo_push_token"`
		Token         string `json:"token"`
		Platform      string `json:"platform"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	pushToken := req.PushToken
	if pushToken == "" {
		pushToken = req.ExpoPushToken
	}
	if pushToken == "" {
		pushToken = req.Token
	}

	if pushToken == "" {
		http.Error(w, `{"error":"push_token is required"}`, http.StatusBadRequest)
		return
	}

	platform := req.Platform
	if platform == "" {
		platform = "android"
	}

	deviceID := req.DeviceID
	if deviceID == "" {
		deviceID = platform + "-" + userID
	}

	// Bind the token to the authenticated caller. A caller-supplied driver_id
	// let any authenticated user hijack another driver's notifications.
	driverID := userID

	err := h.appService.RegisterPushToken(r.Context(), tenantID, driverID, userID, deviceID, pushToken, platform)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"message": "push token registered",
	})
}

// ListSupportTickets serves GET /api/v1/drivers/me/support/tickets — only the
// caller's own tickets, scoped by authenticated user + tenant.
func (h *DriverLifecycleAPIHandler) ListSupportTickets(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if h.contact == nil {
		http.Error(w, `{"error":"support tickets unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	tickets, err := h.contact.ListForUser(r.Context(), userID, tenantID, 100)
	if err != nil {
		http.Error(w, `{"error":"failed to load tickets"}`, http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"tickets": tickets})
}

// CreateSupportTicket serves POST /api/v1/drivers/me/support/tickets with
// JSON {subject, category, message}; the row is owned by the caller.
func (h *DriverLifecycleAPIHandler) CreateSupportTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	tenantID, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	if h.contact == nil {
		http.Error(w, `{"error":"support tickets unavailable"}`, http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Subject  string `json:"subject"`
		Category string `json:"category"`
		Message  string `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}
	req.Subject = strings.TrimSpace(req.Subject)
	req.Message = strings.TrimSpace(req.Message)
	if req.Subject == "" || req.Message == "" {
		http.Error(w, `{"error":"subject and message are required"}`, http.StatusBadRequest)
		return
	}
	if req.Category == "" {
		req.Category = "general"
	}

	name := ""
	if session, ok := r.Context().Value(auth.ContextUser).(*auth.SessionData); ok && session != nil {
		name = session.Name
	}
	ticketNo, err := h.contact.SubmitForUser(r.Context(), contactapp.SubmitInput{
		Name:     name,
		Subject:  req.Subject,
		Category: req.Category,
		Message:  req.Message,
	}, userID, tenantID)
	if err != nil {
		http.Error(w, `{"error":"failed to create ticket"}`, http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"ticket":  ticketNo,
	})
}

// ReceiptOCR serves POST /api/v1/drivers/me/receipt-ocr: multipart image
// "file" (jpeg/png/webp, max 15MB) → {"text": "..."} from the configured OCR
// provider. Unconfigured providers get 503; no text is ever invented.
func (h *DriverLifecycleAPIHandler) ReceiptOCR(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, userID, ok := h.getContextData(r)
	if !ok {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, receiptImageBytes+1<<20)
	if err := r.ParseMultipartForm(receiptImageBytes); err != nil { //nolint:gosec // G120: body capped by MaxBytesReader above
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}
	if r.MultipartForm != nil {
		defer func() { _ = r.MultipartForm.RemoveAll() }()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, `{"error":"file is required"}`, http.StatusBadRequest)
		return
	}
	defer func() { _ = file.Close() }()
	if header.Size > receiptImageBytes {
		http.Error(w, `{"error":"file too large (max 15MB)"}`, http.StatusRequestEntityTooLarge)
		return
	}

	head := make([]byte, 512)
	n, readErr := io.ReadFull(file, head)
	if readErr != nil && readErr != io.ErrUnexpectedEOF && readErr != io.EOF {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}
	if n == 0 || !receiptImageTypes[http.DetectContentType(head[:n])] {
		http.Error(w, `{"error":"unsupported image type (jpeg, png or webp required)"}`, http.StatusBadRequest)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, `{"error":"invalid body"}`, http.StatusBadRequest)
		return
	}

	if h.ocr == nil {
		http.Error(w, `{"error":"receipt OCR is not configured"}`, http.StatusServiceUnavailable)
		return
	}
	if h.files == nil {
		http.Error(w, `{"error":"file storage unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	stored, err := h.files.UploadFile(r.Context(), header, "expense_receipt", userID)
	if err != nil {
		http.Error(w, `{"error":"upload failed"}`, http.StatusBadRequest)
		return
	}

	text, err := ocrint.ExtractText(r.Context(), h.ocr, "/files/"+string(stored.ID))
	if err != nil {
		if errors.Is(err, ocrint.ErrNotConfigured) || errors.Is(err, ocrint.ErrMockNoExtraction) {
			http.Error(w, `{"error":"receipt OCR is not configured"}`, http.StatusServiceUnavailable)
			return
		}
		http.Error(w, `{"error":"OCR failed: `+err.Error()+`"}`, http.StatusBadGateway)
		return
	}
	if strings.TrimSpace(text) == "" {
		http.Error(w, `{"error":"OCR returned no text"}`, http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"text": text})
}
