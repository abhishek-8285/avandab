package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/voiceescalation"
)

// VoiceEscalationHandlers serves the multilingual escalation ladder console.
// Reuses the alerts RBAC (read/create/update).
type VoiceEscalationHandlers struct {
	*App
	Svc *voiceescalation.Service
}

func NewVoiceEscalationHandlers(app *App) *VoiceEscalationHandlers {
	return &VoiceEscalationHandlers{App: app}
}

func (h *VoiceEscalationHandlers) svc() *voiceescalation.Service {
	if h.Svc == nil {
		h.Svc = voiceescalation.NewService(h.DB)
	}
	return h.Svc
}

// Routes mounts the ladder console and JSON twins.
func (h *VoiceEscalationHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "alerts", "read")
	create := middleware.ResourcePermission(h.AuthSrv, "alerts", "update")
	update := middleware.ResourcePermission(h.AuthSrv, "alerts", "update")

	r.With(read).Get("/", h.Page)
	r.With(read).Get("/api/levels", h.ListLevels)
	r.With(read).Get("/api/log", h.ListLogs)
	r.With(read).Get("/api/log/{id}", h.LogDetail)
	r.With(create).Post("/levels", h.UpsertLevel)
	r.With(update).Post("/api/evaluate/{alertID}", h.Evaluate)
	r.With(update).Post("/api/log/{id}/status", h.MarkStatus)
}

func escalationTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *VoiceEscalationHandlers) writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, voiceescalation.ErrNotFound):
		WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, voiceescalation.ErrTenantRequired):
		WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "tenant required"})
	case errors.Is(err, voiceescalation.ErrIllegalStatus):
		WriteJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, voiceescalation.ErrValidation), errors.Is(err, voiceescalation.ErrNoPhone):
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

// Page renders the ladder and the recent attempt log.
func (h *VoiceEscalationHandlers) Page(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	tenantID := escalationTenant(r)
	levels, err := h.svc().ListLevels(r.Context(), tenantID, strings.TrimSpace(r.URL.Query().Get("alert_type")))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	logs, err := h.svc().ListLogs(r.Context(), tenantID, strings.TrimSpace(r.URL.Query().Get("alert_id")), 50)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	h.renderPage(w, r, "voice_escalation.html", PageData{
		Title: "Voice Escalation Ladder",
		User:  user,
		Extra: map[string]interface{}{
			"Levels": levels,
			"Logs":   logs,
			"Flash":  r.URL.Query().Get("flash"),
			"Error":  r.URL.Query().Get("error"),
		},
	})
}

func (h *VoiceEscalationHandlers) ListLevels(w http.ResponseWriter, r *http.Request) {
	levels, err := h.svc().ListLevels(r.Context(), escalationTenant(r), strings.TrimSpace(r.URL.Query().Get("alert_type")))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"levels": levels, "total": len(levels)})
}

// UpsertLevel saves one rung; the ladder stays ordered by delay.
func (h *VoiceEscalationHandlers) UpsertLevel(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.writeErr(w, voiceescalation.ErrValidation)
		return
	}
	level, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("level")))
	after, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("after_seconds")))
	enabled := r.FormValue("enabled") == "1"
	lvl, err := h.svc().UpsertLevel(r.Context(), voiceescalation.LevelInput{
		TenantID:     escalationTenant(r),
		AlertType:    r.FormValue("alert_type"),
		Severity:     r.FormValue("severity"),
		Level:        level,
		AfterSeconds: after,
		Action:       r.FormValue("action"),
		TemplateID:   r.FormValue("template_id"),
		TargetRole:   r.FormValue("target_role"),
		Enabled:      &enabled,
	})
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, lvl)
}

// Evaluate advances the ladder for one alert by at most one rung.
func (h *VoiceEscalationHandlers) Evaluate(w http.ResponseWriter, r *http.Request) {
	log, err := h.svc().Evaluate(r.Context(), escalationTenant(r), chi.URLParam(r, "alertID"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	if log == nil {
		WriteJSON(w, http.StatusOK, map[string]any{"attempt": nil, "message": "no escalation step due"})
		return
	}
	WriteJSON(w, http.StatusOK, log)
}

func (h *VoiceEscalationHandlers) ListLogs(w http.ResponseWriter, r *http.Request) {
	logs, err := h.svc().ListLogs(r.Context(), escalationTenant(r), strings.TrimSpace(r.URL.Query().Get("alert_id")), 200)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"log": logs, "total": len(logs)})
}

// LogDetail is a tenant-scoped read by id: a foreign id answers 404.
func (h *VoiceEscalationHandlers) LogDetail(w http.ResponseWriter, r *http.Request) {
	log, err := h.svc().GetLog(r.Context(), escalationTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, log)
}

func (h *VoiceEscalationHandlers) MarkStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.writeErr(w, voiceescalation.ErrValidation)
		return
	}
	log, err := h.svc().MarkStatus(r.Context(), escalationTenant(r), chi.URLParam(r, "id"), r.FormValue("status"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, log)
}
