package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/middleware"
	"transport-app/internal/ptt"
	"transport-app/internal/shared"
)

// PTTHandlers serves the push-to-talk log console and the device delivery
// API. Reuses the existing trips RBAC (dispatch-side comms).
type PTTHandlers struct {
	*App
	Svc *ptt.Service
}

func NewPTTHandlers(app *App) *PTTHandlers { return &PTTHandlers{App: app} }

func (h *PTTHandlers) svc() *ptt.Service {
	if h.Svc == nil {
		h.Svc = ptt.NewService(h.DB)
	}
	return h.Svc
}

func (h *PTTHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "trips", "read")
	create := middleware.ResourcePermission(h.AuthSrv, "trips", "create")
	update := middleware.ResourcePermission(h.AuthSrv, "trips", "update")

	r.With(read).Get("/", h.Page)
	r.With(read).Get("/api/messages", h.List)
	r.With(read).Get("/messages/{id}", h.Detail)
	r.With(create).Post("/messages", h.Send)
	r.With(update).Post("/messages/{id}/retry", h.Retry)
	r.With(update).Post("/messages/{id}/ack", h.Ack)
}

// RegisterAPIRoutes mounts the cab device endpoints behind bearer auth.
func (h *PTTHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Get("/device/next", h.DeviceNext)
	r.Post("/device/messages", h.DeviceSend)
	r.Post("/device/{id}/ack", h.DeviceAck)
}

func pttTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *PTTHandlers) writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ptt.ErrNotFound):
		WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, ptt.ErrTenantRequired):
		WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "tenant required"})
	case errors.Is(err, ptt.ErrIllegalStatus):
		WriteJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, ptt.ErrValidation), errors.Is(err, ptt.ErrExpired):
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

func (h *PTTHandlers) redirectFlash(w http.ResponseWriter, r *http.Request, flash, errMsg string) {
	target := "/ptt"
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

func (h *PTTHandlers) Page(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	messages, err := h.svc().List(r.Context(), pttTenant(r), ptt.ListFilter{
		VehicleID: strings.TrimSpace(r.URL.Query().Get("vehicle_id")),
		Direction: strings.TrimSpace(r.URL.Query().Get("direction")),
		Status:    strings.TrimSpace(r.URL.Query().Get("status")),
		Limit:     100,
	})
	if err != nil {
		http.Error(w, "failed to load ptt messages", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "ptt.html", PageData{
		Title: "Push-to-Talk",
		User:  user,
		Extra: map[string]interface{}{
			"Messages": messages,
			"Flash":    r.URL.Query().Get("flash"),
			"Error":    r.URL.Query().Get("error"),
		},
	})
}

func (h *PTTHandlers) List(w http.ResponseWriter, r *http.Request) {
	messages, err := h.svc().List(r.Context(), pttTenant(r), ptt.ListFilter{
		VehicleID: r.URL.Query().Get("vehicle_id"),
		Direction: r.URL.Query().Get("direction"),
		Status:    r.URL.Query().Get("status"),
		Limit:     100,
	})
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"messages": messages, "total": len(messages)})
}

// Detail is a tenant-scoped read-by-id: a foreign id answers 404.
func (h *PTTHandlers) Detail(w http.ResponseWriter, r *http.Request) {
	m, err := h.svc().Get(r.Context(), pttTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, m)
}

func (h *PTTHandlers) Send(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	audioBytes, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("audio_bytes")), 10, 64)
	duration, _ := strconv.ParseInt(strings.TrimSpace(r.FormValue("duration_seconds")), 10, 64)
	var eligible time.Time
	if raw := strings.TrimSpace(r.FormValue("eligible_after")); raw != "" {
		t, err := time.Parse("2006-01-02T15:04", raw)
		if err != nil {
			h.redirectFlash(w, r, "", "eligible_after must be YYYY-MM-DDTHH:MM")
			return
		}
		eligible = t
	}
	_, created, err := h.svc().Send(r.Context(), ptt.SendInput{
		TenantID:        pttTenant(r),
		VehicleID:       r.FormValue("vehicle_id"),
		DriverID:        r.FormValue("driver_id"),
		TripID:          r.FormValue("trip_id"),
		Direction:       ptt.DispatchToDriver,
		AudioURL:        r.FormValue("audio_url"),
		AudioBytes:      audioBytes,
		DurationSeconds: duration,
		Transcript:      r.FormValue("transcript"),
		Language:        r.FormValue("language"),
		Priority:        r.FormValue("priority"),
		IdempotencyKey:  r.FormValue("idempotency_key"),
		EligibleAfter:   eligible,
	})
	if err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	if !created {
		h.redirectFlash(w, r, "message deduped by idempotency key", "")
		return
	}
	h.redirectFlash(w, r, "message queued", "")
}

func (h *PTTHandlers) Retry(w http.ResponseWriter, r *http.Request) {
	if _, err := h.svc().Retry(r.Context(), pttTenant(r), chi.URLParam(r, "id")); err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "message re-queued", "")
}

func (h *PTTHandlers) Ack(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.redirectFlash(w, r, "", "invalid form")
		return
	}
	if _, err := h.svc().Ack(r.Context(), pttTenant(r), chi.URLParam(r, "id"), r.FormValue("status")); err != nil {
		h.redirectFlash(w, r, "", err.Error())
		return
	}
	h.redirectFlash(w, r, "delivery recorded", "")
}

// DeviceNext returns the next eligible outbound message for the cab. The
// device token binds the claimed vehicle to the registered in-cab device.
func (h *PTTHandlers) DeviceNext(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("vehicle_id"))
	if ref == "" {
		ref = strings.TrimSpace(r.URL.Query().Get("device_id"))
	}
	dev, err := h.requireVehicleDevice(r, ref)
	if err != nil {
		writeDeviceAuthError(w, err)
		return
	}
	m, err := h.svc().FetchNext(r.Context(), pttTenant(r), dev.VehicleID)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, m)
}

type pttDeviceMessageRequest struct {
	VehicleID       string `json:"vehicle_id"`
	DeviceID        string `json:"device_id"`
	DriverID        string `json:"driver_id"`
	TripID          string `json:"trip_id"`
	AudioURL        string `json:"audio_url"`
	AudioBytes      int64  `json:"audio_bytes"`
	DurationSeconds int64  `json:"duration_seconds"`
	Transcript      string `json:"transcript"`
	Language        string `json:"language"`
	Priority        string `json:"priority"`
	IdempotencyKey  string `json:"idempotency_key"`
}

// DeviceSend is the driver's upload; direction is forced inbound and the
// vehicle/device come from the authenticated device registry row.
func (h *PTTHandlers) DeviceSend(w http.ResponseWriter, r *http.Request) {
	var body pttDeviceMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	ref := strings.TrimSpace(body.DeviceID)
	if ref == "" {
		ref = strings.TrimSpace(body.VehicleID)
	}
	dev, err := h.requireVehicleDevice(r, ref)
	if err != nil {
		writeDeviceAuthError(w, err)
		return
	}
	if claimed := strings.TrimSpace(body.VehicleID); claimed != "" && claimed != dev.VehicleID {
		WriteJSON(w, http.StatusForbidden, map[string]string{"error": "vehicle does not belong to this device"})
		return
	}
	m, created, err := h.svc().Send(r.Context(), ptt.SendInput{
		TenantID:        pttTenant(r),
		VehicleID:       dev.VehicleID,
		DeviceID:        dev.ID,
		DriverID:        body.DriverID,
		TripID:          body.TripID,
		Direction:       ptt.DriverToDispatch,
		AudioURL:        body.AudioURL,
		AudioBytes:      body.AudioBytes,
		DurationSeconds: body.DurationSeconds,
		Transcript:      body.Transcript,
		Language:        body.Language,
		Priority:        body.Priority,
		IdempotencyKey:  body.IdempotencyKey,
	})
	if err != nil {
		h.writeErr(w, err)
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	WriteJSON(w, status, map[string]any{"message": m, "created": created})
}

func (h *PTTHandlers) DeviceAck(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	tenant := pttTenant(r)
	queued, err := h.svc().Get(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	if _, err := h.requireVehicleDevice(r, queued.VehicleID); err != nil {
		writeDeviceAuthError(w, err)
		return
	}
	m, err := h.svc().Ack(r.Context(), tenant, chi.URLParam(r, "id"), body.Status)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, m)
}
