package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/incabvoice"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// VoiceAlertHandlers serves the in-cab voice template/queue console and the
// device drain API. Reuses the existing alerts RBAC.
type VoiceAlertHandlers struct {
	*App
	Svc *incabvoice.Service
}

func NewVoiceAlertHandlers(app *App) *VoiceAlertHandlers {
	return &VoiceAlertHandlers{App: app}
}

func (h *VoiceAlertHandlers) svc() *incabvoice.Service {
	if h.Svc == nil {
		h.Svc = incabvoice.NewService(h.DB)
	}
	return h.Svc
}

func (h *VoiceAlertHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "alerts", "read")
	create := middleware.ResourcePermission(h.AuthSrv, "alerts", "update")
	update := middleware.ResourcePermission(h.AuthSrv, "alerts", "update")

	r.With(read).Get("/", h.Page)
	r.With(read).Get("/api/templates", h.ListTemplates)
	r.With(read).Get("/api/queue", h.ListQueue)
	r.With(read).Get("/queue/{id}", h.QueueDetail)
	r.With(create).Post("/templates", h.UpsertTemplate)
	r.With(create).Post("/queue", h.Enqueue)
	r.With(update).Post("/queue/{id}/ack", h.Ack)
}

// RegisterAPIRoutes mounts the in-cab device endpoints behind bearer auth.
func (h *VoiceAlertHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Get("/device/next", h.DeviceNext)
	r.Post("/device/{id}/ack", h.DeviceAck)
}

func voiceTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *VoiceAlertHandlers) writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, incabvoice.ErrNotFound), errors.Is(err, incabvoice.ErrTemplateNotFound):
		WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, incabvoice.ErrTenantRequired):
		WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "tenant required"})
	case errors.Is(err, incabvoice.ErrIllegalAck):
		WriteJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, incabvoice.ErrValidation):
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func (h *VoiceAlertHandlers) redirectFlash(w http.ResponseWriter, r *http.Request, flash, errMsg string) {
	target := "/voice-alerts"
	q := []string{}
	if flash != "" {
		q = append(q, "flash="+url.QueryEscape(flash))
	}
	if errMsg != "" {
		q = append(q, "error="+url.QueryEscape(errMsg))
	}
	if len(q) > 0 {
		target += "?" + strings.Join(q, "&")
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (h *VoiceAlertHandlers) Page(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	tenantID := voiceTenant(r)
	templates, err := h.svc().ListTemplates(r.Context(), tenantID, 100)
	if err != nil {
		http.Error(w, "failed to load voice templates", http.StatusInternalServerError)
		return
	}
	queue, err := h.svc().ListQueue(r.Context(), tenantID, strings.TrimSpace(r.URL.Query().Get("vehicle_id")), "", 50)
	if err != nil {
		http.Error(w, "failed to load voice queue", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "voice_alerts.html", PageData{
		Title: "In-Cab Voice Alerts",
		User:  user,
		Extra: map[string]interface{}{
			"Templates": templates,
			"Queue":     queue,
			"Flash":     r.URL.Query().Get("flash"),
			"Error":     r.URL.Query().Get("error"),
		},
	})
}

func (h *VoiceAlertHandlers) ListTemplates(w http.ResponseWriter, r *http.Request) {
	templates, err := h.svc().ListTemplates(r.Context(), voiceTenant(r), 100)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"templates": templates, "total": len(templates)})
}

func (h *VoiceAlertHandlers) ListQueue(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc().ListQueue(r.Context(), voiceTenant(r),
		strings.TrimSpace(r.URL.Query().Get("vehicle_id")), strings.TrimSpace(r.URL.Query().Get("status")), 100)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"queue": items, "total": len(items)})
}

// QueueDetail is a tenant-scoped read-by-id: a foreign id answers 404.
func (h *VoiceAlertHandlers) QueueDetail(w http.ResponseWriter, r *http.Request) {
	item, err := h.svc().GetQueueItem(r.Context(), voiceTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, item)
}

func (h *VoiceAlertHandlers) UpsertTemplate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	enabled := r.FormValue("enabled") == "1"
	_, err := h.svc().UpsertTemplate(r.Context(), incabvoice.TemplateInput{
		TenantID:     voiceTenant(r),
		AlertCode:    r.FormValue("alert_code"),
		Language:     r.FormValue("language"),
		Title:        r.FormValue("title"),
		BodyTemplate: r.FormValue("body_template"),
		TTSVoice:     r.FormValue("tts_voice"),
		Priority:     r.FormValue("priority"),
		Enabled:      &enabled,
	})
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "template saved", "")
}

func (h *VoiceAlertHandlers) Enqueue(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	_, deduped, err := h.svc().Enqueue(r.Context(), incabvoice.EnqueueInput{
		TenantID:  voiceTenant(r),
		VehicleID: r.FormValue("vehicle_id"),
		DriverID:  r.FormValue("driver_id"),
		AlertCode: r.FormValue("alert_code"),
		Priority:  r.FormValue("priority"),
		DedupeKey: r.FormValue("dedupe_key"),
	})
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	if !deduped {
		h.redirectFlash(w, r, "alert deduped into the pending queue", "")
		return
	}
	h.redirectFlash(w, r, "alert queued", "")
}

func (h *VoiceAlertHandlers) Ack(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	if _, err := h.svc().Ack(r.Context(), voiceTenant(r), chi.URLParam(r, "id"), r.FormValue("status")); err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "playback recorded", "")
}

// DeviceNext is the in-cab fetch-next; the device token binds the claimed
// vehicle to the registered device and the bearer tenant scopes the queue.
func (h *VoiceAlertHandlers) DeviceNext(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("vehicle_id"))
	if ref == "" {
		ref = strings.TrimSpace(r.URL.Query().Get("device_id"))
	}
	dev, err := h.requireVehicleDevice(r, ref)
	if err != nil {
		writeDeviceAuthError(w, err)
		return
	}
	item, err := h.svc().FetchNext(r.Context(), voiceTenant(r), dev.VehicleID)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, item)
}

func (h *VoiceAlertHandlers) DeviceAck(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	tenant := voiceTenant(r)
	queued, err := h.svc().GetQueueItem(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	if _, err := h.requireVehicleDevice(r, queued.VehicleID); err != nil {
		writeDeviceAuthError(w, err)
		return
	}
	item, err := h.svc().Ack(r.Context(), tenant, chi.URLParam(r, "id"), body.Status)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, item)
}
