package handlers

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/cargolock"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// CargoLockHandlers serves the cargo e-lock registry, event ledger and
// geofence unlock rules. Reuses vehicle RBAC (the locks are vehicle cargo).
type CargoLockHandlers struct {
	*App
	Svc *cargolock.Service
}

func NewCargoLockHandlers(app *App) *CargoLockHandlers {
	return &CargoLockHandlers{
		App: app,
		Svc: cargolock.NewService(app.DB, cargolock.Options{}),
	}
}

// Routes mounts the authenticated lock pages and JSON twins.
func (h *CargoLockHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "vehicles", "read")
	update := middleware.ResourcePermission(h.AuthSrv, "vehicles", "update")

	r.With(read).Get("/", h.List)
	r.With(read).Get("/api/locks", h.ListJSON)
	r.With(update).Post("/", h.Register)
	r.With(read).Get("/{id}", h.Detail)
	r.With(read).Get("/{id}/api/events", h.EventsJSON)
	r.With(update).Post("/{id}/events", h.IngestEvent)
	r.With(update).Post("/{id}/unlock", h.Unlock)
	r.With(update).Post("/{id}/pin", h.SetPIN)
	r.With(update).Post("/{id}/rules", h.AddRule)
}

func cargoLockTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *CargoLockHandlers) List(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	locks, err := h.Svc.ListDevices(r.Context(), cargoLockTenant(r), 100)
	if err != nil {
		http.Error(w, "failed to load cargo locks", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "cargo_locks.html", PageData{
		Title: "Cargo e-Locks",
		User:  user,
		Extra: map[string]interface{}{
			"Locks": locks,
			"Flash": r.URL.Query().Get("flash"),
			"Error": r.URL.Query().Get("error"),
		},
	})
}

func (h *CargoLockHandlers) ListJSON(w http.ResponseWriter, r *http.Request) {
	locks, err := h.Svc.ListDevices(r.Context(), cargoLockTenant(r), 100)
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load cargo locks"})
		return
	}
	if locks == nil {
		locks = []cargolock.Device{}
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"locks": locks, "total": len(locks)})
}

func (h *CargoLockHandlers) Detail(w http.ResponseWriter, r *http.Request) {
	tenant := cargoLockTenant(r)
	lockID := chi.URLParam(r, "id")
	dev, err := h.Svc.GetDevice(r.Context(), tenant, lockID)
	if err != nil {
		h.cargoLockError(w, r, err)
		return
	}
	events, err := h.Svc.Timeline(r.Context(), tenant, lockID, 100)
	if err != nil {
		h.cargoLockError(w, r, err)
		return
	}
	rules, err := h.Svc.ListRules(r.Context(), tenant, lockID)
	if err != nil {
		h.cargoLockError(w, r, err)
		return
	}
	user, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "cargo_lock_detail.html", PageData{
		Title: "Cargo lock " + dev.SerialNumber,
		User:  user,
		Extra: map[string]interface{}{
			"Device": dev,
			"Events": events,
			"Rules":  rules,
			"Flash":  r.URL.Query().Get("flash"),
			"Error":  r.URL.Query().Get("error"),
		},
	})
}

func (h *CargoLockHandlers) EventsJSON(w http.ResponseWriter, r *http.Request) {
	events, err := h.Svc.Timeline(r.Context(), cargoLockTenant(r), chi.URLParam(r, "id"), 100)
	if err != nil {
		h.cargoLockError(w, r, err)
		return
	}
	if events == nil {
		events = []cargolock.Event{}
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"events": events, "total": len(events)})
}

func (h *CargoLockHandlers) Register(w http.ResponseWriter, r *http.Request) {
	var battery *int
	if v := strings.TrimSpace(r.PostFormValue("battery_pct")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			battery = &n
		}
	}
	dev, err := h.Svc.RegisterDevice(r.Context(), cargolock.RegisterInput{
		TenantID:        cargoLockTenant(r),
		SerialNumber:    r.PostFormValue("serial_number"),
		LockType:        r.PostFormValue("lock_type"),
		VehicleID:       r.PostFormValue("vehicle_id"),
		ContainerRef:    r.PostFormValue("container_ref"),
		PIN:             r.PostFormValue("pin"),
		FirmwareVersion: r.PostFormValue("firmware_version"),
		BatteryPct:      battery,
	})
	if err != nil {
		h.cargoLockActionError(w, r, err)
		return
	}
	h.redirectToLock(w, r, dev.ID, "lock registered")
}

func (h *CargoLockHandlers) IngestEvent(w http.ResponseWriter, r *http.Request) {
	lat, _ := optionalFloat(r.PostFormValue("latitude"))
	lng, _ := optionalFloat(r.PostFormValue("longitude"))
	ev, inserted, err := h.Svc.IngestEvent(r.Context(), cargolock.EventInput{
		TenantID:      cargoLockTenant(r),
		LockID:        chi.URLParam(r, "id"),
		EventType:     r.PostFormValue("event_type"),
		Source:        r.PostFormValue("source"),
		DeviceEventID: r.PostFormValue("device_event_id"),
		PIN:           r.PostFormValue("pin"),
		Latitude:      lat,
		Longitude:     lng,
		GeofenceID:    r.PostFormValue("geofence_id"),
	})
	if err != nil {
		h.cargoLockActionError(w, r, err)
		return
	}
	flash := "event recorded"
	if !inserted {
		flash = "duplicate event ignored (" + ev.ID + ")"
	}
	h.redirectToLock(w, r, chi.URLParam(r, "id"), flash)
}

func (h *CargoLockHandlers) Unlock(w http.ResponseWriter, r *http.Request) {
	speed, _ := strconv.ParseFloat(strings.TrimSpace(r.PostFormValue("speed_kmh")), 64)
	lat, _ := optionalFloat(r.PostFormValue("latitude"))
	lng, _ := optionalFloat(r.PostFormValue("longitude"))
	dec, _, err := h.Svc.EvaluateUnlock(r.Context(), cargolock.UnlockInput{
		TenantID:  cargoLockTenant(r),
		LockID:    chi.URLParam(r, "id"),
		Latitude:  lat,
		Longitude: lng,
		SpeedKMH:  speed,
		PIN:       r.PostFormValue("pin"),
		Source:    cargolock.SourceDriverApp,
	})
	if err != nil {
		h.cargoLockActionError(w, r, err)
		return
	}
	h.redirectToLock(w, r, chi.URLParam(r, "id"), "unlock allowed by "+dec.GeofenceID)
}

func (h *CargoLockHandlers) SetPIN(w http.ResponseWriter, r *http.Request) {
	if err := h.Svc.SetPIN(r.Context(), cargoLockTenant(r), chi.URLParam(r, "id"), r.PostFormValue("pin")); err != nil {
		h.cargoLockActionError(w, r, err)
		return
	}
	h.redirectToLock(w, r, chi.URLParam(r, "id"), "pin updated")
}

func (h *CargoLockHandlers) AddRule(w http.ResponseWriter, r *http.Request) {
	var maxSpeed *float64
	if v := strings.TrimSpace(r.PostFormValue("max_speed_kmh")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			maxSpeed = &f
		}
	}
	_, err := h.Svc.AddRule(r.Context(), cargolock.RuleInput{
		TenantID:    cargoLockTenant(r),
		LockID:      chi.URLParam(r, "id"),
		GeofenceID:  r.PostFormValue("geofence_id"),
		Action:      r.PostFormValue("action"),
		RequirePIN:  r.PostFormValue("require_pin") != "",
		MaxSpeedKMH: maxSpeed,
	})
	if err != nil {
		h.cargoLockActionError(w, r, err)
		return
	}
	h.redirectToLock(w, r, chi.URLParam(r, "id"), "rule saved")
}

func (h *CargoLockHandlers) redirectToLock(w http.ResponseWriter, r *http.Request, lockID, flash string) {
	http.Redirect(w, r, "/cargo-locks/"+url.PathEscape(lockID)+"?flash="+url.QueryEscape(flash), http.StatusSeeOther)
}

func (h *CargoLockHandlers) cargoLockError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, cargolock.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	http.Error(w, "cargo lock request failed", http.StatusInternalServerError)
}

func (h *CargoLockHandlers) cargoLockActionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, cargolock.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, cargolock.ErrDuplicateSerial):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, cargolock.ErrValidation), errors.Is(err, cargolock.ErrPINRequired),
		errors.Is(err, cargolock.ErrPINInvalid), errors.Is(err, cargolock.ErrUnlockDenied),
		errors.Is(err, cargolock.ErrRuleNotFound):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		http.Error(w, "cargo lock action failed", http.StatusInternalServerError)
	}
}
