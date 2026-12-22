package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	alertpipeline "transport-app/internal/alerts/pipeline"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/shared/id"
	"transport-app/internal/tat"
	"transport-app/internal/yard"
)

// YardHandlers serves the yard board, gate operations, slot occupancy and
// weighbridge over HTML and JSON. Yard is facility operations, so it reuses
// the existing facilities:read / facilities:write permissions (migration
// 00145 seeds them for the operator roles).
type YardHandlers struct {
	*App
}

// NewYardHandlers builds the yard handler set.
func NewYardHandlers(app *App) *YardHandlers { return &YardHandlers{App: app} }

func (h *YardHandlers) service() *yard.Service {
	return yard.NewService(yard.NewRepository(h.DB), id.NewUUIDGenerator())
}

// tatService wires the predictor to the canonical alert pipeline when the
// handler app has one. A nil repo leaves the sink off (prediction only).
func (h *YardHandlers) tatService() *tat.Service {
	if h.DB == nil {
		return nil
	}
	svc := tat.NewService(h.DB)
	if h.AlertsRepo != nil {
		svc.WithAlertSink(alertpipeline.NewEngine(h.AlertsRepo, nil, nil))
	}
	return svc
}

// visitTAT forecasts the open visits in one history read. A prediction error
// is logged and drops the forecast, never the board.
func (h *YardHandlers) visitTAT(ctx context.Context, tenantID string, visits []yard.VisitRow) map[string]*tat.Prediction {
	svc := h.tatService()
	if svc == nil || len(visits) == 0 {
		return nil
	}
	in := make([]tat.VisitContext, 0, len(visits))
	for _, v := range visits {
		in = append(in, tat.VisitContext{
			VisitID:     v.ID,
			FacilityID:  v.FacilityID,
			Purpose:     v.Purpose,
			VehicleType: v.VehicleType,
		})
	}
	out, err := svc.PredictVisits(ctx, tenantID, in)
	if err != nil {
		slog.WarnContext(ctx, "yard TAT forecast unavailable", "error", err)
		return nil
	}
	return out
}

// checkTATDeviation compares the closed visit with its prediction and raises a
// deduped detention-style alert. Errors are logged: the gate-out already
// committed and must not be reported as failed.
func (h *YardHandlers) checkTATDeviation(ctx context.Context, tenantID string, v *yard.Visit) {
	if v == nil || v.ExitedAt == nil {
		return
	}
	svc := h.tatService()
	if svc == nil {
		return
	}
	if _, err := svc.CheckDeviation(ctx, tenantID, tat.ClosedVisit{
		VisitID:    v.ID,
		FacilityID: v.FacilityID,
		VehicleID:  v.VehicleID,
		TripID:     derefStr(v.TripID),
		Purpose:    v.Purpose,
		EnteredAt:  v.EnteredAt,
		ExitedAt:   *v.ExitedAt,
	}); err != nil {
		slog.WarnContext(ctx, "yard TAT deviation check failed", "visit_id", v.ID, "error", err)
	}
}

func (h *YardHandlers) sessionUserID(r *http.Request) string {
	if u, ok := h.getUserFromContext(r); ok && u != nil {
		return u.UserID
	}
	return ""
}

// Routes registers the yard web UI under /yard.
func (h *YardHandlers) Routes(r chi.Router) {
	read := middleware.RequirePermission(h.AuthSrv, "facilities", "read")
	write := middleware.RequirePermission(h.AuthSrv, "facilities", "write")

	r.With(read).Get("/", h.WebBoard)
	r.With(write).Post("/gate-in", h.WebGateIn)
	r.With(write).Post("/gate-out", h.WebGateOut)
	r.With(write).Post("/assign", h.WebAssignSlot)
	r.With(write).Post("/release", h.WebReleaseSlot)
	r.With(write).Post("/slots", h.WebCreateSlot)
	r.With(write).Post("/slots/{id}/status", h.WebSetSlotStatus)
	r.With(write).Post("/slots/{id}/delete", h.WebDeleteSlot)
	r.With(write).Post("/weigh", h.WebCreateWeighTicket)
	r.With(write).Post("/weigh/import", h.WebImportWeighTicket)
	r.With(write).Post("/weigh/{id}/complete", h.WebCompleteWeighTicket)
}

// RegisterAPIRoutes mounts the JSON API under /api/v1/yard.
func (h *YardHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/yard", func(r chi.Router) {
		read := middleware.RequirePermission(h.AuthSrv, "facilities", "read")
		write := middleware.RequirePermission(h.AuthSrv, "facilities", "write")

		r.With(read).Get("/board", h.APIBoard)
		r.With(read).Get("/visits", h.APIListVisits)
		r.With(write).Post("/visits", h.APIGateIn)
		r.With(write).Post("/visits/{id}/gate-out", h.APIGateOut)

		r.With(read).Get("/slots", h.APIListSlots)
		r.With(write).Post("/slots", h.APICreateSlot)
		r.With(write).Put("/slots/{id}", h.APIUpdateSlot)
		r.With(write).Delete("/slots/{id}", h.APIDeleteSlot)

		r.With(write).Post("/assignments", h.APIAssignSlot)
		r.With(write).Post("/assignments/{id}/release", h.APIReleaseSlot)

		r.With(read).Get("/weigh-tickets", h.APIListWeighTickets)
		r.With(write).Post("/weigh-tickets", h.APICreateWeighTicket)
		r.With(write).Post("/weigh-tickets/import", h.APIImportWeighTicket)
		r.With(write).Post("/weigh-tickets/{id}/complete", h.APICompleteWeighTicket)
	})
}

// ── web handlers ───────────────────────────────────────────────────────────

// WebBoard renders the live yard board (visits, slot grid, gate log).
func (h *YardHandlers) WebBoard(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	facilityID := strings.TrimSpace(r.URL.Query().Get("facility_id"))

	board, err := h.service().Board(r.Context(), tenantID, facilityID)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Failed to load yard board", err.Error(), user)
		return
	}
	tatByVisit := h.visitTAT(r.Context(), tenantID, board.Visits)

	h.renderPage(w, r, "yard_board.html", PageData{
		Title: "Yard Board",
		User:  user,
		Extra: map[string]interface{}{
			"Board":      board,
			"TAT":        tatByVisit,
			"FacilityID": facilityID,
			"Error":      r.URL.Query().Get("error"),
			"Success":    r.URL.Query().Get("ok"),
		},
	})
}

func (h *YardHandlers) redirectBoard(w http.ResponseWriter, r *http.Request, key, msg string) {
	q := url.Values{}
	if fid := strings.TrimSpace(r.FormValue("facility_id")); fid != "" {
		q.Set("facility_id", fid)
	}
	if msg != "" {
		q.Set(key, msg)
	}
	http.Redirect(w, r, "/yard?"+q.Encode(), http.StatusSeeOther)
}

func (h *YardHandlers) WebGateIn(w http.ResponseWriter, r *http.Request) {
	in := yard.GateInInput{
		FacilityID:     r.PostFormValue("facility_id"),
		VehicleID:      r.PostFormValue("vehicle_id"),
		DriverID:       r.PostFormValue("driver_id"),
		TripID:         r.PostFormValue("trip_id"),
		BookingID:      r.PostFormValue("booking_id"),
		Purpose:        r.PostFormValue("purpose"),
		GatePassNumber: r.PostFormValue("gate_pass_number"),
		GateCode:       r.PostFormValue("gate_code"),
		Notes:          r.PostFormValue("notes"),
	}
	if _, err := h.service().GateIn(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r), in); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Vehicle gated in")
}

func (h *YardHandlers) WebGateOut(w http.ResponseWriter, r *http.Request) {
	visitID := strings.TrimSpace(r.PostFormValue("visit_id"))
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	visit, err := h.service().GateOut(r.Context(), tenantID, h.sessionUserID(r),
		visitID, r.PostFormValue("gate_code"), r.PostFormValue("notes"))
	if err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.checkTATDeviation(r.Context(), tenantID, visit)
	h.redirectBoard(w, r, "ok", "Vehicle gated out")
}

func (h *YardHandlers) WebAssignSlot(w http.ResponseWriter, r *http.Request) {
	if _, err := h.service().AssignSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r),
		strings.TrimSpace(r.PostFormValue("slot_id")), strings.TrimSpace(r.PostFormValue("visit_id"))); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Slot assigned")
}

func (h *YardHandlers) WebReleaseSlot(w http.ResponseWriter, r *http.Request) {
	if _, err := h.service().ReleaseSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())),
		strings.TrimSpace(r.PostFormValue("assignment_id"))); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Slot released")
}

func (h *YardHandlers) WebCreateSlot(w http.ResponseWriter, r *http.Request) {
	maxLen, err := parseFloatField(r, "max_vehicle_length_mm")
	if err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	in := yard.SlotInput{
		FacilityID:         r.PostFormValue("facility_id"),
		SlotCode:           r.PostFormValue("slot_code"),
		Zone:               r.PostFormValue("zone"),
		SlotType:           r.PostFormValue("slot_type"),
		Status:             r.PostFormValue("status"),
		MaxVehicleLengthMM: maxLen,
		Notes:              r.PostFormValue("notes"),
	}
	if _, err := h.service().CreateSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), in); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Slot created")
}

func (h *YardHandlers) WebSetSlotStatus(w http.ResponseWriter, r *http.Request) {
	if _, err := h.service().SetSlotStatus(r.Context(), string(shared.TenantIDFromContext(r.Context())),
		chi.URLParam(r, "id"), r.PostFormValue("status")); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Slot status updated")
}

func (h *YardHandlers) WebDeleteSlot(w http.ResponseWriter, r *http.Request) {
	if err := h.service().DeleteSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), chi.URLParam(r, "id")); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Slot deleted")
}

func (h *YardHandlers) WebCreateWeighTicket(w http.ResponseWriter, r *http.Request) {
	in, err := weighInputFromForm(r)
	if err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	if _, err := h.service().CreateWeighTicket(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r), in); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Weigh ticket captured")
}

func (h *YardHandlers) WebImportWeighTicket(w http.ResponseWriter, r *http.Request) {
	in, err := weighInputFromForm(r)
	if err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	_, created, err := h.service().ImportWeighTicket(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r), in)
	if err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	if created {
		h.redirectBoard(w, r, "ok", "Weigh ticket imported")
		return
	}
	h.redirectBoard(w, r, "ok", "Weigh ticket already imported (no duplicate)")
}

func (h *YardHandlers) WebCompleteWeighTicket(w http.ResponseWriter, r *http.Request) {
	in, err := completeWeighInputFromForm(r)
	if err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	if _, err := h.service().CompleteWeighTicket(r.Context(), string(shared.TenantIDFromContext(r.Context())), chi.URLParam(r, "id"), in); err != nil {
		h.redirectBoard(w, r, "error", err.Error())
		return
	}
	h.redirectBoard(w, r, "ok", "Weigh ticket completed")
}

func parseFloatField(r *http.Request, name string) (*float64, error) {
	raw := strings.TrimSpace(r.PostFormValue(name))
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, fmt.Errorf("%s must be a number", name)
	}
	return &v, nil
}

func weighInputFromForm(r *http.Request) (yard.WeighTicketInput, error) {
	var in yard.WeighTicketInput
	var err error
	in.FacilityID = r.PostFormValue("facility_id")
	in.VisitID = r.PostFormValue("visit_id")
	in.VehicleID = r.PostFormValue("vehicle_id")
	in.TicketNumber = r.PostFormValue("ticket_number")
	in.ExternalRef = r.PostFormValue("external_ref")
	in.UOM = r.PostFormValue("uom")
	in.Notes = r.PostFormValue("notes")
	if in.GrossWeightKg, err = parseFloatField(r, "gross_weight_kg"); err != nil {
		return in, err
	}
	if in.TareWeightKg, err = parseFloatField(r, "tare_weight_kg"); err != nil {
		return in, err
	}
	if in.NetWeightKg, err = parseFloatField(r, "net_weight_kg"); err != nil {
		return in, err
	}
	if in.ToleranceKg, err = parseFloatField(r, "tolerance_kg"); err != nil {
		return in, err
	}
	return in, nil
}

func completeWeighInputFromForm(r *http.Request) (yard.CompleteWeighInput, error) {
	var in yard.CompleteWeighInput
	var err error
	in.Notes = r.PostFormValue("notes")
	if in.GrossWeightKg, err = parseFloatField(r, "gross_weight_kg"); err != nil {
		return in, err
	}
	if in.TareWeightKg, err = parseFloatField(r, "tare_weight_kg"); err != nil {
		return in, err
	}
	if in.NetWeightKg, err = parseFloatField(r, "net_weight_kg"); err != nil {
		return in, err
	}
	if in.ToleranceKg, err = parseFloatField(r, "tolerance_kg"); err != nil {
		return in, err
	}
	return in, nil
}

// ── JSON API ──────────────────────────────────────────────────────────────

func yardJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func yardError(w http.ResponseWriter, code int, msg string) {
	yardJSON(w, code, map[string]string{"error": msg})
}

// yardStatus maps service sentinels to HTTP codes.
func yardStatus(err error) int {
	switch {
	case errors.Is(err, yard.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, yard.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, yard.ErrVehicleAlreadyInYard), errors.Is(err, yard.ErrVisitNotOpen),
		errors.Is(err, yard.ErrSlotNotAvailable), errors.Is(err, yard.ErrSlotOccupied),
		errors.Is(err, yard.ErrVehicleHasSlot), errors.Is(err, yard.ErrSlotInUse),
		errors.Is(err, yard.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, yard.ErrWeighTolerance), errors.Is(err, yard.ErrWeighIncomplete):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}

func yardFail(w http.ResponseWriter, err error) { yardError(w, yardStatus(err), err.Error()) }

func parseLimitOffset(r *http.Request) (int, int) {
	limit := 0
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = l
	}
	offset := 0
	if o, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && o > 0 {
		offset = o
	}
	return limit, offset
}

func (h *YardHandlers) APIBoard(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	board, err := h.service().Board(r.Context(), tenantID, r.URL.Query().Get("facility_id"))
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{
		"board": board,
		"tat":   h.visitTAT(r.Context(), tenantID, board.Visits),
	})
}

func (h *YardHandlers) APIListVisits(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r)
	list, err := h.service().ListVisits(r.Context(), string(shared.TenantIDFromContext(r.Context())), yard.VisitFilter{
		FacilityID: r.URL.Query().Get("facility_id"),
		Status:     strings.ToUpper(r.URL.Query().Get("status")),
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{"visits": list})
}

func (h *YardHandlers) APIGateIn(w http.ResponseWriter, r *http.Request) {
	var in yard.GateInInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	visit, err := h.service().GateIn(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r), in)
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusCreated, map[string]interface{}{"visit": visit})
}

func decodeOptionalJSON(r *http.Request, v interface{}) error {
	err := json.NewDecoder(r.Body).Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (h *YardHandlers) APIGateOut(w http.ResponseWriter, r *http.Request) {
	var in struct {
		GateCode string `json:"gate_code"`
		Notes    string `json:"notes"`
	}
	if err := decodeOptionalJSON(r, &in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	visit, err := h.service().GateOut(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r),
		chi.URLParam(r, "id"), in.GateCode, in.Notes)
	if err != nil {
		yardFail(w, err)
		return
	}
	h.checkTATDeviation(r.Context(), string(shared.TenantIDFromContext(r.Context())), visit)
	yardJSON(w, http.StatusOK, map[string]interface{}{"visit": visit})
}

func (h *YardHandlers) APIListSlots(w http.ResponseWriter, r *http.Request) {
	list, err := h.service().ListSlots(r.Context(), string(shared.TenantIDFromContext(r.Context())), yard.SlotFilter{
		FacilityID: r.URL.Query().Get("facility_id"),
		Status:     strings.ToUpper(r.URL.Query().Get("status")),
		SlotType:   strings.ToUpper(r.URL.Query().Get("slot_type")),
	})
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{"slots": list})
}

func (h *YardHandlers) APICreateSlot(w http.ResponseWriter, r *http.Request) {
	var in yard.SlotInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	slot, err := h.service().CreateSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), in)
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusCreated, map[string]interface{}{"slot": slot})
}

func (h *YardHandlers) APIUpdateSlot(w http.ResponseWriter, r *http.Request) {
	var in yard.SlotUpdate
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	slot, err := h.service().UpdateSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), chi.URLParam(r, "id"), in)
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{"slot": slot})
}

func (h *YardHandlers) APIDeleteSlot(w http.ResponseWriter, r *http.Request) {
	if err := h.service().DeleteSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), chi.URLParam(r, "id")); err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{"deleted": true})
}

func (h *YardHandlers) APIAssignSlot(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SlotID  string `json:"slot_id"`
		VisitID string `json:"visit_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	a, err := h.service().AssignSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r), in.SlotID, in.VisitID)
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusCreated, map[string]interface{}{"assignment": a})
}

func (h *YardHandlers) APIReleaseSlot(w http.ResponseWriter, r *http.Request) {
	a, err := h.service().ReleaseSlot(r.Context(), string(shared.TenantIDFromContext(r.Context())), chi.URLParam(r, "id"))
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{"assignment": a})
}

func (h *YardHandlers) APIListWeighTickets(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r)
	list, err := h.service().ListWeighTickets(r.Context(), string(shared.TenantIDFromContext(r.Context())), yard.WeighFilter{
		FacilityID: r.URL.Query().Get("facility_id"),
		VehicleID:  r.URL.Query().Get("vehicle_id"),
		VisitID:    r.URL.Query().Get("visit_id"),
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{"weigh_tickets": list})
}

func (h *YardHandlers) APICreateWeighTicket(w http.ResponseWriter, r *http.Request) {
	var in yard.WeighTicketInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	ticket, err := h.service().CreateWeighTicket(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r), in)
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusCreated, map[string]interface{}{"weigh_ticket": ticket})
}

func (h *YardHandlers) APIImportWeighTicket(w http.ResponseWriter, r *http.Request) {
	var in yard.WeighTicketInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	ticket, created, err := h.service().ImportWeighTicket(r.Context(), string(shared.TenantIDFromContext(r.Context())), h.sessionUserID(r), in)
	if err != nil {
		yardFail(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	yardJSON(w, code, map[string]interface{}{"weigh_ticket": ticket, "created": created})
}

func (h *YardHandlers) APICompleteWeighTicket(w http.ResponseWriter, r *http.Request) {
	var in yard.CompleteWeighInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		yardError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	ticket, err := h.service().CompleteWeighTicket(r.Context(), string(shared.TenantIDFromContext(r.Context())), chi.URLParam(r, "id"), in)
	if err != nil {
		yardFail(w, err)
		return
	}
	yardJSON(w, http.StatusOK, map[string]interface{}{"weigh_ticket": ticket})
}
