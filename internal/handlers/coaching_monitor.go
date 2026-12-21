package handlers

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/coaching"
	"transport-app/internal/middleware"
)

// Post-coaching monitoring console (00201): the assignment outcome window,
// measured pre/post risk-event delta and its evaluation. Reuses drivers RBAC.

// monitorRoutes mounts the HTML console at /coaching/monitoring.
func (h *CoachingHandlers) monitorRoutes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "read")).Get("/monitoring", h.Monitoring)
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "update")).Post("/monitoring/{id}/evaluate", h.WebEvaluateMonitorWindow)
}

// registerMonitorAPIRoutes mounts the JSON API under /api/v1/coaching.
func (h *CoachingHandlers) registerMonitorAPIRoutes(r chi.Router) {
	r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "read")).Get("/monitor-windows", h.APIListMonitorWindows)
	r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "read")).Get("/monitor-windows/{id}", h.APIGetMonitorWindow)
	r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "update")).Post("/monitor-windows/{id}/evaluate", h.APIEvaluateMonitorWindow)
}

// GET /coaching/monitoring
func (h *CoachingHandlers) Monitoring(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	svc := h.service()
	windows, total, err := svc.ListMonitorWindows(r.Context(), tenant, coaching.MonitorFilter{
		Outcome: r.URL.Query().Get("outcome"), Limit: 100,
	})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Monitoring Error", err.Error(), session)
		return
	}
	h.renderPage(w, r, "coaching_monitoring.html", PageData{
		Title: "Coaching Monitoring",
		User:  session,
		Extra: map[string]interface{}{
			"Windows":    windows,
			"Total":      total,
			"Outcome":    r.URL.Query().Get("outcome"),
			"Outcomes":   coaching.MonitorOutcomes(),
			"WindowDays": svc.MonitorWindowDays(),
		},
	})
}

// POST /coaching/monitoring/{id}/evaluate
func (h *CoachingHandlers) WebEvaluateMonitorWindow(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	if _, err := h.service().EvaluateMonitorWindow(r.Context(), tenant, chi.URLParam(r, "id")); err != nil {
		h.renderError(w, http.StatusBadRequest, "Evaluation Failed", err.Error(), session)
		return
	}
	http.Redirect(w, r, "/coaching/monitoring", http.StatusSeeOther)
}

// GET /api/v1/coaching/monitor-windows
func (h *CoachingHandlers) APIListMonitorWindows(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	windows, total, err := h.service().ListMonitorWindows(r.Context(), tenant, coaching.MonitorFilter{
		DriverID: q.Get("driver_id"), ModuleID: q.Get("module_id"),
		Outcome: q.Get("outcome"), AssignmentID: q.Get("assignment_id"),
		Limit: limit, Offset: offset,
	})
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"windows": windows, "total": total})
}

// GET /api/v1/coaching/monitor-windows/{id}
func (h *CoachingHandlers) APIGetMonitorWindow(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	window, err := h.service().GetMonitorWindow(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, window)
}

// POST /api/v1/coaching/monitor-windows/{id}/evaluate
func (h *CoachingHandlers) APIEvaluateMonitorWindow(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	window, err := h.service().EvaluateMonitorWindow(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, window)
}
