package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	alertpipeline "transport-app/internal/alerts/pipeline"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/tyre"
)

// tpmsService builds the TPMS service and adapts its alerts onto the existing
// alerts pipeline (dedupe/cooldown/escalation stay there).
func (h *TyreHandlers) tpmsService() *tyre.TPMSService {
	svc := tyre.NewTPMSService(tyre.NewSQLRepository(h.DB))
	if h.AlertsRepo == nil {
		return svc
	}
	engine := alertpipeline.NewEngine(h.AlertsRepo, nil, nil)
	return svc.WithAlerter(func(ctx context.Context, a tyre.TPMSAlert) error {
		return engine.Ingest(ctx, alertpipeline.IngestEvent{
			Source:     "telemetry",
			AlertType:  a.AlertType,
			Severity:   a.Severity,
			Title:      a.Title,
			Message:    a.Message,
			EntityType: a.EntityType,
			EntityID:   a.EntityID,
			TenantID:   a.TenantID,
			Metadata:   a.Metadata,
		})
	})
}

// APIListTPMSReadings is the latest-reading projection for the cockpit.
func (h *TyreHandlers) APIListTPMSReadings(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	readings, err := h.tpmsService().Latest(r.Context(), tenantID, r.URL.Query().Get("vehicle_id"))
	if err != nil {
		writeTPMSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"readings": readings, "total": len(readings)})
}

// APIIngestTPMSFrame decodes one documented sensor frame and ingests it.
func (h *TyreHandlers) APIIngestTPMSFrame(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "frame too large"})
		return
	}
	frame, err := (tyre.TPMSProvider{}).Decode(raw)
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	result, err := h.tpmsService().Ingest(r.Context(), tenantID, frame)
	if err != nil {
		writeTPMSError(w, err)
		return
	}
	status := http.StatusOK
	if result.Inserted {
		status = http.StatusCreated
	}
	WriteJSON(w, status, map[string]any{
		"reading": result.Reading, "inserted": result.Inserted, "alerts": result.Alerts,
	})
}

// APIGetTyreTPMS returns one tyre's reading history; a foreign tyre is 404.
func (h *TyreHandlers) APIGetTyreTPMS(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	readings, err := h.tpmsService().TyreLatest(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		writeTPMSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"readings": readings, "total": len(readings)})
}

// APIUpsertPressureSpec stores the tyre's pressure envelope.
func (h *TyreHandlers) APIUpsertPressureSpec(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var in tyre.PressureSpecInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
		return
	}
	spec, err := h.tpmsService().SetPressureSpec(r.Context(), tenantID, chi.URLParam(r, "id"), in)
	if err != nil {
		writeTPMSError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"spec": spec})
}

func writeTPMSError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, tyre.ErrTyreNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, tyre.ErrTPMSTenantRequired):
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, tyre.ErrTPMSInvalidFrame):
		WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	default:
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "tpms request failed"})
	}
}

// registerTPMSRoutes mounts the TPMS reading/ingest endpoints on the tyre API.
func (h *TyreHandlers) registerTPMSRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "read")).Get("/tpms", h.APIListTPMSReadings)
	r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "write")).Post("/tpms/frames", h.APIIngestTPMSFrame)
	r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "read")).Get("/{id}/tpms", h.APIGetTyreTPMS)
	r.With(middleware.RequirePermission(h.AuthSrv, "tyres", "write")).Post("/{id}/tpms/spec", h.APIUpsertPressureSpec)
}
