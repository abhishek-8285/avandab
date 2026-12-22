package api

// Control Tower AI-assisted decisioning endpoints. RBAC reuses the cockpit
// permissions: trips:read to see recommendations, trips:assign to apply an
// assignment or queue an AI proposal, alerts:update to ack/snooze an alert.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"transport-app/internal/auth"
	ctapp "transport-app/internal/controltower/application"
	"transport-app/internal/shared"
)

// WithRecommendations wires the decisioning service (nil = endpoints 503).
func (h *Handler) WithRecommendations(svc *ctapp.RecommendationService) *Handler {
	h.recommendations = svc
	return h
}

// GetRecommendations handles GET /api/v1/control-tower/recommendations.
func (h *Handler) GetRecommendations(w http.ResponseWriter, r *http.Request) {
	if h.recommendations == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recommendations unavailable")
		return
	}
	tenantID := shared.TenantIDFromContext(r.Context())
	if tenantID == "" {
		writeJSONError(w, http.StatusBadRequest, "tenant required")
		return
	}
	withAI := r.URL.Query().Get("ai") == "1" || r.URL.Query().Get("ai") == "true"
	recs, err := h.recommendations.List(r.Context(), tenantID, ctapp.ListOptions{WithAI: withAI})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recommendations": recs,
		"ai_enabled":      withAI && h.recommendations.AIEnabled(),
		"count":           len(recs),
	})
}

// GetRecommendationFeedback handles GET /api/v1/control-tower/recommendations/feedback.
func (h *Handler) GetRecommendationFeedback(w http.ResponseWriter, r *http.Request) {
	if h.recommendations == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recommendations unavailable")
		return
	}
	tenantID := shared.TenantIDFromContext(r.Context())
	if tenantID == "" {
		writeJSONError(w, http.StatusBadRequest, "tenant required")
		return
	}
	rows, err := h.recommendations.Feedback(r.Context(), tenantID, 50)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"feedback": rows})
}

// ApplyRecommendation handles POST /api/v1/control-tower/recommendations/apply.
func (h *Handler) ApplyRecommendation(w http.ResponseWriter, r *http.Request) {
	if h.recommendations == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recommendations unavailable")
		return
	}
	userID, userName, ok := h.decisionIdentity(w, r)
	if !ok {
		return
	}
	var req ctapp.ApplyRecommendationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	resource, action := ctapp.ActionPermission(req.Action)
	if !h.can(r, userID, resource, action) {
		writeJSONError(w, http.StatusForbidden, "insufficient permissions")
		return
	}
	res, err := h.recommendations.Apply(r.Context(), shared.TenantIDFromContext(r.Context()), userID, userName, req)
	if err != nil {
		writeRecommendationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

// DismissRecommendation handles POST /api/v1/control-tower/recommendations/dismiss.
func (h *Handler) DismissRecommendation(w http.ResponseWriter, r *http.Request) {
	if h.recommendations == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recommendations unavailable")
		return
	}
	userID, userName, ok := h.decisionIdentity(w, r)
	if !ok {
		return
	}
	var req ctapp.DismissRecommendationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := h.recommendations.Dismiss(r.Context(), shared.TenantIDFromContext(r.Context()), userID, userName, req); err != nil {
		writeRecommendationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": ctapp.FeedbackDismissed})
}

// QueueAIProposal handles POST /api/v1/control-tower/recommendations/ai-proposal.
func (h *Handler) QueueAIProposal(w http.ResponseWriter, r *http.Request) {
	if h.recommendations == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recommendations unavailable")
		return
	}
	userID, userName, ok := h.decisionIdentity(w, r)
	if !ok {
		return
	}
	if !h.can(r, userID, "trips", "assign") {
		writeJSONError(w, http.StatusForbidden, "insufficient permissions")
		return
	}
	var req ctapp.AIProposalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	res, err := h.recommendations.QueueAIProposal(r.Context(), shared.TenantIDFromContext(r.Context()), userID, userName, req)
	if err != nil {
		writeRecommendationError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": res})
}

// decisionIdentity resolves the acting user; API requests are always
// authenticated by RequireAPIAuth, so a missing session is a 401.
func (h *Handler) decisionIdentity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	session, ok := r.Context().Value(auth.ContextUser).(*auth.SessionData)
	if !ok || session == nil {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return "", "", false
	}
	name := session.Name
	if name == "" {
		name = session.UserID
	}
	return session.UserID, name, true
}

func (h *Handler) can(r *http.Request, userID, resource, action string) bool {
	if h.authSrv == nil || resource == "" {
		return false
	}
	return h.authSrv.Can(userID, resource, action)
}

func writeRecommendationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ctapp.ErrRecommendationNotFound):
		writeJSONError(w, http.StatusNotFound, "recommendation target not found")
	case errors.Is(err, ctapp.ErrRecommendationAction):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ctapp.ErrRecommendationAI):
		writeJSONError(w, http.StatusServiceUnavailable, "AI assist unavailable")
	case errors.Is(err, context.Canceled):
		writeJSONError(w, http.StatusRequestTimeout, "request cancelled")
	default:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
