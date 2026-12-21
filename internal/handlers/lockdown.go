package handlers

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/lockdown"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// LockdownHandlers serves the vehicle lockdown approval queue and command
// lifecycle. Reuses vehicle RBAC (the command is a vehicle operation).
type LockdownHandlers struct {
	*App
	Svc *lockdown.Service
}

func NewLockdownHandlers(app *App) *LockdownHandlers {
	return &LockdownHandlers{App: app, Svc: lockdown.NewService(app.DB, lockdown.Options{})}
}

// LockdownRow is one command with the vehicle projection for the page.
type LockdownRow struct {
	Command lockdown.Command
	State   *lockdown.State
}

func (h *LockdownHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "vehicles", "read")
	update := middleware.ResourcePermission(h.AuthSrv, "vehicles", "update")

	r.With(read).Get("/", h.List)
	r.With(read).Get("/api/commands", h.ListJSON)
	r.With(read).Get("/{id}/api/detail", h.DetailJSON)
	r.With(update).Post("/", h.Request)
	r.With(update).Post("/{id}/approve", h.Approve)
	r.With(update).Post("/{id}/reject", h.Reject)
	r.With(update).Post("/{id}/dispatch", h.Dispatch)
	r.With(update).Post("/{id}/ack", h.Ack)
	r.With(update).Post("/{id}/complete", h.Complete)
	r.With(update).Post("/{id}/fail", h.Fail)
	r.With(update).Post("/vehicles/{vehicleID}/unlock", h.RequestUnlock)
	r.With(update).Post("/expire", h.Expire)
}

func lockdownTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *LockdownHandlers) rows(r *http.Request) ([]LockdownRow, error) {
	tenant := lockdownTenant(r)
	cmds, err := h.Svc.List(r.Context(), tenant, 100)
	if err != nil {
		return nil, err
	}
	states := map[string]*lockdown.State{}
	rows := make([]LockdownRow, 0, len(cmds))
	for _, c := range cmds {
		st, ok := states[c.VehicleID]
		if !ok {
			if s, err := h.Svc.State(r.Context(), tenant, c.VehicleID); err == nil {
				st = s
			} else if !errors.Is(err, lockdown.ErrNotFound) {
				return nil, err
			}
			states[c.VehicleID] = st
		}
		rows = append(rows, LockdownRow{Command: c, State: st})
	}
	return rows, nil
}

func (h *LockdownHandlers) List(w http.ResponseWriter, r *http.Request) {
	rows, err := h.rows(r)
	if err != nil {
		http.Error(w, "failed to load lockdown commands", http.StatusInternalServerError)
		return
	}
	user, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "vehicle_lockdowns.html", PageData{
		Title: "Vehicle Lockdowns",
		User:  user,
		Extra: map[string]interface{}{
			"Rows":  rows,
			"Flash": r.URL.Query().Get("flash"),
			"Error": r.URL.Query().Get("error"),
		},
	})
}

func (h *LockdownHandlers) ListJSON(w http.ResponseWriter, r *http.Request) {
	cmds, err := h.Svc.List(r.Context(), lockdownTenant(r), 100)
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load lockdown commands"})
		return
	}
	if cmds == nil {
		cmds = []lockdown.Command{}
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"commands": cmds, "total": len(cmds)})
}

func (h *LockdownHandlers) DetailJSON(w http.ResponseWriter, r *http.Request) {
	detail, err := h.Svc.Detail(r.Context(), lockdownTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.lockdownError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, detail)
}

func (h *LockdownHandlers) Request(w http.ResponseWriter, r *http.Request) {
	safeStop := r.PostFormValue("safe_stop") != ""
	var ttl time.Duration
	if v := strings.TrimSpace(r.PostFormValue("ttl_minutes")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			ttl = time.Duration(n) * time.Minute
		}
	}
	cmd, err := h.Svc.RequestLockdown(r.Context(), lockdown.RequestInput{
		TenantID:      lockdownTenant(r),
		VehicleID:     r.PostFormValue("vehicle_id"),
		SourceAlertID: r.PostFormValue("alert_id"),
		Reason:        r.PostFormValue("reason"),
		ReasonCode:    r.PostFormValue("reason_code"),
		IssuedBy:      h.actor(r),
		SafeStop:      &safeStop,
		TTL:           ttl,
	})
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "lockdown requested: "+cmd.ID)
}

func (h *LockdownHandlers) RequestUnlock(w http.ResponseWriter, r *http.Request) {
	cmd, err := h.Svc.RequestUnlock(r.Context(), lockdown.UnlockInput{
		TenantID:   lockdownTenant(r),
		VehicleID:  chi.URLParam(r, "vehicleID"),
		OverrideOf: r.PostFormValue("override_of"),
		Reason:     r.PostFormValue("reason"),
		IssuedBy:   h.actor(r),
	})
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "unlock requested: "+cmd.ID)
}

func (h *LockdownHandlers) Approve(w http.ResponseWriter, r *http.Request) {
	cmd, err := h.Svc.Approve(r.Context(), lockdownTenant(r), chi.URLParam(r, "id"), h.actor(r), r.PostFormValue("note"))
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "approved: "+cmd.ID)
}

func (h *LockdownHandlers) Reject(w http.ResponseWriter, r *http.Request) {
	cmd, err := h.Svc.Reject(r.Context(), lockdownTenant(r), chi.URLParam(r, "id"), h.actor(r), r.PostFormValue("note"))
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "rejected: "+cmd.ID)
}

func (h *LockdownHandlers) Dispatch(w http.ResponseWriter, r *http.Request) {
	cmd, err := h.Svc.Dispatch(r.Context(), lockdownTenant(r), chi.URLParam(r, "id"), h.actor(r))
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "dispatched: "+cmd.ID)
}

func (h *LockdownHandlers) Ack(w http.ResponseWriter, r *http.Request) {
	cmd, err := h.Svc.Ack(r.Context(), lockdownTenant(r), chi.URLParam(r, "id"),
		r.PostFormValue("device_command_id"), r.PostFormValue("result_code"), h.actor(r))
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "acknowledged: "+cmd.ID)
}

func (h *LockdownHandlers) Complete(w http.ResponseWriter, r *http.Request) {
	cmd, err := h.Svc.Complete(r.Context(), lockdownTenant(r), chi.URLParam(r, "id"), h.actor(r))
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "executed: "+cmd.ID)
}

func (h *LockdownHandlers) Fail(w http.ResponseWriter, r *http.Request) {
	cmd, err := h.Svc.Fail(r.Context(), lockdownTenant(r), chi.URLParam(r, "id"),
		r.PostFormValue("result_code"), r.PostFormValue("error_message"), h.actor(r))
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "failed: "+cmd.ID)
}

func (h *LockdownHandlers) Expire(w http.ResponseWriter, r *http.Request) {
	n, err := h.Svc.ExpireStale(r.Context(), lockdownTenant(r))
	if err != nil {
		h.lockdownActionError(w, r, err)
		return
	}
	h.redirectToLockdown(w, r, "expired "+strconv.Itoa(n)+" command(s)")
}

func (h *LockdownHandlers) actor(r *http.Request) string {
	session, _ := h.getUserFromContext(r)
	if session != nil {
		if session.Name != "" {
			return session.Name
		}
		if session.UserID != "" {
			return session.UserID
		}
	}
	return "operator"
}

func (h *LockdownHandlers) redirectToLockdown(w http.ResponseWriter, r *http.Request, flash string) {
	http.Redirect(w, r, "/lockdowns?flash="+url.QueryEscape(flash), http.StatusSeeOther)
}

func (h *LockdownHandlers) lockdownError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, lockdown.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	http.Error(w, "lockdown request failed", http.StatusInternalServerError)
}

func (h *LockdownHandlers) lockdownActionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, lockdown.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, lockdown.ErrAlreadyInFlight):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, lockdown.ErrApprovalRequired), errors.Is(err, lockdown.ErrInvalidTransition),
		errors.Is(err, lockdown.ErrOverrideMismatch), errors.Is(err, lockdown.ErrValidation),
		errors.Is(err, lockdown.ErrUnsafeMotion), errors.Is(err, lockdown.ErrExpired),
		errors.Is(err, lockdown.ErrSelfApproval):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		http.Error(w, "lockdown action failed", http.StatusInternalServerError)
	}
}
