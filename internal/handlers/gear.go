package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/gear"
	"transport-app/internal/maintenance"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// GearHandlers serves gear-usage insights, the vehicle gearbox admin and the
// driver-coaching queue (migration 00220). No new permissions: reads reuse
// scorecard:read, coaching reuses scorecard:update, profiles reuse vehicles:*.
type GearHandlers struct {
	*App
}

// Routes mounts the HTML surfaces at /gear.
func (h *GearHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "scorecard", "read")).Get("/", h.Dashboard)
	r.With(middleware.ResourcePermission(h.AuthSrv, "scorecard", "update")).Post("/flags/{id}/coach", h.CoachFlag)
	r.With(middleware.ResourcePermission(h.AuthSrv, "vehicles", "update")).Post("/vehicles/{id}/profile", h.UpsertProfile)
}

// RegisterAPIRoutes mounts the JSON API under /api/v1/gear.
func (h *GearHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/gear", func(r chi.Router) {
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "read")).Get("/drivers", h.APIDriverSummaries)
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "read")).Get("/drivers/{id}/daily", h.APIDailyUsage)
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "read")).Get("/flags", h.APIListFlags)
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "update")).Post("/flags/{id}/coaching", h.APICoachFlag)

		r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "read")).Get("/vehicles/{id}/profile", h.APIGetProfile)
		r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "update")).Put("/vehicles/{id}/profile", h.APIUpsertProfile)
		// Shift samples are vehicle telemetry: ingest is an operator/device
		// action, not a driver-coaching decision.
		r.With(middleware.RequirePermission(h.AuthSrv, "vehicles", "update")).Post("/shifts", h.APIIngestShifts)
	})
}

func (h *GearHandlers) service() *gear.Service {
	return gear.NewService(gear.NewSQLRepository(h.DB))
}

// tenant resolves the acting org. Handlers fail closed with 400 rather than
// querying with an empty tenant.
func (h *GearHandlers) tenant(w http.ResponseWriter, r *http.Request, api bool) (string, bool) {
	tenant := string(shared.TenantIDFromContext(r.Context()))
	if tenant == "" {
		if api {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tenant required"})
		} else {
			http.Error(w, "tenant required", http.StatusBadRequest)
		}
		return "", false
	}
	return tenant, true
}

type gearVehicleProfileRow struct {
	VehicleID     string
	VehicleNumber string
	Profile       *gear.VehicleProfile
}

// GET /gear - driver gear insights, flag queue and gearbox profile admin.
func (h *GearHandlers) Dashboard(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	ctx := r.Context()
	svc := h.service()

	drivers, err := svc.DriverSummaries(ctx, tenant, "", "", 50)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Gear Insights Error", err.Error(), session)
		return
	}
	openFlags, openTotal, err := svc.ListFlags(ctx, tenant, gear.FlagFilter{Status: string(gear.StatusOpen), Limit: 50})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Gear Flag Error", err.Error(), session)
		return
	}
	_, coachedTotal, err := svc.ListFlags(ctx, tenant, gear.FlagFilter{Status: string(gear.StatusCoached), Limit: 1})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Gear Flag Error", err.Error(), session)
		return
	}
	profiles, err := svc.ListVehicleProfiles(ctx, tenant, 100)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Gear Profile Error", err.Error(), session)
		return
	}
	byVehicle := map[string]*gear.VehicleProfile{}
	for i := range profiles {
		byVehicle[profiles[i].VehicleID] = &profiles[i]
	}
	var profileRows []gearVehicleProfileRow
	for _, v := range maintenance.VehicleOptions(ctx, h.DB, tenant) {
		profileRows = append(profileRows, gearVehicleProfileRow{
			VehicleID: v.ID, VehicleNumber: v.VehicleNumber, Profile: byVehicle[v.ID],
		})
	}

	summary := gear.DashboardSummary{DriversTracked: len(drivers), OpenFlags: openTotal, CoachedFlags: coachedTotal}
	for _, d := range drivers {
		summary.TotalShifts += d.ShiftCount
		summary.AvgIneffScore += d.AvgIneffScore
		summary.AvgOptimalBandPct += d.AvgOptimalBandPct
	}
	if len(drivers) > 0 {
		summary.AvgIneffScore /= float64(len(drivers))
		summary.AvgOptimalBandPct /= float64(len(drivers))
	}

	h.renderPage(w, r, "gear_dashboard.html", PageData{
		Title: "Gear Usage & Coaching",
		User:  session,
		Extra: map[string]interface{}{
			"Summary":     summary,
			"Drivers":     drivers,
			"Flags":       openFlags,
			"ProfileRows": profileRows,
		},
	})
}

// POST /gear/flags/{id}/coach - lifecycle action from the queue form.
func (h *GearHandlers) CoachFlag(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, ok := h.getUserFromContext(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	_, err := h.service().CoachFlag(r.Context(), tenant, chi.URLParam(r, "id"), gear.CoachingInput{
		Action: gear.CoachingAction(r.FormValue("action")),
		Notes:  r.FormValue("notes"),
		UserID: session.UserID,
	})
	switch {
	case errors.Is(err, gear.ErrNotFound):
		h.renderError(w, http.StatusNotFound, "Flag Not Found", "The gear flag does not exist for this organisation.", session)
		return
	case errors.Is(err, gear.ErrInvalidInput), errors.Is(err, gear.ErrInvalidTransition):
		h.renderError(w, http.StatusBadRequest, "Invalid Coaching Action", err.Error(), session)
		return
	case err != nil:
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	http.Redirect(w, r, "/gear/", http.StatusSeeOther)
}

// POST /gear/vehicles/{id}/profile - gearbox profile admin form.
func (h *GearHandlers) UpsertProfile(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid Form", err.Error(), session)
		return
	}
	in := gear.ProfileInput{GearCount: 0}
	if n, err := strconv.Atoi(r.FormValue("gear_count")); err == nil {
		in.GearCount = n
	}
	if v := parseOptionalInt(r, "top_gear"); v != nil {
		n := int(*v)
		in.TopGear = &n
	}
	in.OptimalRPMMin = parseOptionalFloat(r, "optimal_rpm_min")
	in.OptimalRPMMax = parseOptionalFloat(r, "optimal_rpm_max")
	in.OverRevRPM = parseOptionalFloat(r, "over_rev_rpm")

	_, err := h.service().UpsertVehicleProfile(r.Context(), tenant, chi.URLParam(r, "id"), in)
	switch {
	case errors.Is(err, gear.ErrNotFound):
		h.renderError(w, http.StatusNotFound, "Vehicle Not Found", "The vehicle does not exist for this organisation.", session)
		return
	case errors.Is(err, gear.ErrInvalidInput):
		h.renderError(w, http.StatusBadRequest, "Invalid Gearbox Profile", err.Error(), session)
		return
	case err != nil:
		h.renderError(w, http.StatusInternalServerError, "Gearbox Profile Error", err.Error(), session)
		return
	}
	http.Redirect(w, r, "/gear/", http.StatusSeeOther)
}

// ---- JSON API ----

// GET /api/v1/gear/drivers
func (h *GearHandlers) APIDriverSummaries(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := h.service().DriverSummaries(r.Context(), tenant,
		r.URL.Query().Get("from"), r.URL.Query().Get("to"), limit)
	if err != nil {
		gearAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"drivers": rows, "count": len(rows)})
}

// GET /api/v1/gear/drivers/{id}/daily
func (h *GearHandlers) APIDailyUsage(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	rows, err := h.service().DailyUsage(r.Context(), tenant, chi.URLParam(r, "id"),
		r.URL.Query().Get("from"), r.URL.Query().Get("to"), limit, offset)
	if err != nil {
		gearAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"daily": rows, "count": len(rows)})
}

// GET /api/v1/gear/flags
func (h *GearHandlers) APIListFlags(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	q := r.URL.Query()
	for _, key := range []string{"from", "to"} {
		if v := q.Get(key); v != "" {
			if _, err := time.Parse("2006-01-02", v); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": key + " must be YYYY-MM-DD"})
				return
			}
		}
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	rows, total, err := h.service().ListFlags(r.Context(), tenant, gear.FlagFilter{
		Status: q.Get("status"), DriverID: q.Get("driver_id"), VehicleID: q.Get("vehicle_id"),
		FromDate: q.Get("from"), ToDate: q.Get("to"), Limit: limit, Offset: offset,
	})
	if err != nil {
		gearAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"flags": rows, "total": total, "count": len(rows)})
}

// POST /api/v1/gear/flags/{id}/coaching
func (h *GearHandlers) APICoachFlag(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	session, ok := h.getUserFromContext(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var in gear.CoachingInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	in.UserID = session.UserID
	flag, err := h.service().CoachFlag(r.Context(), tenant, chi.URLParam(r, "id"), in)
	if err != nil {
		gearAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, flag)
}

// GET /api/v1/gear/vehicles/{id}/profile
func (h *GearHandlers) APIGetProfile(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	p, err := h.service().GetVehicleProfile(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		gearAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// PUT /api/v1/gear/vehicles/{id}/profile
func (h *GearHandlers) APIUpsertProfile(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var in gear.ProfileInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	p, err := h.service().UpsertVehicleProfile(r.Context(), tenant, chi.URLParam(r, "id"), in)
	if err != nil {
		gearAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// POST /api/v1/gear/shifts - idempotent shift ingest keyed by provider msg id.
func (h *GearHandlers) APIIngestShifts(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var req struct {
		Shifts []gear.ShiftInput `json:"shifts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if len(req.Shifts) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "shifts is required"})
		return
	}
	res, err := h.service().IngestShifts(r.Context(), tenant, req.Shifts)
	if err != nil {
		gearAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// gearAPIError maps domain errors to status codes. Cross-tenant and unknown
// rows are both 404 so the response is not an existence oracle.
func gearAPIError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, gear.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, gear.ErrInvalidInput), errors.Is(err, gear.ErrInvalidTransition):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}
