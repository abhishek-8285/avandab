package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	"transport-app/internal/integration/sap"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// SAPHandlers exposes the SAP sync status page, trigger/pause/resume actions
// and message log. RBAC reuses accounting:read / accounting:sync (00150).
type SAPHandlers struct {
	*App
	svc     *sap.Service
	authSrv auth.AuthorizationService
}

// NewSAPHandlers wires the SAP sync surface.
func NewSAPHandlers(app *App, svc *sap.Service, authSrv auth.AuthorizationService) *SAPHandlers {
	return &SAPHandlers{App: app, svc: svc, authSrv: authSrv}
}

// Mount registers both HTML page and JSON API routes.
func (h *SAPHandlers) Mount(r chi.Router) {
	h.MountWeb(r)
	h.MountAPI(r)
}

// MountWeb registers SAP HTML pages under RequireAuth.
func (h *SAPHandlers) MountWeb(r chi.Router) {
	r.With(middleware.ResourcePermission(h.authSrv, "accounting", "read")).Get("/accounting/sap", h.Page)
	r.With(middleware.ResourcePermission(h.authSrv, "accounting", "read")).Get("/accounting/sap/messages/{id}", h.MessagePage)
	r.With(middleware.ResourcePermission(h.authSrv, "accounting", "sync")).Post("/accounting/sap/{action}/{direction}/{entity}", h.Action)
}

// MountAPI registers SAP JSON API routes under RequireAPIAuth.
func (h *SAPHandlers) MountAPI(r chi.Router) {
	api := func(sub chi.Router) {
		sub.With(middleware.RequirePermission(h.authSrv, "accounting", "read")).Get("/status", h.StatusJSON)
		sub.With(middleware.RequirePermission(h.authSrv, "accounting", "read")).Get("/messages/{id}", h.MessageJSON)
		sub.With(middleware.RequirePermission(h.authSrv, "accounting", "sync")).Post("/sync/{direction}/{entity}", h.TriggerJSON)
		sub.With(middleware.RequirePermission(h.authSrv, "accounting", "sync")).Post("/pause/{direction}/{entity}", h.PauseJSON)
		sub.With(middleware.RequirePermission(h.authSrv, "accounting", "sync")).Post("/resume/{direction}/{entity}", h.ResumeJSON)
	}
	r.Route("/api/sap", api)
	r.Route("/api/v1/sap", api)
}

// Page renders the sync status table and message log.
func (h *SAPHandlers) Page(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	if shared.TenantIDFromContext(r.Context()) == "" {
		h.renderError(w, http.StatusUnauthorized, "Sign in required", "A tenant session is required.", session)
		return
	}
	states, err := h.svc.ListStates(r.Context())
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "SAP Sync Error", err.Error(), session)
		return
	}
	messages, err := h.svc.ListMessages(r.Context(), sap.MessageFilter{Limit: 50})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "SAP Sync Error", err.Error(), session)
		return
	}
	h.renderPage(w, r, "integration_sync.html", PageData{
		Title: "SAP Integration Sync",
		User:  session,
		Extra: map[string]any{
			"States":            states,
			"Messages":          messages,
			"AdapterConfigured": h.svc.AdapterConfigured(),
			"RequestError":      r.URL.Query().Get("error"),
		},
	})
}

// MessagePage renders one message log entry.
func (h *SAPHandlers) MessagePage(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	msg, err := h.svc.GetMessage(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, sap.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Not Found", "Message not found.", session)
		return
	}
	if err != nil {
		h.renderError(w, sapErrorStatus(err), "SAP Sync Error", err.Error(), session)
		return
	}
	h.renderPage(w, r, "integration_sync_message.html", PageData{
		Title: "SAP Sync Message",
		User:  session,
		Extra: map[string]any{"Message": msg},
	})
}

// StatusJSON returns states plus the recent message log for the tenant.
func (h *SAPHandlers) StatusJSON(w http.ResponseWriter, r *http.Request) {
	if shared.TenantIDFromContext(r.Context()) == "" {
		writeSAPJSONError(w, http.StatusUnauthorized, "unauthorized", "tenant is required")
		return
	}
	states, err := h.svc.ListStates(r.Context())
	if err != nil {
		writeSAPJSONError(w, sapErrorStatus(err), "error", err.Error())
		return
	}
	messages, err := h.svc.ListMessages(r.Context(), sap.MessageFilter{Limit: 20})
	if err != nil {
		writeSAPJSONError(w, sapErrorStatus(err), "error", err.Error())
		return
	}
	writeSAPJSON(w, http.StatusOK, map[string]any{
		"adapter":    sap.AdapterName,
		"configured": h.svc.AdapterConfigured(),
		"states":     states,
		"messages":   messages,
	})
}

// MessageJSON returns one message log entry, tenant-scoped.
func (h *SAPHandlers) MessageJSON(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOK(w, r) {
		return
	}
	msg, err := h.svc.GetMessage(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, sap.ErrNotFound) {
		writeSAPJSONError(w, http.StatusNotFound, "not_found", "message not found")
		return
	}
	if err != nil {
		writeSAPJSONError(w, sapErrorStatus(err), "error", err.Error())
		return
	}
	writeSAPJSON(w, http.StatusOK, msg)
}

// TriggerJSON runs push (direction=out) or pull (direction=in) for one entity.
func (h *SAPHandlers) TriggerJSON(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOK(w, r) {
		return
	}
	direction := chi.URLParam(r, "direction")
	entity := chi.URLParam(r, "entity")
	switch direction {
	case sap.DirectionOut:
		res, err := h.svc.TriggerPush(r.Context(), entity)
		if err != nil {
			writeSAPJSONError(w, sapErrorStatus(err), sap.ErrorCode(err), err.Error())
			return
		}
		writeSAPJSON(w, http.StatusOK, res)
	case sap.DirectionIn:
		res, err := h.svc.TriggerPull(r.Context(), entity)
		if err != nil {
			writeSAPJSONError(w, sapErrorStatus(err), sap.ErrorCode(err), err.Error())
			return
		}
		writeSAPJSON(w, http.StatusOK, res)
	default:
		writeSAPJSONError(w, http.StatusBadRequest, "bad_request", "direction must be in or out")
	}
}

// PauseJSON pauses one entity/direction.
func (h *SAPHandlers) PauseJSON(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOK(w, r) {
		return
	}
	st, err := h.svc.Pause(r.Context(), chi.URLParam(r, "entity"), chi.URLParam(r, "direction"))
	if err != nil {
		writeSAPJSONError(w, sapErrorStatus(err), sap.ErrorCode(err), err.Error())
		return
	}
	writeSAPJSON(w, http.StatusOK, st)
}

// ResumeJSON resumes one entity/direction.
func (h *SAPHandlers) ResumeJSON(w http.ResponseWriter, r *http.Request) {
	if !h.tenantOK(w, r) {
		return
	}
	st, err := h.svc.Resume(r.Context(), chi.URLParam(r, "entity"), chi.URLParam(r, "direction"))
	if err != nil {
		writeSAPJSONError(w, sapErrorStatus(err), sap.ErrorCode(err), err.Error())
		return
	}
	writeSAPJSON(w, http.StatusOK, st)
}

// Action is the HTML form endpoint: sync/pause/resume then redirect back.
func (h *SAPHandlers) Action(w http.ResponseWriter, r *http.Request) {
	if shared.TenantIDFromContext(r.Context()) == "" {
		http.Error(w, "tenant is required", http.StatusUnauthorized)
		return
	}
	action := chi.URLParam(r, "action")
	direction := chi.URLParam(r, "direction")
	entity := chi.URLParam(r, "entity")

	var err error
	switch action {
	case "sync":
		switch direction {
		case sap.DirectionOut:
			_, err = h.svc.TriggerPush(r.Context(), entity)
		case sap.DirectionIn:
			_, err = h.svc.TriggerPull(r.Context(), entity)
		default:
			err = errors.New("direction must be in or out")
		}
	case "pause":
		_, err = h.svc.Pause(r.Context(), entity, direction)
	case "resume":
		_, err = h.svc.Resume(r.Context(), entity, direction)
	default:
		http.NotFound(w, r)
		return
	}
	target := "/accounting/sap"
	if err != nil {
		target += "?error=" + url.QueryEscape(err.Error())
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func sapErrorStatus(err error) int {
	switch {
	case errors.Is(err, sap.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, sap.ErrPaused), errors.Is(err, sap.ErrRunning):
		return http.StatusConflict
	case errors.Is(err, sap.ErrNotConfigured):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadGateway
	}
}

func (h *SAPHandlers) tenantOK(w http.ResponseWriter, r *http.Request) bool {
	if shared.TenantIDFromContext(r.Context()) == "" {
		writeSAPJSONError(w, http.StatusUnauthorized, "unauthorized", "tenant is required")
		return false
	}
	return true
}

func writeSAPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeSAPJSONError(w http.ResponseWriter, status int, code, msg string) {
	writeSAPJSON(w, status, map[string]string{"error": code, "message": msg})
}
