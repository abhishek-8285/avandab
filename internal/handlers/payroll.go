package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/httpx"
	"transport-app/internal/middleware"
	"transport-app/internal/payroll"
	settlementApp "transport-app/internal/settlement/application"
	"transport-app/internal/shared"
)

// PayrollHandlers serves the driver payroll console: attendance grid, monthly
// tripsheet, salary runs/payslips and budget master. It reuses the settlement
// permissions (settlements:read/write/approve) - no new RBAC resource exists.
type PayrollHandlers struct {
	*App
	svc *payroll.Service
}

// NewPayrollHandlers constructs the payroll handler group.
func NewPayrollHandlers(app *App, svc *payroll.Service) *PayrollHandlers {
	return &PayrollHandlers{App: app, svc: svc}
}

// payrollErrorStatus maps payroll domain errors onto HTTP codes.
func payrollErrorStatus(err error) int {
	switch {
	case errors.Is(err, payroll.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, payroll.ErrInvalidInput):
		return http.StatusBadRequest
	case errors.Is(err, payroll.ErrMakerChecker), errors.Is(err, payroll.ErrIllegalTransition):
		return http.StatusConflict
	case errors.Is(err, settlementApp.ErrPayoutRailDisabled):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func payrollJSONError(w http.ResponseWriter, err error) {
	httpx.JSON(w, payrollErrorStatus(err), map[string]string{"error": err.Error()})
}

// payrollIdentity resolves the tenant and acting user, failing closed.
func (h *PayrollHandlers) payrollIdentity(r *http.Request) (tenantID, userID string, ok bool) {
	tenantID = string(shared.TenantIDFromContext(r.Context()))
	session, hasUser := h.getUserFromContext(r)
	if tenantID == "" || !hasUser || session == nil || session.UserID == "" {
		return "", "", false
	}
	return tenantID, session.UserID, true
}

func (h *PayrollHandlers) serviceOrError(w http.ResponseWriter) bool {
	if h.svc != nil {
		return true
	}
	httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "payroll service unavailable"})
	return false
}

// RegisterAPIRoutes mounts the JSON API under /api/v1/payroll.
func (h *PayrollHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/payroll", func(r chi.Router) {
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "read")).Get("/attendance", h.APIListAttendance)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "write")).Post("/attendance", h.APIMarkAttendance)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "read")).Get("/tripsheet", h.APIGetTripsheet)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "write")).Post("/tripsheet/adjustments", h.APIAddAdjustment)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "read")).Get("/budgets", h.APIListBudgets)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "read")).Get("/budgets/view", h.APIBudgetView)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "write")).Post("/budgets", h.APIUpsertBudget)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "read")).Get("/structures", h.APIGetStructure)
		r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "write")).Put("/structures", h.APIUpsertStructure)
		r.Route("/runs", func(r chi.Router) {
			r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "read")).Get("/", h.APIListRuns)
			r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "write")).Post("/", h.APICreateRun)
			r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "read")).Get("/{id}", h.APIGetRun)
			r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "write")).Post("/{id}/submit", h.APISubmitRun)
			r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "approve")).Post("/{id}/approve", h.APIApproveRun)
			r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "approve")).Post("/{id}/reject", h.APIRejectRun)
			r.With(middleware.RequirePermission(h.AuthSrv, "settlements", "approve")).Post("/{id}/mark-paid", h.APIMarkRunPaid)
		})
	})
}

// Routes mounts the payroll web UI at /payroll.
func (h *PayrollHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "read")).Get("/", h.WebPayrollPage)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "write")).Post("/attendance", h.WebMarkAttendance)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "write")).Post("/tripsheet/adjustments", h.WebAddAdjustment)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "write")).Post("/budgets", h.WebUpsertBudget)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "write")).Post("/structures", h.WebUpsertStructure)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "write")).Post("/runs", h.WebCreateRun)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "read")).Get("/runs/{id}", h.WebRunView)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "write")).Post("/runs/{id}/submit", h.WebSubmitRun)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "approve")).Post("/runs/{id}/approve", h.WebApproveRun)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "approve")).Post("/runs/{id}/reject", h.WebRejectRun)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settlements", "approve")).Post("/runs/{id}/mark-paid", h.WebMarkRunPaid)
}

// ---------------------------------------------------------------------------
// JSON API
// ---------------------------------------------------------------------------

type attendanceBody struct {
	DriverID string `json:"driver_id"`
	Date     string `json:"date"`
	Status   string `json:"status"`
	Source   string `json:"source"`
	Notes    string `json:"notes"`
}

// APIListAttendance serves GET /api/v1/payroll/attendance.
func (h *PayrollHandlers) APIListAttendance(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		period = payroll.DefaultPeriod()
	}
	rows, summary, err := h.svc.Attendance(r.Context(), tenantID, r.URL.Query().Get("driver_id"), period)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"attendance": rows, "summary": summary})
}

// APIMarkAttendance serves POST /api/v1/payroll/attendance.
func (h *PayrollHandlers) APIMarkAttendance(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	var body attendanceBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	att, err := h.svc.MarkAttendance(r.Context(), tenantID, payroll.Attendance{
		DriverID: body.DriverID, Date: body.Date, Status: payroll.AttendanceStatus(body.Status),
		Source: payroll.AttendanceSource(body.Source), Notes: body.Notes, RecordedBy: userID,
	})
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	writeAuditLog(r, h.DB, "payroll.attendance.mark", "driver_attendance", att.ID, map[string]any{
		"driver_id": att.DriverID, "date": att.Date, "status": att.Status,
	})
	httpx.JSON(w, http.StatusOK, att)
}

// APIGetTripsheet serves GET /api/v1/payroll/tripsheet.
func (h *PayrollHandlers) APIGetTripsheet(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		period = payroll.DefaultPeriod()
	}
	ts, err := h.svc.Tripsheet(r.Context(), tenantID, r.URL.Query().Get("driver_id"), period)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, ts)
}

type adjustmentBody struct {
	DriverID string  `json:"driver_id"`
	Period   string  `json:"period"`
	Kind     string  `json:"kind"`
	Amount   float64 `json:"amount"`
	Reason   string  `json:"reason"`
}

// APIAddAdjustment serves POST /api/v1/payroll/tripsheet/adjustments.
func (h *PayrollHandlers) APIAddAdjustment(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	var body adjustmentBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	adj, err := h.svc.AddTripsheetAdjustment(r.Context(), tenantID, body.DriverID, body.Period, body.Kind, body.Reason, body.Amount, userID)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, adj)
}

// APIListBudgets serves GET /api/v1/payroll/budgets.
func (h *PayrollHandlers) APIListBudgets(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		period = payroll.DefaultPeriod()
	}
	budgets, err := h.svc.Budgets(r.Context(), tenantID, period)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"budgets": budgets, "count": len(budgets)})
}

// APIBudgetView serves GET /api/v1/payroll/budgets/view.
func (h *PayrollHandlers) APIBudgetView(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	period := r.URL.Query().Get("period")
	if period == "" {
		period = payroll.DefaultPeriod()
	}
	view, err := h.svc.BudgetView(r.Context(), tenantID, period)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, view)
}

type budgetBody struct {
	Period   string  `json:"period"`
	Category string  `json:"category"`
	Amount   float64 `json:"amount"`
	Notes    string  `json:"notes"`
}

// APIUpsertBudget serves POST /api/v1/payroll/budgets.
func (h *PayrollHandlers) APIUpsertBudget(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	var body budgetBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	b, err := h.svc.UpsertBudget(r.Context(), tenantID, body.Period, body.Category, body.Amount, body.Notes, userID)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, b)
}

// APIGetStructure serves GET /api/v1/payroll/structures?driver_id=.
func (h *PayrollHandlers) APIGetStructure(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	st, err := h.svc.EffectiveStructure(r.Context(), tenantID, r.URL.Query().Get("driver_id"))
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, st)
}

type structureBody struct {
	DriverID      string  `json:"driver_id"`
	BaseMonthly   float64 `json:"base_monthly"`
	PerDay        float64 `json:"per_day"`
	PerKm         float64 `json:"per_km"`
	EffectiveFrom string  `json:"effective_from"`
}

// APIUpsertStructure serves PUT /api/v1/payroll/structures.
func (h *PayrollHandlers) APIUpsertStructure(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	var body structureBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	st, err := h.svc.UpsertStructure(r.Context(), tenantID, body.DriverID, payroll.SalaryStructureInput{
		BaseMonthly: body.BaseMonthly, PerDay: body.PerDay, PerKm: body.PerKm, EffectiveFrom: body.EffectiveFrom,
	}, userID)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, st)
}

// APIListRuns serves GET /api/v1/payroll/runs.
func (h *PayrollHandlers) APIListRuns(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	runs, err := h.svc.ListSalaryRuns(r.Context(), tenantID, r.URL.Query().Get("period"), r.URL.Query().Get("status"))
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"runs": runs, "count": len(runs)})
}

type runBody struct {
	DriverID string `json:"driver_id"`
	Period   string `json:"period"`
}

// APICreateRun serves POST /api/v1/payroll/runs.
func (h *PayrollHandlers) APICreateRun(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	var body runBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.JSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	run, err := h.svc.CreateSalaryRun(r.Context(), tenantID, body.DriverID, body.Period, userID)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, run)
}

// APIGetRun serves GET /api/v1/payroll/runs/{id}.
func (h *PayrollHandlers) APIGetRun(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	run, err := h.svc.GetSalaryRun(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, run)
}

// APISubmitRun serves POST /api/v1/payroll/runs/{id}/submit.
func (h *PayrollHandlers) APISubmitRun(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	run, err := h.svc.SubmitSalaryRun(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, run)
}

// APIApproveRun serves POST /api/v1/payroll/runs/{id}/approve.
func (h *PayrollHandlers) APIApproveRun(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	run, err := h.svc.ApproveSalaryRun(r.Context(), tenantID, chi.URLParam(r, "id"), userID)
	if err != nil {
		if run != nil {
			httpx.JSON(w, payrollErrorStatus(err), map[string]any{"error": err.Error(), "run": run})
			return
		}
		payrollJSONError(w, err)
		return
	}
	writeAuditLog(r, h.DB, "payroll.salary.approve", "payroll_salary_runs", run.ID, map[string]any{
		"driver_id": run.DriverID, "period": run.Period, "net_amount": run.NetAmount,
	})
	httpx.JSON(w, http.StatusOK, run)
}

type rejectBody struct {
	Reason string `json:"reason"`
}

// APIRejectRun serves POST /api/v1/payroll/runs/{id}/reject.
func (h *PayrollHandlers) APIRejectRun(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	var body rejectBody
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body)
	run, err := h.svc.RejectSalaryRun(r.Context(), tenantID, chi.URLParam(r, "id"), userID, body.Reason)
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, run)
}

// APIMarkRunPaid serves POST /api/v1/payroll/runs/{id}/mark-paid.
func (h *PayrollHandlers) APIMarkRunPaid(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if tenantID == "" {
		httpx.JSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	if !h.serviceOrError(w) {
		return
	}
	run, err := h.svc.MarkSalaryRunPaid(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		payrollJSONError(w, err)
		return
	}
	httpx.JSON(w, http.StatusOK, run)
}

// ---------------------------------------------------------------------------
// Web UI
// ---------------------------------------------------------------------------

// attendanceCell is one day of the attendance grid.
type attendanceCell struct {
	Date   string
	Day    int
	Status string
}

func buildAttendanceGrid(period string, rows []payroll.Attendance) []attendanceCell {
	start, _, days, err := payroll.ParsePeriod(period)
	if err != nil {
		return nil
	}
	byDate := make(map[string]string, len(rows))
	for _, row := range rows {
		byDate[row.Date] = string(row.Status)
	}
	cells := make([]attendanceCell, 0, days)
	for d := 1; d <= days; d++ {
		date := start.AddDate(0, 0, d-1).Format(payroll.DateLayout)
		cells = append(cells, attendanceCell{Date: date, Day: d, Status: byDate[date]})
	}
	return cells
}

// WebPayrollPage renders the attendance grid, tripsheet, budgets and runs.
func (h *PayrollHandlers) WebPayrollPage(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	period := r.URL.Query().Get("period")
	if period == "" {
		period = payroll.DefaultPeriod()
	}
	driverID := r.URL.Query().Get("driver_id")

	extra := map[string]interface{}{
		"Period": period, "DriverID": driverID,
		"Error": r.URL.Query().Get("error"), "Success": r.URL.Query().Get("success"),
	}
	if h.svc != nil && tenantID != "" {
		drivers, _ := h.svc.Drivers(r.Context(), tenantID)
		extra["Drivers"] = drivers
		if driverID == "" && len(drivers) > 0 {
			driverID = drivers[0].ID
			extra["DriverID"] = driverID
		}
		if driverID != "" {
			rows, summary, err := h.svc.Attendance(r.Context(), tenantID, driverID, period)
			if err == nil {
				extra["Attendance"] = rows
				extra["Summary"] = summary
				extra["AttendanceGrid"] = buildAttendanceGrid(period, rows)
			}
			if ts, err := h.svc.Tripsheet(r.Context(), tenantID, driverID, period); err == nil {
				extra["Tripsheet"] = ts
			}
			if st, err := h.svc.EffectiveStructure(r.Context(), tenantID, driverID); err == nil {
				extra["Structure"] = st
			}
		}
		extra["Budgets"], _ = h.svc.Budgets(r.Context(), tenantID, period)
		extra["BudgetView"], _ = h.svc.BudgetView(r.Context(), tenantID, period)
		extra["Runs"], _ = h.svc.ListSalaryRuns(r.Context(), tenantID, period, "")
	}
	h.renderPage(w, r, "payroll.html", PageData{Title: "Driver Payroll", User: session, Extra: extra})
}

// WebMarkAttendance saves every non-empty status of the attendance grid.
func (h *PayrollHandlers) WebMarkAttendance(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok || h.svc == nil {
		http.Redirect(w, r, "/payroll?error=unavailable", http.StatusSeeOther)
		return
	}
	driverID := r.FormValue("driver_id")
	period := r.FormValue("period")
	if period == "" {
		period = payroll.DefaultPeriod()
	}
	start, _, days, err := payroll.ParsePeriod(period)
	if err != nil {
		http.Redirect(w, r, "/payroll?error=invalid+period", http.StatusSeeOther)
		return
	}
	for d := 0; d < days; d++ {
		date := start.AddDate(0, 0, d).Format(payroll.DateLayout)
		status := r.FormValue("status_" + date)
		if status == "" {
			continue
		}
		if _, err := h.svc.MarkAttendance(r.Context(), tenantID, payroll.Attendance{
			DriverID: driverID, Date: date, Status: payroll.AttendanceStatus(status),
			Source: payroll.AttendanceSourceManual, RecordedBy: userID,
		}); err != nil {
			http.Redirect(w, r, "/payroll?period="+url.QueryEscape(period)+"&driver_id="+url.QueryEscape(driverID)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, "/payroll?period="+url.QueryEscape(period)+"&driver_id="+url.QueryEscape(driverID)+"&success="+url.QueryEscape("attendance saved"), http.StatusSeeOther)
}

// WebAddAdjustment adds a tripsheet bonus/deduction line.
func (h *PayrollHandlers) WebAddAdjustment(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok || h.svc == nil {
		http.Redirect(w, r, "/payroll?error=unavailable", http.StatusSeeOther)
		return
	}
	period, driverID := r.FormValue("period"), r.FormValue("driver_id")
	amount, _ := parsePayrollFloat(r.FormValue("amount"))
	if _, err := h.svc.AddTripsheetAdjustment(r.Context(), tenantID, driverID, period,
		r.FormValue("kind"), r.FormValue("reason"), amount, userID); err != nil {
		http.Redirect(w, r, "/payroll?period="+url.QueryEscape(period)+"&driver_id="+url.QueryEscape(driverID)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/payroll?period="+url.QueryEscape(period)+"&driver_id="+url.QueryEscape(driverID)+"&success="+url.QueryEscape("adjustment added"), http.StatusSeeOther)
}

// WebUpsertBudget saves one budget line.
func (h *PayrollHandlers) WebUpsertBudget(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok || h.svc == nil {
		http.Redirect(w, r, "/payroll?error=unavailable", http.StatusSeeOther)
		return
	}
	period := r.FormValue("period")
	amount, _ := parsePayrollFloat(r.FormValue("amount"))
	if _, err := h.svc.UpsertBudget(r.Context(), tenantID, period, r.FormValue("category"), amount, r.FormValue("notes"), userID); err != nil {
		http.Redirect(w, r, "/payroll?period="+url.QueryEscape(period)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/payroll?period="+url.QueryEscape(period)+"&success="+url.QueryEscape("budget saved"), http.StatusSeeOther)
}

// WebUpsertStructure saves the driver's salary structure.
func (h *PayrollHandlers) WebUpsertStructure(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok || h.svc == nil {
		http.Redirect(w, r, "/payroll?error=unavailable", http.StatusSeeOther)
		return
	}
	driverID := r.FormValue("driver_id")
	base, _ := parsePayrollFloat(r.FormValue("base_monthly"))
	perDay, _ := parsePayrollFloat(r.FormValue("per_day"))
	perKm, _ := parsePayrollFloat(r.FormValue("per_km"))
	if _, err := h.svc.UpsertStructure(r.Context(), tenantID, driverID, payroll.SalaryStructureInput{
		BaseMonthly: base, PerDay: perDay, PerKm: perKm, EffectiveFrom: r.FormValue("effective_from"),
	}, userID); err != nil {
		http.Redirect(w, r, "/payroll?driver_id="+url.QueryEscape(driverID)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/payroll?driver_id="+url.QueryEscape(driverID)+"&success="+url.QueryEscape("structure saved"), http.StatusSeeOther)
}

// WebCreateRun computes a salary run for one driver and period.
func (h *PayrollHandlers) WebCreateRun(w http.ResponseWriter, r *http.Request) {
	tenantID, userID, ok := h.payrollIdentity(r)
	if !ok || h.svc == nil {
		http.Redirect(w, r, "/payroll?error=unavailable", http.StatusSeeOther)
		return
	}
	period, driverID := r.FormValue("period"), r.FormValue("driver_id")
	run, err := h.svc.CreateSalaryRun(r.Context(), tenantID, driverID, period, userID)
	if err != nil {
		http.Redirect(w, r, "/payroll?period="+url.QueryEscape(period)+"&driver_id="+url.QueryEscape(driverID)+"&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/payroll/runs/"+url.PathEscape(run.ID), http.StatusSeeOther)
}

// WebRunView renders one salary run with its payslip.
func (h *PayrollHandlers) WebRunView(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	var run *payroll.SalaryRun
	if h.svc != nil && tenantID != "" {
		run, _ = h.svc.GetSalaryRun(r.Context(), tenantID, chi.URLParam(r, "id"))
	}
	if run == nil {
		h.renderError(w, http.StatusNotFound, "Salary Run Not Found", "No salary run found with that ID.", session)
		return
	}
	h.renderPage(w, r, "payroll_run_view.html", PageData{
		Title: "Salary Run " + run.Period, User: session,
		Extra: map[string]interface{}{
			"Run": run, "Payslip": run.Payslip(),
			"Error": r.URL.Query().Get("error"), "Success": r.URL.Query().Get("success"),
		},
	})
}

func (h *PayrollHandlers) runActionWeb(action func(tenantID, userID, runID string) (*payroll.SalaryRun, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenantID, userID, ok := h.payrollIdentity(r)
		runID := chi.URLParam(r, "id")
		if !ok || h.svc == nil {
			http.Redirect(w, r, "/payroll?error=unavailable", http.StatusSeeOther)
			return
		}
		if _, err := action(tenantID, userID, runID); err != nil {
			http.Redirect(w, r, "/payroll/runs/"+url.PathEscape(runID)+"?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/payroll/runs/"+url.PathEscape(runID)+"?success=1", http.StatusSeeOther)
	}
}

// WebSubmitRun submits a draft run for approval.
func (h *PayrollHandlers) WebSubmitRun(w http.ResponseWriter, r *http.Request) {
	h.runActionWeb(func(tenantID, _, runID string) (*payroll.SalaryRun, error) {
		return h.svc.SubmitSalaryRun(r.Context(), tenantID, runID)
	})(w, r)
}

// WebApproveRun approves a run (checker) and posts the payout.
func (h *PayrollHandlers) WebApproveRun(w http.ResponseWriter, r *http.Request) {
	h.runActionWeb(func(tenantID, userID, runID string) (*payroll.SalaryRun, error) {
		return h.svc.ApproveSalaryRun(r.Context(), tenantID, runID, userID)
	})(w, r)
}

// WebRejectRun rejects a run (checker).
func (h *PayrollHandlers) WebRejectRun(w http.ResponseWriter, r *http.Request) {
	h.runActionWeb(func(tenantID, userID, runID string) (*payroll.SalaryRun, error) {
		return h.svc.RejectSalaryRun(r.Context(), tenantID, runID, userID, r.FormValue("reason"))
	})(w, r)
}

// WebMarkRunPaid closes a run after the rail settled it.
func (h *PayrollHandlers) WebMarkRunPaid(w http.ResponseWriter, r *http.Request) {
	h.runActionWeb(func(tenantID, _, runID string) (*payroll.SalaryRun, error) {
		return h.svc.MarkSalaryRunPaid(r.Context(), tenantID, runID)
	})(w, r)
}

// parsePayrollFloat parses a rupee form/query value; empty or bad is zero and
// the service's validation rejects what matters.
func parsePayrollFloat(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}
