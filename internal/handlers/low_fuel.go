package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	alertpipeline "transport-app/internal/alerts/pipeline"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/lowfuel"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// LowFuelHandlers serves the low-fuel latch console and its ledger. The same
// service is subscribed to telemetry in cmd/server; alerts RBAC is reused.
type LowFuelHandlers struct {
	*App
	Svc *lowfuel.Service
}

func NewLowFuelHandlers(app *App) *LowFuelHandlers {
	return &LowFuelHandlers{App: app}
}

func (h *LowFuelHandlers) svc() *lowfuel.Service {
	if h.Svc == nil {
		engine := alertpipeline.NewEngine(alertsqlite.NewAlertRepository(h.DB), nil, nil)
		h.Svc = lowfuel.NewService(h.DB, engine)
	}
	return h.Svc
}

// Routes mounts the low-fuel console and JSON twins.
func (h *LowFuelHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "alerts", "read")
	create := middleware.ResourcePermission(h.AuthSrv, "alerts", "create")
	update := middleware.ResourcePermission(h.AuthSrv, "alerts", "update")

	r.With(read).Get("/", h.Page)
	r.With(read).Get("/api/states", h.ListStates)
	r.With(read).Get("/api/events", h.ListEvents)
	r.With(read).Get("/vehicles/{vehicleID}", h.VehicleDetail)
	r.With(create).Post("/evaluate", h.Evaluate)
	r.With(update).Post("/sweep", h.Sweep)
}

func lowFuelTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *LowFuelHandlers) writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, lowfuel.ErrNotFound):
		WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, lowfuel.ErrTenantRequired):
		WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "tenant required"})
	case errors.Is(err, lowfuel.ErrValidation), errors.Is(err, lowfuel.ErrSensorFault):
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

// Page renders the latch table and the recent transition ledger.
func (h *LowFuelHandlers) Page(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	tenantID := lowFuelTenant(r)
	states, err := h.svc().ListStates(r.Context(), tenantID, 100)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	events, err := h.svc().ListEvents(r.Context(), tenantID, strings.TrimSpace(r.URL.Query().Get("vehicle_id")), 50)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	h.renderPage(w, r, "low_fuel_alerts.html", PageData{
		Title: "Low Fuel Alerts",
		User:  user,
		Extra: map[string]interface{}{
			"States": states,
			"Events": events,
			"Flash":  r.URL.Query().Get("flash"),
			"Error":  r.URL.Query().Get("error"),
		},
	})
}

func (h *LowFuelHandlers) ListStates(w http.ResponseWriter, r *http.Request) {
	states, err := h.svc().ListStates(r.Context(), lowFuelTenant(r), 200)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"states": states, "total": len(states)})
}

func (h *LowFuelHandlers) ListEvents(w http.ResponseWriter, r *http.Request) {
	events, err := h.svc().ListEvents(r.Context(), lowFuelTenant(r), strings.TrimSpace(r.URL.Query().Get("vehicle_id")), 200)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"events": events, "total": len(events)})
}

// VehicleDetail is a tenant-scoped read by id: a foreign vehicle answers 404.
func (h *LowFuelHandlers) VehicleDetail(w http.ResponseWriter, r *http.Request) {
	state, events, err := h.svc().Detail(r.Context(), lowFuelTenant(r), chi.URLParam(r, "vehicleID"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"state": state, "events": events})
}

// Evaluate feeds one manual/backfill sample through the same latch.
func (h *LowFuelHandlers) Evaluate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.writeErr(w, lowfuel.ErrValidation)
		return
	}
	level, err := strconv.ParseFloat(strings.TrimSpace(r.FormValue("level")), 64)
	if err != nil {
		h.writeErr(w, lowfuel.ErrValidation)
		return
	}
	res, err := h.svc().Evaluate(r.Context(), lowfuel.Sample{
		TenantID:  lowFuelTenant(r),
		VehicleID: r.FormValue("vehicle_id"),
		DriverID:  r.FormValue("driver_id"),
		Level:     level,
		Unit:      r.FormValue("unit"),
		Source:    lowfuel.SourceManual,
	})
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

// Sweep clears stale warning latches for this tenant only.
func (h *LowFuelHandlers) Sweep(w http.ResponseWriter, r *http.Request) {
	minutes, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("stale_minutes")))
	if minutes <= 0 {
		minutes = 120
	}
	n, err := h.svc().SweepStale(r.Context(), lowFuelTenant(r), time.Duration(minutes)*time.Minute)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"cleared": n})
}
