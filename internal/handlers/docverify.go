package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/docverify"
	"transport-app/internal/integration/vahan"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/taxverify"
)

// DocVerifyHandlers is the freight document verification queue: forged /
// tampered document detection for invoices, e-way bills, LRs and PODs.
// RBAC reuses the document-vault resources (documents:read / documents:upload).
type DocVerifyHandlers struct {
	*App
	alerter         docverify.Alerter
	tax             taxverify.Provider
	vehicleRegistry vahan.Client
}

// NewDocVerifyHandlers wires the optional external clients and alert sink.
// The GST provider comes from TAXVERIFY_* env; Vahan stays nil until a real
// provider exists (the mock must never be presented as a live RC check).
func NewDocVerifyHandlers(app *App, alerter docverify.Alerter) *DocVerifyHandlers {
	tax, _ := taxverify.New(taxverify.ConfigFromEnv())
	return &DocVerifyHandlers{App: app, alerter: alerter, tax: tax}
}

func (h *DocVerifyHandlers) service() *docverify.Service {
	return docverify.NewService(docverify.NewSQLRepository(h.DB), docverify.Options{
		TaxVerifier:     h.tax,
		VehicleRegistry: h.vehicleRegistry,
		Alerter:         h.alerter,
	})
}

// Routes mounts the HTML queue and detail pages at /doc-verify.
func (h *DocVerifyHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "read")).Get("/", h.Queue)
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "upload")).Post("/", h.Submit)
	r.With(middleware.ResourcePermission(h.AuthSrv, "documents", "read")).Get("/{id}", h.Show)
}

// RegisterAPIRoutes mounts the JSON API inside the authenticated API group.
func (h *DocVerifyHandlers) RegisterAPIRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "documents", "read")).Get("/api/v1/doc-verifications", h.APIList)
	r.With(middleware.RequirePermission(h.AuthSrv, "documents", "upload")).Post("/api/v1/doc-verifications", h.APISubmit)
	r.With(middleware.RequirePermission(h.AuthSrv, "documents", "read")).Get("/api/v1/doc-verifications/{id}", h.APIGet)
}

// Queue lists the tenant's verification runs and renders the submit form.
func (h *DocVerifyHandlers) Queue(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	f := docverify.Filter{
		Verdict: r.URL.Query().Get("verdict"),
		DocType: r.URL.Query().Get("doc_type"),
		Search:  r.URL.Query().Get("q"),
		Limit:   100,
	}
	runs, total, err := h.service().List(r.Context(), tenantID, f)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load verifications", err.Error(), user)
		return
	}
	h.renderPage(w, r, "doc_verify_queue.html", PageData{
		Title: "Document Verification",
		User:  user,
		Extra: map[string]interface{}{
			"Runs": runs, "Total": total,
			"Verdict": f.Verdict, "DocType": f.DocType, "Search": f.Search,
		},
	})
}

// Show renders one run with the per-check reasons.
func (h *DocVerifyHandlers) Show(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	run, err := h.service().Get(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, docverify.ErrNotFound) {
			h.renderError(w, http.StatusNotFound, "Verification not found", "No verification with that id in this tenant.", user)
			return
		}
		h.renderError(w, http.StatusInternalServerError, "Failed to load verification", err.Error(), user)
		return
	}
	h.renderPage(w, r, "doc_verify_detail.html", PageData{
		Title: "Verification " + run.DocumentNumber,
		User:  user,
		Extra: map[string]interface{}{"Run": run},
	})
}

// Submit verifies a document posted from the HTML form.
func (h *DocVerifyHandlers) Submit(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form", err.Error(), user)
		return
	}
	in := docverify.Input{
		DocType:           docverify.DocType(r.FormValue("doc_type")),
		DocumentNumber:    r.FormValue("document_number"),
		DocumentDate:      r.FormValue("document_date"),
		PartyGSTIN:        r.FormValue("party_gstin"),
		SupplierStateCode: r.FormValue("supplier_state_code"),
		VehicleNumber:     r.FormValue("vehicle_number"),
		DriverRef:         r.FormValue("driver_ref"),
		TaxableAmount:     formFloat(r, "taxable_amount"),
		TaxAmount:         formFloat(r, "tax_amount"),
		LineTotal:         formFloat(r, "line_total"),
		TotalAmount:       formFloat(r, "total_amount"),
		EWBNumber:         r.FormValue("ewb_number"),
		EWBDate:           r.FormValue("ewb_date"),
		EWBValidUntil:     r.FormValue("ewb_valid_until"),
		AttachmentHash:    r.FormValue("attachment_hash"),
	}
	submittedBy := ""
	if user != nil {
		submittedBy = user.UserID
	}
	run, err := h.service().Verify(r.Context(), tenantID, submittedBy, in)
	if err != nil {
		if errors.Is(err, docverify.ErrInvalidInput) {
			h.renderError(w, http.StatusBadRequest, "Invalid document", err.Error(), user)
			return
		}
		h.renderError(w, http.StatusInternalServerError, "Verification failed", err.Error(), user)
		return
	}
	http.Redirect(w, r, "/doc-verify/"+run.ID, http.StatusSeeOther)
}

// APIList returns the tenant's verification queue as JSON.
func (h *DocVerifyHandlers) APIList(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	f := docverify.Filter{
		Verdict: r.URL.Query().Get("verdict"),
		DocType: r.URL.Query().Get("doc_type"),
		Search:  r.URL.Query().Get("q"),
		Limit:   limit,
		Offset:  offset,
	}
	runs, total, err := h.service().List(r.Context(), tenantID, f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if runs == nil {
		runs = []docverify.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"items": runs, "total": total, "limit": f.Limit, "offset": f.Offset,
	})
}

// APIGet returns one verification run; another tenant's id is a 404.
func (h *DocVerifyHandlers) APIGet(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	run, err := h.service().Get(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, docverify.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "verification not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// APISubmit verifies a document posted as JSON (the mobile/integration path).
func (h *DocVerifyHandlers) APISubmit(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	var in docverify.Input
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	submittedBy := ""
	if user != nil {
		submittedBy = user.UserID
	}
	run, err := h.service().Verify(r.Context(), tenantID, submittedBy, in)
	if err != nil {
		if errors.Is(err, docverify.ErrInvalidInput) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, run)
}
