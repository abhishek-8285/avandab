package handlers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"transport-app/internal/auth"
	"transport-app/internal/inspection"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// InspectionHandlers is the paperless-inspection vertical slice (migration
// 00219): template admin, inspection runs and the review queue.
type InspectionHandlers struct {
	*App
}

func (h *InspectionHandlers) service() *inspection.Service {
	return inspection.NewService(inspection.NewSQLRepository(h.DB))
}

// Routes mounts the inspection HTML pages at /inspections.
// RBAC reuses existing resources: vehicles:read for viewing, maintenance
// create/update for capture and review (no new permissions).
func (h *InspectionHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "vehicles", "read")).Get("/", h.Index)
	r.With(middleware.ResourcePermission(h.AuthSrv, "vehicles", "read")).Get("/new", h.NewForm)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "create")).Post("/", h.Start)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "update")).Get("/review", h.ReviewQueue)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "read")).Get("/templates", h.TemplateList)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "update")).Get("/templates/new", h.TemplateNew)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "update")).Post("/templates", h.TemplateCreate)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "update")).Get("/templates/{id}/edit", h.TemplateEdit)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "update")).Post("/templates/{id}", h.TemplateUpdate)
	r.With(middleware.ResourcePermission(h.AuthSrv, "vehicles", "read")).Get("/{id}", h.Show)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "create")).Post("/{id}/media", h.UploadMedia)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "create")).Post("/{id}/draft", h.SaveDraft)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "create")).Post("/{id}/submit", h.Submit)
	r.With(middleware.ResourcePermission(h.AuthSrv, "maintenance", "update")).Post("/{id}/review", h.Review)
}

// RegisterAPIRoutes mounts the JSON API inside the authenticated API group.
func (h *InspectionHandlers) RegisterAPIRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "read")).Get("/api/v1/inspections", h.APIList)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "create")).Post("/api/v1/inspections", h.APIStart)
	r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "read")).Get("/api/v1/inspections/{id}", h.APIGet)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "create")).Post("/api/v1/inspections/{id}/media", h.APIAddMedia)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "create")).Post("/api/v1/inspections/{id}/submit", h.APISubmit)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "update")).Post("/api/v1/inspections/{id}/review", h.APIReview)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "read")).Get("/api/v1/inspection-templates", h.APITemplateList)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "read")).Get("/api/v1/inspection-templates/{id}", h.APITemplateGet)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "update")).Post("/api/v1/inspection-templates", h.APITemplateCreate)
	r.With(middleware.RequirePermission(h.AuthSrv, "maintenance", "update")).Post("/api/v1/inspection-templates/{id}", h.APITemplateUpdate)
}

// --- HTML pages ---

// Index lists the tenant's inspections.
func (h *InspectionHandlers) Index(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	status := r.URL.Query().Get("status")

	list, total, err := h.service().ListInspections(r.Context(), inspection.InspectionFilter{
		TenantID: tenantID, Status: status, Limit: 100,
	})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load inspections", err.Error(), user)
		return
	}
	h.renderPage(w, r, "inspection_list.html", PageData{
		Title: "Inspections",
		User:  user,
		Extra: map[string]interface{}{
			"Inspections":   list,
			"Total":         total,
			"Status":        status,
			"VehicleLabels": h.vehicleLabels(r.Context(), tenantID),
		},
	})
}

// NewForm renders the start-inspection form.
func (h *InspectionHandlers) NewForm(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	templates, err := h.service().ListTemplates(r.Context(), tenantID, "", "", true)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load templates", err.Error(), user)
		return
	}
	h.renderPage(w, r, "inspection_start.html", PageData{
		Title: "Start Inspection",
		User:  user,
		Extra: map[string]interface{}{
			"Templates":     templates,
			"Vehicles":      h.vehicleOptions(r.Context(), tenantID),
			"Drivers":       h.driverOptions(r.Context(), tenantID),
			"VehicleID":     r.URL.Query().Get("vehicle_id"),
			"OdometerValue": r.URL.Query().Get("odometer_km"),
		},
	})
}

// Start opens a draft inspection from a template and redirects to its form.
func (h *InspectionHandlers) Start(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form", err.Error(), user)
		return
	}
	insp, err := h.service().StartInspection(r.Context(), tenantID, inspection.StartInput{
		TemplateID:  r.FormValue("template_id"),
		VehicleID:   r.FormValue("vehicle_id"),
		DriverID:    r.FormValue("driver_id"),
		TripID:      r.FormValue("trip_id"),
		OdometerKM:  parseOptFloat(r.FormValue("odometer_km")),
		EngineHours: parseOptFloat(r.FormValue("engine_hours")),
		GPSLat:      parseOptFloat(r.FormValue("gps_lat")),
		GPSLng:      parseOptFloat(r.FormValue("gps_lng")),
	})
	if err != nil {
		h.renderInspectionError(w, r, err, user)
		return
	}
	http.Redirect(w, r, "/inspections/"+url.PathEscape(insp.ID), http.StatusSeeOther)
}

// Show renders one inspection: item form, evidence and signature pads.
func (h *InspectionHandlers) Show(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	svc := h.service()
	insp, err := svc.GetInspection(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		h.renderInspectionError(w, r, err, user)
		return
	}
	tpl, err := svc.GetTemplate(r.Context(), tenantID, insp.TemplateID)
	if err != nil && !errors.Is(err, inspection.ErrNotFound) {
		h.renderError(w, http.StatusInternalServerError, "Failed to load template", err.Error(), user)
		return
	}
	h.renderPage(w, r, "inspection_view.html", PageData{
		Title: "Inspection",
		User:  user,
		Extra: map[string]interface{}{
			"Inspection":   insp,
			"Template":     tpl,
			"Items":        buildInspectionItemViews(insp, tpl),
			"VehicleLabel": h.vehicleLabel(r.Context(), tenantID, insp.VehicleID),
			"CanCapture":   h.can(user, "maintenance", "create"),
			"CanReview":    h.can(user, "maintenance", "update"),
		},
	})
}

// SaveDraft stores partial answers and stays on the form.
func (h *InspectionHandlers) SaveDraft(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form", err.Error(), user)
		return
	}
	if _, err := h.service().SaveDraft(r.Context(), tenantID, id, h.answersFromForm(r, id)); err != nil {
		h.flashInspectionError(w, r, err, id)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Draft saved"))
	http.Redirect(w, r, "/inspections/"+url.PathEscape(id), http.StatusSeeOther)
}

// Submit finalizes the run after enforcement and result computation.
func (h *InspectionHandlers) Submit(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form", err.Error(), user)
		return
	}
	if _, err := h.service().Submit(r.Context(), tenantID, id, h.answersFromForm(r, id)); err != nil {
		h.flashInspectionError(w, r, err, id)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Inspection submitted"))
	http.Redirect(w, r, "/inspections/"+url.PathEscape(id), http.StatusSeeOther)
}

// UploadMedia stores one photo/file against a draft inspection.
func (h *InspectionHandlers) UploadMedia(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	insp, err := h.service().GetInspection(r.Context(), tenantID, id)
	if err != nil {
		h.renderInspectionError(w, r, err, user)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxMultipartBodyBytes)
	if err := r.ParseMultipartForm(10 << 20); err != nil { //nolint:gosec // G120: request body capped by http.MaxBytesReader above
		h.renderError(w, http.StatusBadRequest, "Invalid upload", err.Error(), user)
		return
	}
	itemID := r.FormValue("item_id")
	if itemID != "" {
		known := false
		for _, it := range insp.Items {
			if it.ID == itemID {
				known = true
				break
			}
		}
		if !known {
			http.SetCookie(w, flashCookie("flash_error", "Unknown checklist item"))
			http.Redirect(w, r, "/inspections/"+url.PathEscape(id), http.StatusSeeOther)
			return
		}
	}
	fileURL := strings.TrimSpace(r.FormValue("file_url"))
	if file, header, err := r.FormFile("photo"); err == nil {
		defer func() { _ = file.Close() }()
		saved, saveErr := saveInspectionUpload(file, header, h.uploadRoot(), id)
		if saveErr != nil {
			h.renderError(w, http.StatusBadRequest, "Upload failed", saveErr.Error(), user)
			return
		}
		fileURL = saved
	}
	if fileURL == "" {
		http.SetCookie(w, flashCookie("flash_error", "Choose a file or provide a file URL"))
		http.Redirect(w, r, "/inspections/"+url.PathEscape(id), http.StatusSeeOther)
		return
	}
	if _, err := h.service().AddMedia(r.Context(), tenantID, id, inspection.MediaInput{
		ItemID:    itemID,
		FileURL:   fileURL,
		MediaType: r.FormValue("media_type"),
	}); err != nil {
		h.flashInspectionError(w, r, err, id)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Evidence attached"))
	http.Redirect(w, r, "/inspections/"+url.PathEscape(id), http.StatusSeeOther)
}

// ReviewQueue lists submitted inspections awaiting a decision.
func (h *InspectionHandlers) ReviewQueue(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	list, total, err := h.service().ListInspections(r.Context(), inspection.InspectionFilter{
		TenantID: tenantID, Status: "submitted", Limit: 100,
	})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load review queue", err.Error(), user)
		return
	}
	h.renderPage(w, r, "inspection_review.html", PageData{
		Title: "Inspection Review",
		User:  user,
		Extra: map[string]interface{}{
			"Inspections":   list,
			"Total":         total,
			"VehicleLabels": h.vehicleLabels(r.Context(), tenantID),
		},
	})
}

// Review approves or rejects a submitted inspection.
func (h *InspectionHandlers) Review(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form", err.Error(), user)
		return
	}
	reviewer := ""
	if user != nil {
		reviewer = user.UserID
	}
	if _, err := h.service().Review(r.Context(), tenantID, id, reviewer,
		r.FormValue("decision") == "approve", r.FormValue("review_notes")); err != nil {
		h.flashInspectionError(w, r, err, id)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Review recorded"))
	http.Redirect(w, r, "/inspections/"+url.PathEscape(id), http.StatusSeeOther)
}

// TemplateList shows every template version of the tenant.
func (h *InspectionHandlers) TemplateList(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	templates, err := h.service().ListTemplates(r.Context(), tenantID, "", "", false)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load templates", err.Error(), user)
		return
	}
	h.renderPage(w, r, "inspection_templates.html", PageData{
		Title: "Inspection Templates",
		User:  user,
		Extra: map[string]interface{}{"Templates": templates},
	})
}

// TemplateNew renders an empty template editor.
func (h *InspectionHandlers) TemplateNew(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "inspection_template_edit.html", PageData{
		Title: "New Inspection Template",
		User:  user,
		Extra: map[string]interface{}{"Template": nil, "Rows": templateEditorRows(nil, 8)},
	})
}

// TemplateCreate stores a template version from the editor.
func (h *InspectionHandlers) TemplateCreate(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form", err.Error(), user)
		return
	}
	createdBy := ""
	if user != nil {
		createdBy = user.UserID
	}
	tpl, err := h.service().CreateTemplate(r.Context(), tenantID, createdBy, templateInputFromForm(r))
	if err != nil {
		http.SetCookie(w, flashCookie("flash_error", err.Error()))
		http.Redirect(w, r, "/inspections/templates/new", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/inspections/templates/"+url.PathEscape(tpl.ID)+"/edit", http.StatusSeeOther)
}

// TemplateEdit renders the editor for one template.
func (h *InspectionHandlers) TemplateEdit(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	tpl, err := h.service().GetTemplate(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		h.renderInspectionError(w, r, err, user)
		return
	}
	h.renderPage(w, r, "inspection_template_edit.html", PageData{
		Title: "Edit Inspection Template",
		User:  user,
		Extra: map[string]interface{}{"Template": tpl, "Rows": templateEditorRows(tpl, 5)},
	})
}

// TemplateUpdate saves edits to an unused template.
func (h *InspectionHandlers) TemplateUpdate(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	user, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form", err.Error(), user)
		return
	}
	if _, err := h.service().UpdateTemplate(r.Context(), tenantID, id, templateInputFromForm(r)); err != nil {
		http.SetCookie(w, flashCookie("flash_error", err.Error()))
		http.Redirect(w, r, "/inspections/templates/"+url.PathEscape(id)+"/edit", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Template saved"))
	http.Redirect(w, r, "/inspections/templates", http.StatusSeeOther)
}

// --- JSON API ---

// APIList returns the tenant's inspection runs.
func (h *InspectionHandlers) APIList(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	list, total, err := h.service().ListInspections(r.Context(), inspection.InspectionFilter{
		TenantID:  tenantID,
		Status:    r.URL.Query().Get("status"),
		VehicleID: r.URL.Query().Get("vehicle_id"),
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	if list == nil {
		list = []inspection.Inspection{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"inspections": list, "total": total})
}

// APIStart opens a draft run.
func (h *InspectionHandlers) APIStart(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var body inspection.StartInput
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	insp, err := h.service().StartInspection(r.Context(), tenantID, body)
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, insp)
}

// APIGet returns one run; foreign ids are 404.
func (h *InspectionHandlers) APIGet(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	insp, err := h.service().GetInspection(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, insp)
}

// APIAddMedia records a media reference (already uploaded URL).
func (h *InspectionHandlers) APIAddMedia(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var body inspection.MediaInput
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	m, err := h.service().AddMedia(r.Context(), tenantID, chi.URLParam(r, "id"), body)
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

// APISubmit finalizes a draft.
func (h *InspectionHandlers) APISubmit(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var body inspection.AnswersInput
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	insp, err := h.service().Submit(r.Context(), tenantID, chi.URLParam(r, "id"), body)
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, insp)
}

// APIReview approves or rejects a submitted run.
func (h *InspectionHandlers) APIReview(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var body struct {
		Approve bool   `json:"approve"`
		Notes   string `json:"notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	reviewer := ""
	if user, _ := h.getUserFromContext(r); user != nil {
		reviewer = user.UserID
	}
	insp, err := h.service().Review(r.Context(), tenantID, chi.URLParam(r, "id"), reviewer, body.Approve, body.Notes)
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, insp)
}

// APITemplateList lists templates (all versions unless ?active=1).
func (h *InspectionHandlers) APITemplateList(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	activeOnly := r.URL.Query().Get("active") == "1"
	list, err := h.service().ListTemplates(r.Context(), tenantID,
		r.URL.Query().Get("asset_class"), r.URL.Query().Get("inspection_type"), activeOnly)
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	if list == nil {
		list = []inspection.Template{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"templates": list})
}

// APITemplateGet returns one template with items.
func (h *InspectionHandlers) APITemplateGet(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	tpl, err := h.service().GetTemplate(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tpl)
}

// APITemplateCreate stores a new template version.
func (h *InspectionHandlers) APITemplateCreate(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var body inspection.TemplateInput
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	createdBy := ""
	if user, _ := h.getUserFromContext(r); user != nil {
		createdBy = user.UserID
	}
	tpl, err := h.service().CreateTemplate(r.Context(), tenantID, createdBy, body)
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tpl)
}

// APITemplateUpdate edits an unused template.
func (h *InspectionHandlers) APITemplateUpdate(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var body inspection.TemplateInput
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	tpl, err := h.service().UpdateTemplate(r.Context(), tenantID, chi.URLParam(r, "id"), body)
	if err != nil {
		writeInspectionAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tpl)
}

func writeInspectionAPIError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, inspection.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, inspection.ErrValidation):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, inspection.ErrTemplateInUse):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, inspection.ErrInvalidState):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "inspection operation failed"})
	}
}

// --- shared view/parse helpers ---

type inspectionItemView struct {
	inspection.InspectionItem
	Mandatory     bool
	PhotoRequired bool
	HelpText      string
	Photos        []inspection.Media
}

// PassedValue renders the pass/fail verdict without pointer truthiness
// (a non-nil *bool false is still truthy inside {{if}}).
func (v inspectionItemView) PassedValue() string {
	if v.Passed == nil {
		if strings.EqualFold(v.Answer, "na") {
			return "na"
		}
		return ""
	}
	if *v.Passed {
		return "pass"
	}
	return "fail"
}

// YesNoValue is PassedValue in the yes/no vocabulary.
func (v inspectionItemView) YesNoValue() string {
	switch v.PassedValue() {
	case "pass":
		return "yes"
	case "fail":
		return "no"
	case "na":
		return "na"
	}
	return ""
}

func buildInspectionItemViews(insp *inspection.Inspection, tpl *inspection.Template) []inspectionItemView {
	meta := map[string]inspection.TemplateItem{}
	if tpl != nil {
		for _, ti := range tpl.Items {
			meta[ti.ID] = ti
		}
	}
	photos := map[string][]inspection.Media{}
	for _, m := range insp.Media {
		if m.MediaType == "photo" && m.InspectionItemID != nil {
			photos[*m.InspectionItemID] = append(photos[*m.InspectionItemID], m)
		}
	}
	out := make([]inspectionItemView, 0, len(insp.Items))
	for _, it := range insp.Items {
		v := inspectionItemView{InspectionItem: it, Photos: photos[it.ID]}
		if it.TemplateItemID != nil {
			if ti, ok := meta[*it.TemplateItemID]; ok {
				v.Mandatory = ti.Mandatory
				v.PhotoRequired = ti.PhotoRequired
				v.HelpText = ti.HelpText
			}
		}
		out = append(out, v)
	}
	return out
}

type templateEditorRow struct {
	Index         int
	Label         string
	ItemType      string
	Mandatory     bool
	PhotoRequired bool
	FailSeverity  string
	HelpText      string
}

func templateEditorRows(tpl *inspection.Template, extra int) []templateEditorRow {
	var rows []templateEditorRow
	if tpl != nil {
		for _, it := range tpl.Items {
			rows = append(rows, templateEditorRow{
				Index: len(rows) + 1, Label: it.Label, ItemType: it.ItemType,
				Mandatory: it.Mandatory, PhotoRequired: it.PhotoRequired,
				FailSeverity: it.FailSeverity, HelpText: it.HelpText,
			})
		}
	}
	for i := 0; i < extra; i++ {
		rows = append(rows, templateEditorRow{Index: len(rows) + 1, ItemType: "pass_fail", FailSeverity: "medium", Mandatory: true})
	}
	return rows
}

func templateInputFromForm(r *http.Request) inspection.TemplateInput {
	in := inspection.TemplateInput{
		Name:           r.FormValue("name"),
		AssetClass:     r.FormValue("asset_class"),
		InspectionType: r.FormValue("inspection_type"),
		Description:    r.FormValue("description"),
	}
	count, _ := strconv.Atoi(r.FormValue("item_count"))
	for i := 1; i <= count; i++ {
		suffix := "_" + strconv.Itoa(i)
		label := strings.TrimSpace(r.FormValue("item_label" + suffix))
		if label == "" {
			continue
		}
		in.Items = append(in.Items, inspection.TemplateItemInput{
			Label:         label,
			ItemType:      r.FormValue("item_type" + suffix),
			Mandatory:     r.FormValue("item_mandatory"+suffix) != "",
			PhotoRequired: r.FormValue("item_photo"+suffix) != "",
			FailSeverity:  r.FormValue("item_severity" + suffix),
			HelpText:      r.FormValue("item_help" + suffix),
		})
	}
	return in
}

// answersFromForm collects passed_/answer_/notes_ inputs by item id and
// resolves signature pads (data URLs are persisted to disk first).
func (h *InspectionHandlers) answersFromForm(r *http.Request, inspectionID string) inspection.AnswersInput {
	in := inspection.AnswersInput{
		OdometerKM:            parseOptFloat(r.FormValue("odometer_km")),
		EngineHours:           parseOptFloat(r.FormValue("engine_hours")),
		GPSLat:                parseOptFloat(r.FormValue("gps_lat")),
		GPSLng:                parseOptFloat(r.FormValue("gps_lng")),
		DriverSignatureURL:    h.resolveSignature(r, "driver", inspectionID),
		InspectorSignatureURL: h.resolveSignature(r, "inspector", inspectionID),
	}
	byID := map[string]*inspection.ItemInput{}
	var order []string
	get := func(id string) *inspection.ItemInput {
		if byID[id] == nil {
			byID[id] = &inspection.ItemInput{ItemID: id}
			order = append(order, id)
		}
		return byID[id]
	}
	for key := range r.PostForm {
		switch {
		case strings.HasPrefix(key, "passed_"):
			id := strings.TrimPrefix(key, "passed_")
			switch r.FormValue(key) {
			case "pass":
				get(id).Passed = boolPtr(true)
			case "fail":
				get(id).Passed = boolPtr(false)
			case "na":
				get(id).Answer = "na"
			}
		case strings.HasPrefix(key, "answer_"):
			get(strings.TrimPrefix(key, "answer_")).Answer = r.FormValue(key)
		case strings.HasPrefix(key, "notes_"):
			get(strings.TrimPrefix(key, "notes_")).Notes = r.FormValue(key)
		}
	}
	for _, id := range order {
		in.Answers = append(in.Answers, *byID[id])
	}
	return in
}

func (h *InspectionHandlers) resolveSignature(r *http.Request, prefix, inspectionID string) string {
	sigURL := strings.TrimSpace(r.FormValue(prefix + "_signature_url"))
	data := r.FormValue(prefix + "_signature_data")
	if strings.HasPrefix(data, "data:image/") {
		if saved, err := saveInspectionDataURL(data, h.uploadRoot(), inspectionID); err == nil {
			sigURL = saved
		}
	}
	return sigURL
}

func (h *InspectionHandlers) uploadRoot() string {
	if h.Config != nil && h.Config.UploadDir != "" {
		return h.Config.UploadDir
	}
	return "uploads"
}

func (h *InspectionHandlers) renderInspectionError(w http.ResponseWriter, r *http.Request, err error, user *auth.SessionData) {
	switch {
	case errors.Is(err, inspection.ErrNotFound):
		h.renderError(w, http.StatusNotFound, "Inspection not found", "The requested inspection does not exist for this organisation.", user)
	case errors.Is(err, inspection.ErrValidation):
		h.renderError(w, http.StatusBadRequest, "Invalid inspection", err.Error(), user)
	case errors.Is(err, inspection.ErrTemplateInUse), errors.Is(err, inspection.ErrInvalidState):
		h.renderError(w, http.StatusConflict, "Inspection conflict", err.Error(), user)
	default:
		h.renderError(w, http.StatusInternalServerError, "Inspection failed", err.Error(), user)
	}
}

func (h *InspectionHandlers) flashInspectionError(w http.ResponseWriter, r *http.Request, err error, id string) {
	http.SetCookie(w, flashCookie("flash_error", err.Error()))
	http.Redirect(w, r, "/inspections/"+url.PathEscape(id), http.StatusSeeOther)
}

func parseOptFloat(s string) *float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &f
}

func boolPtr(b bool) *bool { return &b }

// vehicleLabels maps vehicle id → display label (registration, else number).
func (h *InspectionHandlers) vehicleLabels(ctx context.Context, tenantID string) map[string]string {
	labels := map[string]string{}
	for _, o := range h.vehicleOptions(ctx, tenantID) {
		labels[o.ID] = o.Label
	}
	return labels
}

// vehicleLabel resolves a vehicle id to its display label via the domain service.
func (h *InspectionHandlers) vehicleLabel(ctx context.Context, tenantID, vehicleID string) string {
	opts, err := h.service().VehicleOptions(ctx, tenantID)
	if err == nil {
		for _, o := range opts {
			if o.ID == vehicleID {
				return o.Label
			}
		}
	}
	return vehicleID
}

func (h *InspectionHandlers) vehicleOptions(ctx context.Context, tenantID string) []inspection.Option {
	opts, _ := h.service().VehicleOptions(ctx, tenantID)
	return opts
}

func (h *InspectionHandlers) driverOptions(ctx context.Context, tenantID string) []inspection.Option {
	opts, _ := h.service().DriverOptions(ctx, tenantID)
	return opts
}

func (h *InspectionHandlers) can(user interface{}, resource, action string) bool {
	if h.AuthSrv == nil {
		return false
	}
	var uid string
	switch u := user.(type) {
	case *auth.SessionData:
		if u == nil {
			return false
		}
		uid = u.UserID
	case auth.SessionData:
		uid = u.UserID
	case string:
		uid = u
	default:
		return false
	}
	return h.AuthSrv.Can(uid, resource, action)
}

// saveInspectionUpload writes an uploaded photo/document under
// uploads/inspections/<id>/ and returns its public URL.
func saveInspectionUpload(file multipart.File, header *multipart.FileHeader, root, inspectionID string) (string, error) {
	buf := make([]byte, 512)
	n, err := io.ReadFull(file, buf)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return "", err
	}
	if n == 0 {
		return "", errors.New("empty upload")
	}
	ext := inspectionFileExt(http.DetectContentType(buf[:n]), header.Filename)
	segment := safeUploadSegment(inspectionID)
	uploadRoot, err := openUploadRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = uploadRoot.Close() }()
	dir := filepath.Join("inspections", segment)
	if err := uploadRoot.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	name := uuid.NewString() + ext
	target := filepath.Join(dir, name)
	dest, err := uploadRoot.Create(target)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(dest, io.MultiReader(bytes.NewReader(buf[:n]), file)); err != nil {
		_ = dest.Close()
		_ = uploadRoot.Remove(target)
		return "", err
	}
	if err := dest.Close(); err != nil {
		_ = uploadRoot.Remove(target)
		return "", err
	}
	return "/uploads/inspections/" + segment + "/" + name, nil
}

// saveInspectionDataURL persists a canvas signature (data:image/...) to disk.
func saveInspectionDataURL(dataURI, root, inspectionID string) (string, error) {
	parts := strings.SplitN(dataURI, ",", 2)
	if len(parts) != 2 {
		return "", errors.New("invalid data URL")
	}
	ext := ".png"
	if strings.Contains(parts[0], "image/jpeg") {
		ext = ".jpg"
	} else if strings.Contains(parts[0], "image/webp") {
		ext = ".webp"
	}
	raw, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(http.DetectContentType(raw), "image/") {
		return "", errors.New("signature must be an image")
	}
	segment := safeUploadSegment(inspectionID)
	uploadRoot, err := openUploadRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = uploadRoot.Close() }()
	dir := filepath.Join("inspections", segment)
	if err := uploadRoot.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	name := uuid.NewString() + ext
	target := filepath.Join(dir, name)
	out, err := uploadRoot.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := out.Write(raw); err != nil {
		_ = out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return "/uploads/inspections/" + segment + "/" + name, nil
}

func inspectionFileExt(detected, filename string) string {
	switch detected {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "application/pdf":
		return ".pdf"
	}
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".jpg", ".jpeg":
		return ".jpg"
	case ".png":
		return ".png"
	case ".webp":
		return ".webp"
	case ".pdf":
		return ".pdf"
	}
	return ".bin"
}

// safeUploadSegment keeps a database id from escaping the uploads tree.
func safeUploadSegment(id string) string {
	segment := filepath.Base(id)
	segment = strings.ReplaceAll(segment, "..", "")
	if segment == "" || segment == "." || segment == string(filepath.Separator) {
		return uuid.NewString()
	}
	return segment
}

// openUploadRoot resolves dir once and confines every later file operation to
// it via os.Root, so a hostile id or filename can never escape the uploads
// tree. The configured root is created when it does not exist yet.
func openUploadRoot(dir string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err == nil {
		return root, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	parent, perr := os.OpenRoot(filepath.Dir(dir))
	if perr != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	if merr := parent.MkdirAll(filepath.Base(dir), 0o750); merr != nil {
		return nil, merr
	}
	return parent.OpenRoot(filepath.Base(dir))
}
