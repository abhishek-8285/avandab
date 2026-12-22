package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	alertpipeline "transport-app/internal/alerts/pipeline"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/videotelematics"
)

// videoMismatchAlerter feeds driver mismatches into the canonical alerts
// pipeline (dedupe/cooldown stay the pipeline's job).
type videoMismatchAlerter struct {
	engine *alertpipeline.Engine
}

func (a *videoMismatchAlerter) RaiseDriverMismatch(ctx context.Context, m videotelematics.DriverMismatch) error {
	if a == nil || a.engine == nil {
		return nil
	}
	return a.engine.Ingest(ctx, alertpipeline.IngestEvent{
		Source:     "video",
		AlertType:  "driver_mismatch",
		Severity:   "warning",
		Title:      "Dashcam driver mismatch",
		Message:    fmt.Sprintf("Event %s on vehicle %s: %s", m.EventID, m.VehicleID, m.Reason),
		EntityType: "video_safety_event",
		EntityID:   m.EventID,
		TenantID:   m.TenantID,
		Metadata: map[string]interface{}{
			"event_id":       m.EventID,
			"vehicle_id":     m.VehicleID,
			"driver_id":      m.DriverID,
			"trip_driver_id": m.TripDriverID,
			"reason":         m.Reason,
		},
	})
}

func (h *VideoTelematicsHandlers) mismatchAlerter() videotelematics.MismatchAlerter {
	if h.DB == nil {
		return nil
	}
	repo := h.AlertsRepo
	if repo == nil {
		repo = alertsqlite.NewAlertRepository(h.DB)
	}
	return &videoMismatchAlerter{engine: alertpipeline.NewEngine(repo, nil, nil)}
}

func videoTenantID(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

// APIListEvidence returns the tenant's evidence archive.
func (h *VideoTelematicsHandlers) APIListEvidence(w http.ResponseWriter, r *http.Request) {
	filter := videotelematics.EvidenceFilter{
		EventID: strings.TrimSpace(r.URL.Query().Get("event_id")),
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("legal_hold")); raw != "" {
		if hold, err := strconv.ParseBool(raw); err == nil {
			filter.LegalHold = &hold
		}
	}
	filter.Limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	filter.Offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))

	evidence, total, err := h.service().ListEvidence(r.Context(), videoTenantID(r), filter)
	if err != nil {
		writeVideoError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeVideoJSON(w, http.StatusOK, map[string]interface{}{"evidence": evidence, "total": total})
}

// APIGetEvidence returns one evidence record with its verified custody chain.
// A cross-tenant id answers 404 exactly like a missing one.
func (h *VideoTelematicsHandlers) APIGetEvidence(w http.ResponseWriter, r *http.Request) {
	bundle, err := h.service().GetEvidence(r.Context(), videoTenantID(r), chi.URLParam(r, "id"))
	if err != nil {
		writeVideoError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if bundle == nil {
		writeVideoError(w, http.StatusNotFound, "evidence not found")
		return
	}
	writeVideoJSON(w, http.StatusOK, bundle)
}

// APIArchiveEvidence snapshots an event's media references on demand.
func (h *VideoTelematicsHandlers) APIArchiveEvidence(w http.ResponseWriter, r *http.Request) {
	eventID := chi.URLParam(r, "id")
	user, _ := h.getUserFromContext(r)
	createdBy := ""
	if user != nil {
		createdBy = user.UserID
	}
	ev, err := h.service().ArchiveEvidence(r.Context(), videoTenantID(r), eventID, createdBy)
	if err != nil {
		if errors.Is(err, videotelematics.ErrSafetyEventNotFound) {
			writeVideoError(w, http.StatusNotFound, "safety event not found")
			return
		}
		writeVideoError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeVideoJSON(w, http.StatusCreated, ev)
}

// APIHoldEvidence places or releases a legal hold (blocks the retention purge).
func (h *VideoTelematicsHandlers) APIHoldEvidence(w http.ResponseWriter, r *http.Request) {
	var in videotelematics.LegalHoldInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeVideoError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if user, _ := h.getUserFromContext(r); user != nil && in.Actor == "" {
		in.Actor = user.UserID
	}
	ev, err := h.service().SetEvidenceLegalHold(r.Context(), videoTenantID(r), chi.URLParam(r, "id"), in)
	if err != nil {
		switch {
		case errors.Is(err, videotelematics.ErrEvidenceNotFound):
			writeVideoError(w, http.StatusNotFound, "evidence not found")
		case errors.Is(err, videotelematics.ErrLegalHoldReason):
			writeVideoError(w, http.StatusBadRequest, err.Error())
		default:
			writeVideoError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeVideoJSON(w, http.StatusOK, ev)
}

// APIExportEvidence streams the signed manifest/zip and logs the export.
func (h *VideoTelematicsHandlers) APIExportEvidence(w http.ResponseWriter, r *http.Request) {
	h.exportEvidence(w, r)
}

// WebExportEvidence is the dashboard download action.
func (h *VideoTelematicsHandlers) WebExportEvidence(w http.ResponseWriter, r *http.Request) {
	h.exportEvidence(w, r)
}

func (h *VideoTelematicsHandlers) exportEvidence(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	exportedBy := ""
	if user != nil {
		exportedBy = user.UserID
	}
	data, filename, err := h.service().ExportEvidence(r.Context(), videoTenantID(r), videotelematics.EvidenceExportInput{
		EvidenceIDs: []string{chi.URLParam(r, "id")},
		ExportedBy:  exportedBy,
	})
	if err != nil {
		if errors.Is(err, videotelematics.ErrEvidenceNotFound) {
			writeVideoError(w, http.StatusNotFound, "evidence not found")
			return
		}
		writeVideoError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data) //nolint:gosec // G705: zip served as application/zip with nosniff, never HTML
}

// APIGetFaceMatch returns the non-biometric driver/trip assessment.
func (h *VideoTelematicsHandlers) APIGetFaceMatch(w http.ResponseWriter, r *http.Request) {
	a, err := h.service().GetFaceMatchAssessment(r.Context(), videoTenantID(r), chi.URLParam(r, "id"))
	if err != nil {
		writeVideoError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if a == nil {
		writeVideoError(w, http.StatusNotFound, "face-match assessment not found")
		return
	}
	writeVideoJSON(w, http.StatusOK, a)
}

// WebHoldEvidence is the dashboard hold/release form action.
func (h *VideoTelematicsHandlers) WebHoldEvidence(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid form submission", err.Error(), nil)
		return
	}
	raw := strings.TrimSpace(r.FormValue("hold"))
	hold := raw == "1" || strings.EqualFold(raw, "true") || strings.EqualFold(raw, "on")
	in := videotelematics.LegalHoldInput{
		Hold:   hold,
		Reason: strings.TrimSpace(r.FormValue("reason")),
	}
	if user, _ := h.getUserFromContext(r); user != nil {
		in.Actor = user.UserID
	}
	if _, err := h.service().SetEvidenceLegalHold(r.Context(), videoTenantID(r), chi.URLParam(r, "id"), in); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, videotelematics.ErrLegalHoldReason) {
			status = http.StatusBadRequest
		}
		h.renderError(w, status, "Legal hold failed", err.Error(), nil)
		return
	}
	http.Redirect(w, r, "/video", http.StatusSeeOther)
}

// service builds the video telematics service used by the video handlers.
func (h *VideoTelematicsHandlers) service() *videotelematics.Service {
	mediaServerURL := ""
	if h.Config != nil {
		mediaServerURL = h.Config.Video.MediaServerURL
	}
	return videotelematics.NewService(videotelematics.NewSQLRepository(h.DB), mediaServerURL, h.mismatchAlerter())
}

// registerEvidenceAPIRoutes mounts the evidence archive JSON endpoints.
func (h *VideoTelematicsHandlers) registerEvidenceAPIRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "write")).Post("/events/{id}/evidence", h.APIArchiveEvidence)
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "read")).Get("/events/{id}/face-match", h.APIGetFaceMatch)
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "read")).Get("/evidence", h.APIListEvidence)
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "read")).Get("/evidence/{id}", h.APIGetEvidence)
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "write")).Post("/evidence/{id}/hold", h.APIHoldEvidence)
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "read")).Get("/evidence/{id}/export", h.APIExportEvidence)
}

// registerEvidenceWebRoutes mounts the evidence page actions.
func (h *VideoTelematicsHandlers) registerEvidenceWebRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "read")).Get("/evidence/{id}/export", h.WebExportEvidence)
	r.With(middleware.RequirePermission(h.AuthSrv, "video", "write")).Post("/evidence/{id}/hold", h.WebHoldEvidence)
}

// dashboardEvidence loads the evidence strip for the video dashboard; a query
// failure degrades to an empty strip rather than failing the whole page.
func (h *VideoTelematicsHandlers) dashboardEvidence(ctx context.Context, tenantID string) []videotelematics.VideoEvidence {
	evidence, _, err := h.service().ListEvidence(ctx, tenantID, videotelematics.EvidenceFilter{Limit: 25})
	if err != nil {
		return nil
	}
	return evidence
}
