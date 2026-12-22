package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	ctapp "transport-app/internal/controltower/application"
	ctdomain "transport-app/internal/controltower/domain"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// WithRecommendations wires AI-assisted decisioning into the cockpit.
func (h *ControlTowerHandlers) WithRecommendations(svc *ctapp.RecommendationService) *ControlTowerHandlers {
	h.recommendations = svc
	return h
}

// WebApplyRecommendation applies an action button from the cockpit.
func (h *ControlTowerHandlers) WebApplyRecommendation(w http.ResponseWriter, r *http.Request) {
	user, ok := h.getUserFromContext(r)
	if !ok || user == nil {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if h.recommendations == nil {
		h.renderError(w, http.StatusServiceUnavailable, "Recommendations unavailable", "", user)
		return
	}
	action := r.FormValue("action")
	resource, permission := ctapp.ActionPermission(action)
	if resource == "" {
		h.renderError(w, http.StatusBadRequest, "Unknown recommendation action", action, user)
		return
	}
	if h.AuthSrv == nil || !h.AuthSrv.Can(user.UserID, resource, permission) {
		h.renderError(w, http.StatusForbidden, "Forbidden", "missing "+resource+":"+permission, user)
		return
	}
	snooze, _ := strconv.Atoi(r.FormValue("snooze_minutes"))
	_, err := h.recommendations.Apply(r.Context(), shared.TenantIDFromContext(r.Context()), user.UserID, user.Name,
		ctapp.ApplyRecommendationRequest{
			RecommendationID: r.FormValue("recommendation_id"),
			Kind:             r.FormValue("kind"),
			Action:           action,
			TripID:           r.FormValue("trip_id"),
			DriverID:         r.FormValue("driver_id"),
			VehicleID:        r.FormValue("vehicle_id"),
			AlertID:          r.FormValue("alert_id"),
			SnoozeMinutes:    snooze,
		})
	if err != nil {
		h.renderRecommendationError(w, user, err)
		return
	}
	http.Redirect(w, r, "/control-tower", http.StatusSeeOther)
}

// WebDismissRecommendation records a dismissal and reloads the cockpit.
func (h *ControlTowerHandlers) WebDismissRecommendation(w http.ResponseWriter, r *http.Request) {
	user, ok := h.getUserFromContext(r)
	if !ok || user == nil {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if h.recommendations == nil {
		h.renderError(w, http.StatusServiceUnavailable, "Recommendations unavailable", "", user)
		return
	}
	err := h.recommendations.Dismiss(r.Context(), shared.TenantIDFromContext(r.Context()), user.UserID, user.Name,
		ctapp.DismissRecommendationRequest{
			RecommendationID: r.FormValue("recommendation_id"),
			Kind:             r.FormValue("kind"),
			EntityType:       r.FormValue("entity_type"),
			EntityID:         r.FormValue("entity_id"),
			Reason:           r.FormValue("reason"),
		})
	if err != nil {
		h.renderRecommendationError(w, user, err)
		return
	}
	http.Redirect(w, r, "/control-tower", http.StatusSeeOther)
}

// WebQueueAIProposal queues an AI-proposed action in the approval gate.
func (h *ControlTowerHandlers) WebQueueAIProposal(w http.ResponseWriter, r *http.Request) {
	user, ok := h.getUserFromContext(r)
	if !ok || user == nil {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if h.recommendations == nil {
		h.renderError(w, http.StatusServiceUnavailable, "Recommendations unavailable", "", user)
		return
	}
	if h.AuthSrv == nil || !h.AuthSrv.Can(user.UserID, "trips", "assign") {
		h.renderError(w, http.StatusForbidden, "Forbidden", "missing trips:assign", user)
		return
	}
	args := map[string]string{}
	for _, k := range []string{"trip_id", "driver_id", "vehicle_id"} {
		if v := r.FormValue(k); v != "" {
			args[k] = v
		}
	}
	_, err := h.recommendations.QueueAIProposal(r.Context(), shared.TenantIDFromContext(r.Context()), user.UserID, user.Name,
		ctapp.AIProposalRequest{
			RecommendationID: r.FormValue("recommendation_id"),
			Kind:             r.FormValue("kind"),
			Tool:             r.FormValue("tool"),
			Args:             args,
			Summary:          r.FormValue("summary"),
			Rationale:        r.FormValue("rationale"),
		})
	if err != nil {
		h.renderRecommendationError(w, user, err)
		return
	}
	http.Redirect(w, r, "/control-tower", http.StatusSeeOther)
}
func (h *ControlTowerHandlers) renderRecommendationError(w http.ResponseWriter, user *auth.SessionData, err error) {
	switch {
	case errors.Is(err, ctapp.ErrRecommendationNotFound):
		h.renderError(w, http.StatusNotFound, "Recommendation target not found", err.Error(), user)
	case errors.Is(err, ctapp.ErrRecommendationAI):
		h.renderError(w, http.StatusServiceUnavailable, "AI assist unavailable", err.Error(), user)
	case errors.Is(err, ctapp.ErrRecommendationAction):
		h.renderError(w, http.StatusBadRequest, "Action not allowed", err.Error(), user)
	default:
		h.renderError(w, http.StatusInternalServerError, "Recommendation action failed", err.Error(), user)
	}
}

// NewControlTowerHandlers constructs a new ControlTowerHandlers.
func NewControlTowerHandlers(app *App, ctSvc *ctapp.Service) *ControlTowerHandlers {
	return &ControlTowerHandlers{
		App:     app,
		service: ctSvc,
	}
}

// Routes registers web UI routes for the control tower under /control-tower.
func (h *ControlTowerHandlers) Routes(r chi.Router) {
	read := middleware.RequirePermission(h.AuthSrv, "trips", "read")
	r.With(read).Get("/", h.WebControlTowerPage)
	r.With(read).Post("/recommendations/apply", h.WebApplyRecommendation)
	r.With(read).Post("/recommendations/dismiss", h.WebDismissRecommendation)
	r.With(read).Post("/recommendations/ai-proposal", h.WebQueueAIProposal)
}

// WebControlTowerPage renders the operations cockpit / control tower dashboard.
func (h *ControlTowerHandlers) WebControlTowerPage(w http.ResponseWriter, r *http.Request) {
	tenantID := shared.TenantIDFromContext(r.Context())
	user, _ := h.getUserFromContext(r)
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	withAI := r.URL.Query().Get("ai") == "1"

	var trips []ctdomain.ControlTowerTrip
	if h.service != nil {
		res, err := h.service.GetTrips(r.Context(), tenantID, statusFilter)
		if err != nil {
			h.renderError(w, http.StatusInternalServerError, "Failed to load control tower data", err.Error(), user)
			return
		}
		trips = res
	}

	var recommendations []ctapp.Recommendation
	recErr := ""
	if h.recommendations != nil {
		recs, err := h.recommendations.List(r.Context(), tenantID, ctapp.ListOptions{WithAI: withAI, Limit: 12})
		if err != nil {
			recErr = err.Error()
		} else {
			recommendations = recs
		}
	}

	var activeCount, delayedCount, sosCount, staleCount int
	for _, t := range trips {
		st := strings.ToUpper(t.Status)
		if st == "STARTED" || st == "IN_TRANSIT" || st == "ASSIGNED" || st == "SCHEDULED" {
			activeCount++
		}
		if t.Safety.HasActiveSOS {
			sosCount++
		}
		if t.SyncState.IsStale {
			staleCount++
		}
		if t.Safety.IsDeviated || t.Safety.ActiveAlertsCount > 0 {
			delayedCount++
		}
	}

	data := PageData{
		Title: "Control Tower",
		User:  user,
		Extra: map[string]interface{}{
			"Trips":               trips,
			"ActiveCount":         activeCount,
			"DelayedCount":        delayedCount,
			"SOSCount":            sosCount,
			"StaleCount":          staleCount,
			"StatusFilter":        statusFilter,
			"Recommendations":     recommendations,
			"AIEnabled":           withAI && h.recommendations.AIEnabled(),
			"AIConfigured":        h.recommendations != nil && h.recommendations.AIEnabled(),
			"RecommendationError": recErr,
		},
	}
	h.renderPage(w, r, "control_tower.html", data)
}
