package handlers

import (
	"html/template"
	"net/http"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/maintenance"

	"transport-app/internal/maintenance/domain"
	"transport-app/internal/shared"
)

// ListDTC lists DTC events (own org only).
func (h *MaintenanceHandlers) ListDTC(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	vehicleID := r.URL.Query().Get("vehicle_id")
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	events, err := h.repo.ListDtcEventsForTenant(r.Context(), vehicleID, tenantID, 50)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	h.renderPage(w, r, "maintenance_index.html", PageData{
		Title: "DTC Events",
		User:  user,
		Extra: map[string]interface{}{
			"DTCs":          events,
			"DueVehicles":   []map[string]interface{}{},
			"Schedules":     []domain.Schedule{},
			"WorkOrders":    []domain.WorkOrder{},
			"VehicleLabels": map[string]string{},
		},
	})
}

// ResolveDTC marks a DTC as resolved and evaluates resolution status.
func (h *MaintenanceHandlers) ResolveDTC(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	vehicleID := r.FormValue("vehicle_id")

	if err := h.repo.ResolveDtcEvent(r.Context(), string(shared.TenantIDFromContext(r.Context())), id); err != nil {
		if isDatastarRequest(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<span class="text-status-alert text-xs">` + template.HTMLEscapeString(err.Error()) + `</span>`))
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if vehicleID != "" && h.worker != nil {
		h.worker.EvaluateResolution(r.Context(), vehicleID)
	}

	if isDatastarRequest(r) {
		w.Header().Set("HX-Trigger", `{"showToast": {"tone":"success","msg":"DTC resolved"}}`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// Chip tokens, not raw palette: `bg-emerald-500/10` and friends are
		// frozen values that cannot respond to `.dark`. Safelisted in input.css.
		_, _ = w.Write([]byte(`<span class="inline-flex px-2 py-0.5 text-[11px] rounded-full bg-emerald-soft border border-emerald-line text-emerald-strong font-bold">Resolved</span>`))
		return
	}

	http.Redirect(w, r, "/maintenance", http.StatusSeeOther)
}

// OverrideBlock allows users with maintenance:update to lift a dispatch blocker with reason logging (Spec 04 §6, §12).
func (h *MaintenanceHandlers) OverrideBlock(w http.ResponseWriter, r *http.Request) {
	vehicleID := chi.URLParam(r, "id")
	reason := r.FormValue("reason")
	if reason == "" {
		http.Error(w, "override reason is required", http.StatusBadRequest)
		return
	}

	user, _ := h.getUserFromContext(r)
	actorID := "admin"
	if user != nil {
		actorID = user.UserID
	}

	if err := h.repo.OverrideMaintenance(r.Context(), string(shared.TenantIDFromContext(r.Context())), vehicleID, actorID, reason); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// Audit log (best-effort: the legacy code ignored the write error).
	_ = maintenance.WriteOverrideAudit(r.Context(), h.DB, actorID, vehicleID, reason)

	// safeRedirect provably returns only same-origin paths (covered by
	// redirect_test.go), so an attacker-supplied Referer cannot bounce the
	// user off-site. gosec's taint analysis cannot see through the helper.
	target := safeRedirect(r, r.Header.Get("Referer"), "/vehicles/"+vehicleID)
	http.Redirect(w, r, target, http.StatusSeeOther) //nolint:gosec // G710: safeRedirect returns only same-origin paths (see redirect_test.go)
}
