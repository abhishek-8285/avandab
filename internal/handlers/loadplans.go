package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/loadplan"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// LoadPlanHandlers serves load building: HTML planner pages, JSON twins and
// placement/sequencing actions. RBAC reuses trips read/update.
type LoadPlanHandlers struct {
	*App
	Svc *loadplan.Service
}

// NewLoadPlanHandlers wires the handler group.
func NewLoadPlanHandlers(app *App) *LoadPlanHandlers {
	return &LoadPlanHandlers{App: app}
}

func (h *LoadPlanHandlers) svc() *loadplan.Service {
	if h.Svc == nil {
		h.Svc = loadplan.NewService(h.DB)
	}
	return h.Svc
}

// Routes registers the web and JSON load plan endpoints under /load-plans.
func (h *LoadPlanHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "trips", "read")
	update := middleware.ResourcePermission(h.AuthSrv, "trips", "update")
	apiRead := middleware.RequirePermission(h.AuthSrv, "trips", "read")
	apiUpdate := middleware.RequirePermission(h.AuthSrv, "trips", "update")

	r.With(read).Get("/", h.List)
	r.With(update).Post("/from-trip", h.CreateFromTrip)
	r.With(read).Get("/{id}", h.View)
	r.With(update).Post("/{id}/items", h.AddItem)
	r.With(update).Post("/{id}/items/{itemID}/place", h.PlaceItem)
	r.With(update).Post("/{id}/items/{itemID}/remove", h.RemoveItem)
	r.With(update).Post("/{id}/status", h.Transition)
	r.With(read).Get("/{id}/sequence", h.SequenceJSON)
	r.With(update).Post("/{id}/sequence", h.RecomputeSequence)

	r.With(apiRead).Get("/api/plans", h.ListJSON)
	r.With(apiUpdate).Post("/api/plans/from-trip", h.CreateFromTripJSON)
	r.With(apiRead).Get("/api/plans/{id}", h.ViewJSON)
	r.With(apiUpdate).Post("/api/plans/{id}/items", h.AddItemJSON)
	r.With(apiUpdate).Post("/api/plans/{id}/items/{itemID}/place", h.PlaceItemJSON)
	r.With(apiUpdate).Delete("/api/plans/{id}/items/{itemID}", h.RemoveItemJSON)
	r.With(apiUpdate).Post("/api/plans/{id}/status", h.TransitionJSON)
	r.With(apiRead).Get("/api/plans/{id}/sequence", h.SequenceJSON)
}

func loadPlanTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *LoadPlanHandlers) planError(w http.ResponseWriter, r *http.Request, err error) {
	user, _ := h.getUserFromContext(r)
	if errors.Is(err, loadplan.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Load plan not found", "The load plan does not exist for this organisation.", user)
		return
	}
	h.renderError(w, http.StatusInternalServerError, "Load plan error", err.Error(), user)
}

func (h *LoadPlanHandlers) failTo(w http.ResponseWriter, r *http.Request, base string, err error) {
	if errors.Is(err, loadplan.ErrNotFound) {
		h.planError(w, r, err)
		return
	}
	http.Redirect(w, r, base+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
}

// List renders the plan index with the trip picker.
func (h *LoadPlanHandlers) List(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	tenantID := loadPlanTenant(r)
	plans, err := h.svc().ListPlans(r.Context(), tenantID, loadplan.ListFilter{})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Load plans unavailable", err.Error(), user)
		return
	}
	trips, err := h.svc().ListTrips(r.Context(), tenantID, 50)
	if err != nil {
		trips = nil
	}
	h.renderPage(w, r, "loadplan_list.html", PageData{
		Title:      "Load Plans",
		User:       user,
		FlashError: r.URL.Query().Get("error"),
		Extra: map[string]interface{}{
			"Plans": plans,
			"Trips": trips,
		},
	})
}

// CreateFromTrip opens a plan for the selected trip.
func (h *LoadPlanHandlers) CreateFromTrip(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	createdBy := ""
	if user != nil {
		createdBy = user.UserID
	}
	plan, err := h.svc().CreateFromTrip(r.Context(), loadPlanTenant(r), strings.TrimSpace(r.PostFormValue("trip_id")), createdBy)
	if err != nil {
		h.failTo(w, r, "/load-plans", err)
		return
	}
	http.Redirect(w, r, "/load-plans/"+plan.ID, http.StatusSeeOther)
}

// View renders the planner/editor page.
func (h *LoadPlanHandlers) View(w http.ResponseWriter, r *http.Request) {
	tenantID := loadPlanTenant(r)
	id := chi.URLParam(r, "id")
	plan, err := h.svc().GetPlan(r.Context(), tenantID, id)
	if err != nil {
		h.planError(w, r, err)
		return
	}
	groups, err := h.svc().PreviewSequence(r.Context(), tenantID, id)
	if err != nil {
		h.planError(w, r, err)
		return
	}
	user, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "loadplan_view.html", PageData{
		Title:      "Load Plan " + plan.PlanNumber,
		User:       user,
		FlashError: r.URL.Query().Get("error"),
		Extra:      buildLoadPlanView(plan, groups),
	})
}

// AddItem adds a cargo item (booking, STO or manual).
func (h *LoadPlanHandlers) AddItem(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := h.svc().AddItem(r.Context(), loadPlanTenant(r), id, loadPlanItemInput(r)); err != nil {
		h.failTo(w, r, "/load-plans/"+id, err)
		return
	}
	http.Redirect(w, r, "/load-plans/"+id, http.StatusSeeOther)
}

// PlaceItem moves/rotates/re-levels an item.
func (h *LoadPlanHandlers) PlaceItem(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := h.svc().PlaceItem(r.Context(), loadPlanTenant(r), id, chi.URLParam(r, "itemID"), loadPlanPlacement(r)); err != nil {
		h.failTo(w, r, "/load-plans/"+id, err)
		return
	}
	http.Redirect(w, r, "/load-plans/"+id, http.StatusSeeOther)
}

// RemoveItem deletes an item from the plan.
func (h *LoadPlanHandlers) RemoveItem(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := h.svc().RemoveItem(r.Context(), loadPlanTenant(r), id, chi.URLParam(r, "itemID")); err != nil {
		h.failTo(w, r, "/load-plans/"+id, err)
		return
	}
	http.Redirect(w, r, "/load-plans/"+id, http.StatusSeeOther)
}

// Transition advances the lifecycle from the form's status value.
func (h *LoadPlanHandlers) Transition(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	to, err := loadplan.ParseStatus(r.PostFormValue("status"))
	if err == nil {
		_, err = h.svc().Transition(r.Context(), loadPlanTenant(r), id, to)
	}
	if err != nil {
		h.failTo(w, r, "/load-plans/"+id, err)
		return
	}
	http.Redirect(w, r, "/load-plans/"+id, http.StatusSeeOther)
}

// RecomputeSequence persists the stop-ordered unload sequence.
func (h *LoadPlanHandlers) RecomputeSequence(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := h.svc().Sequence(r.Context(), loadPlanTenant(r), id); err != nil {
		h.failTo(w, r, "/load-plans/"+id, err)
		return
	}
	http.Redirect(w, r, "/load-plans/"+id, http.StatusSeeOther)
}

// SequenceJSON returns the computed unload sequence without persisting it.
func (h *LoadPlanHandlers) SequenceJSON(w http.ResponseWriter, r *http.Request) {
	groups, err := h.svc().PreviewSequence(r.Context(), loadPlanTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	writeLoadPlanJSON(w, http.StatusOK, map[string]interface{}{"groups": groups})
}

// ListJSON is the machine-readable plan index.
func (h *LoadPlanHandlers) ListJSON(w http.ResponseWriter, r *http.Request) {
	plans, err := h.svc().ListPlans(r.Context(), loadPlanTenant(r), loadplan.ListFilter{
		Status: loadplan.Status(strings.TrimSpace(r.URL.Query().Get("status"))),
		TripID: strings.TrimSpace(r.URL.Query().Get("trip_id")),
	})
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	writeLoadPlanJSON(w, http.StatusOK, map[string]interface{}{"plans": plans})
}

// CreateFromTripJSON is the JSON twin of CreateFromTrip.
func (h *LoadPlanHandlers) CreateFromTripJSON(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TripID string `json:"trip_id"`
	}
	if err := decodeLoadPlanJSON(r, &body); err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	createdBy := ""
	if user, ok := h.getUserFromContext(r); ok && user != nil {
		createdBy = user.UserID
	}
	plan, err := h.svc().CreateFromTrip(r.Context(), loadPlanTenant(r), strings.TrimSpace(body.TripID), createdBy)
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	writeLoadPlanJSON(w, http.StatusCreated, plan)
}

// ViewJSON returns one plan with items.
func (h *LoadPlanHandlers) ViewJSON(w http.ResponseWriter, r *http.Request) {
	plan, err := h.svc().GetPlan(r.Context(), loadPlanTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	writeLoadPlanJSON(w, http.StatusOK, plan)
}

// AddItemJSON is the JSON twin of AddItem.
func (h *LoadPlanHandlers) AddItemJSON(w http.ResponseWriter, r *http.Request) {
	var in loadplan.ItemInput
	if err := decodeLoadPlanJSON(r, &in); err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	item, err := h.svc().AddItem(r.Context(), loadPlanTenant(r), chi.URLParam(r, "id"), in)
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	writeLoadPlanJSON(w, http.StatusCreated, item)
}

// PlaceItemJSON is the JSON twin of PlaceItem.
func (h *LoadPlanHandlers) PlaceItemJSON(w http.ResponseWriter, r *http.Request) {
	var pl loadplan.Placement
	if err := decodeLoadPlanJSON(r, &pl); err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	item, err := h.svc().PlaceItem(r.Context(), loadPlanTenant(r), chi.URLParam(r, "id"), chi.URLParam(r, "itemID"), pl)
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	writeLoadPlanJSON(w, http.StatusOK, item)
}

// RemoveItemJSON deletes an item.
func (h *LoadPlanHandlers) RemoveItemJSON(w http.ResponseWriter, r *http.Request) {
	err := h.svc().RemoveItem(r.Context(), loadPlanTenant(r), chi.URLParam(r, "id"), chi.URLParam(r, "itemID"))
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// TransitionJSON advances the lifecycle from a JSON body.
func (h *LoadPlanHandlers) TransitionJSON(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Status string `json:"status"`
	}
	if err := decodeLoadPlanJSON(r, &body); err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	to, err := loadplan.ParseStatus(body.Status)
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	plan, err := h.svc().Transition(r.Context(), loadPlanTenant(r), chi.URLParam(r, "id"), to)
	if err != nil {
		writeLoadPlanJSONError(w, err)
		return
	}
	writeLoadPlanJSON(w, http.StatusOK, plan)
}

func decodeLoadPlanJSON(r *http.Request, dst interface{}) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeLoadPlanJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeLoadPlanJSONError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, loadplan.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, loadplan.ErrLivePlanExists), errors.Is(err, loadplan.ErrInvalidTransition):
		status = http.StatusConflict
	case errors.Is(err, loadplan.ErrCollision), errors.Is(err, loadplan.ErrOutOfBounds),
		errors.Is(err, loadplan.ErrUnsupportedStack), errors.Is(err, loadplan.ErrInvalidRotation),
		errors.Is(err, loadplan.ErrInvalidItem):
		status = http.StatusUnprocessableEntity
	}
	writeLoadPlanJSON(w, status, map[string]string{"error": err.Error()})
}

func formFloat(r *http.Request, key string) float64 {
	v, _ := strconv.ParseFloat(strings.TrimSpace(r.PostFormValue(key)), 64)
	return v
}

func formInt(r *http.Request, key string) int {
	v, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue(key)))
	return v
}

func loadPlanItemInput(r *http.Request) loadplan.ItemInput {
	return loadplan.ItemInput{
		HandlingUnitCode: strings.TrimSpace(r.PostFormValue("handling_unit_code")),
		SourceType:       loadplan.SourceType(strings.ToUpper(strings.TrimSpace(r.PostFormValue("source_type")))),
		SourceBookingID:  strings.TrimSpace(r.PostFormValue("source_booking_id")),
		SourceSTOID:      strings.TrimSpace(r.PostFormValue("source_sto_id")),
		MaterialCode:     strings.TrimSpace(r.PostFormValue("material_code")),
		Description:      strings.TrimSpace(r.PostFormValue("description")),
		LengthMM:         formFloat(r, "length_mm"),
		WidthMM:          formFloat(r, "width_mm"),
		HeightMM:         formFloat(r, "height_mm"),
		WeightKG:         formFloat(r, "weight_kg"),
		Placement:        loadPlanPlacement(r),
	}
}

func loadPlanPlacement(r *http.Request) loadplan.Placement {
	return loadplan.Placement{
		PositionXMM: formFloat(r, "position_x_mm"),
		PositionYMM: formFloat(r, "position_y_mm"),
		PositionZMM: formFloat(r, "position_z_mm"),
		RotationDeg: formInt(r, "rotation_deg"),
		StackLevel:  formInt(r, "stack_level"),
		LengthMM:    formFloat(r, "length_mm"),
		WidthMM:     formFloat(r, "width_mm"),
		HeightMM:    formFloat(r, "height_mm"),
	}
}

// loadPlanItemView carries the precomputed CSS box for the 2D bay grid.
type loadPlanItemView struct {
	Item  loadplan.Item
	Style string
	Label string
}

type loadPlanUtilView struct {
	VolumeM3  float64
	WeightKG  float64
	VolumePct float64
	WeightPct float64
	RawPct    float64
	VolumeBar float64
	WeightBar float64
	Overload  bool
}

// buildLoadPlanView precomputes grid percentages and utilization bars so the
// template stays arithmetic-free.
func buildLoadPlanView(plan *loadplan.Plan, groups []loadplan.SequenceGroup) map[string]interface{} {
	bayL, bayW := 0.0, 0.0
	if plan.BayLengthMM != nil {
		bayL = *plan.BayLengthMM
	}
	if plan.BayWidthMM != nil {
		bayW = *plan.BayWidthMM
	}
	hasBay := bayL > 0 && bayW > 0
	if !hasBay {
		for _, it := range plan.Items {
			fl, fw := it.Footprint()
			bayL = math.Max(bayL, it.PositionXMM+fl)
			bayW = math.Max(bayW, it.PositionYMM+fw)
		}
		if bayL <= 0 {
			bayL = 1000
		}
		if bayW <= 0 {
			bayW = 1000
		}
	}

	items := make([]loadPlanItemView, 0, len(plan.Items))
	for i, it := range plan.Items {
		fl, fw := it.Footprint()
		left := it.PositionXMM / bayL * 100
		top := it.PositionYMM / bayW * 100
		width := fl / bayL * 100
		height := fw / bayW * 100
		opacity := 20 + (i%4)*15
		style := fmt.Sprintf(
			"left:%.3f%%;top:%.3f%%;width:%.3f%%;height:%.3f%%;background:color-mix(in oklab, var(--color-primary) %d%%, transparent);border:1px solid var(--color-primary);",
			left, top, width, height, opacity)
		label := it.HandlingUnitCode
		if label == "" {
			label = it.Description
		}
		if label == "" && len(it.ID) >= 8 {
			label = it.ID[:8]
		}
		items = append(items, loadPlanItemView{Item: it, Style: style, Label: label})
	}

	u := plan.Utilization()
	util := loadPlanUtilView{
		VolumeM3:  u.VolumeM3,
		WeightKG:  u.WeightKG,
		VolumePct: u.VolumePct,
		WeightPct: u.WeightPct,
		RawPct:    u.RawPct,
		VolumeBar: math.Min(100, u.VolumePct),
		WeightBar: math.Min(100, u.WeightPct),
		Overload:  u.Overload,
	}

	return map[string]interface{}{
		"Plan":         plan,
		"Items":        items,
		"Util":         util,
		"Groups":       groups,
		"NextStatuses": loadplan.NextStatuses(plan.Status),
		"HasBay":       hasBay,
		"BayLabel":     fmt.Sprintf("%.0f × %.0f mm", bayL, bayW),
	}
}
