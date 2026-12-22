package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/middleware"
	portsuow "transport-app/internal/shared/ports"

	"transport-app/internal/shared"
	tripapp "transport-app/internal/trip/application"
	"transport-app/internal/trip/domain"
	tripagg "transport-app/internal/trip/domain/aggregate"
)

// rollupRowView pre-formats minor units for the analytics template; Go
// templates only have integer arithmetic helpers.
type rollupRowView struct {
	domain.DailyRollup
	Expense    string
	Toll       string
	Settlement string
	Margin     string
}

func newRollupRowView(d domain.DailyRollup) rollupRowView {
	return rollupRowView{
		DailyRollup: d,
		Expense:     inrMinor(d.ExpenseMinor),
		Toll:        inrMinor(d.TollMinor),
		Settlement:  inrMinor(d.SettlementMinor),
		Margin:      inrMinor(d.MarginMinor),
	}
}

func inrMinor(minor int64) string {
	return fmt.Sprintf("₹%.2f", float64(minor)/100)
}

type rollupTotalsView struct {
	tripapp.RollupTotals
	Expense    string
	Toll       string
	Settlement string
	Margin     string
}

func newRollupTotalsView(t tripapp.RollupTotals) rollupTotalsView {
	return rollupTotalsView{
		RollupTotals: t,
		Expense:      inrMinor(t.ExpenseMinor),
		Toll:         inrMinor(t.TollMinor),
		Settlement:   inrMinor(t.SettlementMinor),
		Margin:       inrMinor(t.MarginMinor),
	}
}

// legInput reads a leg create request from JSON or an HTML form.
type legInput struct {
	RouteID       string
	DepartureTime time.Time
	Remarks       string
	LegType       string
	LegSequence   int
}

func parseLegInput(r *http.Request) (legInput, error) {
	var in legInput
	in.DepartureTime = time.Now()
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var req struct {
			RouteID       string `json:"route_id"`
			DepartureTime string `json:"departure_time"`
			Remarks       string `json:"remarks"`
			LegType       string `json:"leg_type"`
			LegSequence   int    `json:"leg_sequence"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return in, err
		}
		in.RouteID, in.Remarks, in.LegType, in.LegSequence = req.RouteID, req.Remarks, req.LegType, req.LegSequence
		if req.DepartureTime != "" {
			ts, err := time.Parse(time.RFC3339, req.DepartureTime)
			if err != nil {
				return in, fmt.Errorf("departure_time must be RFC3339")
			}
			in.DepartureTime = ts
		}
		return in, nil
	}
	if err := r.ParseForm(); err != nil {
		return in, err
	}
	in.RouteID = r.PostFormValue("route_id")
	in.Remarks = r.PostFormValue("remarks")
	in.LegType = r.PostFormValue("leg_type")
	in.LegSequence, _ = strconv.Atoi(r.PostFormValue("leg_sequence"))
	if raw := r.PostFormValue("departure_time"); raw != "" {
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04"} {
			if ts, err := time.Parse(layout, raw); err == nil {
				in.DepartureTime = ts
				break
			}
		}
	}
	return in, nil
}

// CreateLeg adds a secondary leg under a primary trip. RBAC: trips:create.
func (h *TripHandlers) CreateLeg(w http.ResponseWriter, r *http.Request) {
	h.init()
	parentID := chi.URLParam(r, "id")
	in, err := parseLegInput(r)
	if err != nil {
		h.legError(w, r, parentID, err, http.StatusBadRequest)
		return
	}
	if in.RouteID == "" {
		h.legError(w, r, parentID, fmt.Errorf("route_id is required"), http.StatusBadRequest)
		return
	}
	tripID, err := h.createUC.Execute(r.Context(), tripapp.CreateTripCommand{
		TenantID:      shared.TenantIDFromContext(r.Context()),
		RouteID:       in.RouteID,
		DepartureTime: in.DepartureTime,
		Remarks:       in.Remarks,
		ParentTripID:  &parentID,
		LegType:       in.LegType,
		LegSequence:   in.LegSequence,
	})
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			status = http.StatusNotFound
		}
		h.legError(w, r, parentID, err, status)
		return
	}
	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": string(tripID), "parent_trip_id": parentID})
		return
	}
	redirectLocal(w, r, "/trips/"+parentID)
}

func (h *TripHandlers) legError(w http.ResponseWriter, r *http.Request, parentID string, err error, status int) {
	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	http.Error(w, err.Error(), status)
}

// ListLegs returns a parent's legs as an HTML fragment or JSON. RBAC: trips:read.
func (h *TripHandlers) ListLegs(w http.ResponseWriter, r *http.Request) {
	h.init()
	parentID := chi.URLParam(r, "id")
	// Tenant-scoped parent lookup: another tenant's trip is a 404, never an
	// empty list that confirms the id exists.
	if _, err := h.getUC.Execute(r.Context(), tripapp.GetTripQuery{
		TripID:   tripagg.TripID(parentID),
		TenantID: shared.TenantIDFromContext(r.Context()),
	}); err != nil {
		h.legError(w, r, parentID, fmt.Errorf("trip not found"), http.StatusNotFound)
		return
	}
	legs, err := h.listLegsUC.Execute(r.Context(), tripapp.ListLegsQuery{
		ParentTripID: parentID,
		TenantID:     shared.TenantIDFromContext(r.Context()),
	})
	if err != nil {
		h.legError(w, r, parentID, err, http.StatusInternalServerError)
		return
	}
	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"legs": legs, "total": len(legs)})
		return
	}
	h.renderFragment(w, r, "trip_legs_list.html", map[string]any{
		"Legs":     legs,
		"ParentID": parentID,
	})
}

// defaultRollupRange is the analytics page window: today and the 29 days
// before it.
func defaultRollupRange() (string, string) {
	to := time.Now().Format("2006-01-02")
	from := time.Now().AddDate(0, 0, -29).Format("2006-01-02")
	return from, to
}

func rollupRangeFromRequest(r *http.Request) (string, string) {
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if r.Method == http.MethodPost {
		if from == "" {
			from = r.PostFormValue("from")
		}
		if to == "" {
			to = r.PostFormValue("to")
		}
	}
	if from == "" || to == "" {
		defFrom, defTo := defaultRollupRange()
		if from == "" {
			from = defFrom
		}
		if to == "" {
			to = defTo
		}
	}
	return from, to
}

func (h *TripHandlers) rollupData(r *http.Request) (tripapp.ListRollupsResponse, string, string, error) {
	from, to := rollupRangeFromRequest(r)
	res, err := h.listRollupsUC.Execute(r.Context(), tripapp.ListRollupsQuery{
		TenantID: shared.TenantIDFromContext(r.Context()),
		From:     from,
		To:       to,
	})
	return res, from, to, err
}

// SecondaryJobAnalytics renders the rollup analytics page (JSON on Accept).
// RBAC: trips:read.
func (h *TripHandlers) SecondaryJobAnalytics(w http.ResponseWriter, r *http.Request) {
	h.init()
	session, _ := h.getUserFromContext(r)
	res, from, to, err := h.rollupData(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"from": from, "to": to, "rollups": res.Rollups, "totals": res.Totals,
		})
		return
	}
	rows := make([]rollupRowView, len(res.Rollups))
	for i, row := range res.Rollups {
		rows[i] = newRollupRowView(row)
	}
	h.renderPage(w, r, "secondary_job_analytics.html", PageData{
		Title: "Secondary Job Analytics",
		User:  session,
		Extra: map[string]interface{}{
			"Rollups": rows,
			"Totals":  newRollupTotalsView(res.Totals),
			"From":    from,
			"To":      to,
		},
	})
}

// RefreshSecondaryJobRollup recomputes the requested range. RBAC: trips:update.
func (h *TripHandlers) RefreshSecondaryJobRollup(w http.ResponseWriter, r *http.Request) {
	h.init()
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	from, to := rollupRangeFromRequest(r)
	if err := h.refreshRollupUC.Execute(r.Context(), tripapp.RefreshRollupQuery{
		TenantID: shared.TenantIDFromContext(r.Context()),
		From:     from,
		To:       to,
	}); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "refreshed", "from": from, "to": to})
		return
	}
	redirectLocal(w, r, "/trips/analytics?from="+from+"&to="+to)
}

// initSecondaryJobUseCases wires the secondary-leg use cases; kept here so
// trips.go stays under its line ratchet.
func (h *TripHandlers) initSecondaryJobUseCases(uowImpl portsuow.UnitOfWork) {
	h.listLegsUC = tripapp.NewListLegsUseCase(uowImpl)
	h.refreshRollupUC = tripapp.NewRefreshRollupUseCase(uowImpl)
	h.listRollupsUC = tripapp.NewListRollupsUseCase(uowImpl)
}

// secondaryJobRoutes mounts the rollup analytics endpoints on the trips router.
func (h *TripHandlers) secondaryJobRoutes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "read")).Get("/analytics", h.SecondaryJobAnalytics)
	r.With(middleware.ResourcePermission(h.AuthSrv, "trips", "update")).Post("/analytics/refresh", h.RefreshSecondaryJobRollup)
}
