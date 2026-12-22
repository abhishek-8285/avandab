package handlers

import (
	"context"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/maintenance/domain"
	"transport-app/internal/shared"
)

// Heuristic predictive-maintenance risk UI + JSON API (00244).
// Reuses the existing maintenance RBAC resource; tenant always comes from
// the request context, never from the URL or body.

// ListRiskScores returns the tenant's scores for the maintenance dashboard.
// Best-effort like the other index panels: a query failure renders no rows.
func (h *MaintenanceHandlers) riskScoresFor(ctx context.Context) []domain.RiskScore {
	scores, err := h.repo.ListRiskScores(ctx, string(shared.TenantIDFromContext(ctx)), "", 100)
	if err != nil {
		return nil
	}
	return scores
}

// RefreshRiskScore recomputes one vehicle from the web UI and redirects back.
func (h *MaintenanceHandlers) RefreshRiskScore(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if h.risk == nil {
		http.Error(w, "risk recomputer unavailable", http.StatusServiceUnavailable)
		return
	}
	if _, err := h.risk.RecomputeVehicle(r.Context(), tenantID, chi.URLParam(r, "vehicle_id")); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/maintenance", http.StatusSeeOther)
}

// APIListRiskScores returns ?band= filtered scores, worst first.
func (h *MaintenanceHandlers) APIListRiskScores(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	limit := 100
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 500 {
		limit = l
	}
	scores, err := h.repo.ListRiskScores(r.Context(), tenantID, r.URL.Query().Get("band"), limit)
	if err != nil {
		writeWOError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if scores == nil {
		scores = []domain.RiskScore{}
	}
	writeWOJSON(w, http.StatusOK, map[string]interface{}{"risk_scores": scores})
}

// APIGetRiskScore returns one vehicle's score; foreign/absent ids are 404.
func (h *MaintenanceHandlers) APIGetRiskScore(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	score, err := h.repo.GetRiskScore(r.Context(), tenantID, chi.URLParam(r, "vehicle_id"))
	if err != nil {
		writeWOError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if score == nil {
		writeWOError(w, http.StatusNotFound, "risk score not found")
		return
	}
	writeWOJSON(w, http.StatusOK, score)
}

// APIRefreshRiskScore recomputes on demand (maintenance:update). A vehicle
// outside the caller's tenant is indistinguishable from a missing one: 404.
func (h *MaintenanceHandlers) APIRefreshRiskScore(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if h.risk == nil {
		writeWOError(w, http.StatusServiceUnavailable, "risk recomputer unavailable")
		return
	}
	score, err := h.risk.RecomputeVehicle(r.Context(), tenantID, chi.URLParam(r, "vehicle_id"))
	if err != nil {
		writeWOError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if score == nil {
		writeWOError(w, http.StatusNotFound, "vehicle not found")
		return
	}
	writeWOJSON(w, http.StatusOK, score)
}
