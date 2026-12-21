package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/coaching"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// CoachingReportHandlers serves the weekly coaching report dashboard, the
// per-driver frozen report view, manual generation and delivery retry.
// No new permissions: reads reuse scorecard:read, actions reuse
// scorecard:update (same split as the scorecard and gear slices).
type CoachingReportHandlers struct {
	*App
}

func NewCoachingReportHandlers(app *App) *CoachingReportHandlers {
	return &CoachingReportHandlers{App: app}
}

// Routes mounts the HTML surfaces at /coaching-reports.
func (h *CoachingReportHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "scorecard", "read")).Get("/", h.Dashboard)
	r.With(middleware.ResourcePermission(h.AuthSrv, "scorecard", "read")).Get("/reports/{id}", h.ReportView)
	r.With(middleware.ResourcePermission(h.AuthSrv, "scorecard", "update")).Post("/generate", h.Generate)
	r.With(middleware.ResourcePermission(h.AuthSrv, "scorecard", "update")).Post("/reports/{id}/retry", h.RetryDelivery)
}

// RegisterAPIRoutes mounts the JSON API under /api/v1/coaching-reports.
func (h *CoachingReportHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/coaching-reports", func(r chi.Router) {
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "read")).Get("/runs", h.APIListRuns)
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "read")).Get("/reports", h.APIListReports)
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "read")).Get("/reports/{id}", h.APIGetReport)
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "update")).Post("/generate", h.APIGenerate)
		r.With(middleware.RequirePermission(h.AuthSrv, "scorecard", "update")).Post("/reports/{id}/retry", h.APIRetryDelivery)
	})
}

func (h *CoachingReportHandlers) service() *coaching.ReportService {
	return coaching.NewReportService(coaching.NewReportRepository(h.DB))
}

// coachingTenant resolves the acting org and fails closed.
func (h *CoachingReportHandlers) coachingTenant(w http.ResponseWriter, r *http.Request, api bool) (string, bool) {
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

// GET /coaching-reports - run history plus the selected week's driver reports.
func (h *CoachingReportHandlers) Dashboard(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	ctx := r.Context()
	svc := h.service()

	weekLabel := strings.TrimSpace(r.URL.Query().Get("week"))
	var weekStart time.Time
	if weekLabel != "" {
		ws, err := svc.WeekStartFromDateForTenant(ctx, tenant, weekLabel)
		if err != nil {
			h.renderError(w, http.StatusBadRequest, "Invalid Week", "week must be YYYY-MM-DD", session)
			return
		}
		weekStart = ws
	}

	runs, runTotal, err := svc.ListRuns(ctx, tenant, 20, 0)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Reports Error", err.Error(), session)
		return
	}
	if weekStart.IsZero() && len(runs) > 0 {
		weekStart = runs[0].WeekStart
	}
	reports, reportTotal, err := svc.ListReports(ctx, tenant, coaching.ReportFilter{WeekStart: weekStart, Limit: 100})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Reports Error", err.Error(), session)
		return
	}

	// Week instants are stored UTC; the UI reads them in the company zone.
	tz := coaching.DefaultTimezone
	if _, _, name, err := svc.WeekStartForTenant(ctx, tenant, time.Now()); err == nil {
		tz = name
	}
	loc := coaching.LoadLocation(tz)
	weekDisplay, weekInput := "", ""
	if !weekStart.IsZero() {
		weekDisplay = weekStart.In(loc).Format("02 Jan 2006")
		weekInput = weekStart.In(loc).Format("2006-01-02")
	}

	h.renderPage(w, r, "coaching_report_dashboard.html", PageData{
		Title: "Coaching Reports",
		User:  session,
		Extra: map[string]interface{}{
			"Runs":        runs,
			"RunTotal":    runTotal,
			"Reports":     reports,
			"ReportTotal": reportTotal,
			"WeekStart":   weekStart,
			"WeekDisplay": weekDisplay,
			"WeekInput":   weekInput,
			"WeekLabel":   weekLabel,
			"Loc":         loc,
		},
	})
}

// GET /coaching-reports/reports/{id} - one driver's frozen report.
func (h *CoachingReportHandlers) ReportView(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	view, err := h.service().GetReport(r.Context(), tenant, chi.URLParam(r, "id"))
	switch {
	case errors.Is(err, coaching.ErrNotFound):
		h.renderError(w, http.StatusNotFound, "Report Not Found", "The coaching report does not exist for this organisation.", session)
		return
	case err != nil:
		h.renderError(w, http.StatusInternalServerError, "Coaching Report Error", err.Error(), session)
		return
	}
	h.renderPage(w, r, "coaching_report_view.html", PageData{
		Title: "Coaching Report - " + view.Snapshot.DriverName,
		User:  session,
		Extra: map[string]interface{}{"Report": view},
	})
}

// POST /coaching-reports/generate - manual weekly generation.
func (h *CoachingReportHandlers) Generate(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, false)
	if !ok {
		return
	}
	session, ok := h.getUserFromContext(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid Form", err.Error(), session)
		return
	}
	_, _, err := h.service().GenerateFromDate(r.Context(), tenant, r.FormValue("week_start"), session.UserID)
	switch {
	case errors.Is(err, coaching.ErrInvalidInput):
		h.renderError(w, http.StatusBadRequest, "Invalid Week", err.Error(), session)
		return
	case err != nil:
		h.renderError(w, http.StatusInternalServerError, "Generate Error", err.Error(), session)
		return
	}
	http.Redirect(w, r, "/coaching-reports/", http.StatusSeeOther)
}

// POST /coaching-reports/reports/{id}/retry - re-queue a failed delivery.
func (h *CoachingReportHandlers) RetryDelivery(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	id := chi.URLParam(r, "id")
	_, err := h.service().RetryDelivery(r.Context(), tenant, id)
	switch {
	case errors.Is(err, coaching.ErrNotFound):
		h.renderError(w, http.StatusNotFound, "Report Not Found", "The coaching report does not exist for this organisation.", session)
		return
	case errors.Is(err, coaching.ErrInvalidTransition), errors.Is(err, coaching.ErrInvalidInput):
		h.renderError(w, http.StatusConflict, "Retry Not Possible", err.Error(), session)
		return
	case err != nil:
		h.renderError(w, http.StatusInternalServerError, "Retry Error", err.Error(), session)
		return
	}
	http.Redirect(w, r, "/coaching-reports/reports/"+id, http.StatusSeeOther)
}

// ---- JSON API ----

// GET /api/v1/coaching-reports/runs
func (h *CoachingReportHandlers) APIListRuns(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, true)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	runs, total, err := h.service().ListRuns(r.Context(), tenant, limit, offset)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs, "total": total, "count": len(runs)})
}

// GET /api/v1/coaching-reports/reports
func (h *CoachingReportHandlers) APIListReports(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, true)
	if !ok {
		return
	}
	q := r.URL.Query()
	svc := h.service()
	var weekStart time.Time
	if v := strings.TrimSpace(q.Get("week_start")); v != "" {
		ws, err := svc.WeekStartFromDateForTenant(r.Context(), tenant, v)
		if err != nil {
			coachingAPIError(w, err)
			return
		}
		weekStart = ws
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	reports, total, err := svc.ListReports(r.Context(), tenant, coaching.ReportFilter{
		WeekStart:      weekStart,
		DriverID:       q.Get("driver_id"),
		DeliveryStatus: coaching.DeliveryStatus(strings.TrimSpace(q.Get("delivery_status"))),
		Limit:          limit,
		Offset:         offset,
	})
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": reports, "total": total, "count": len(reports)})
}

// GET /api/v1/coaching-reports/reports/{id}
func (h *CoachingReportHandlers) APIGetReport(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, true)
	if !ok {
		return
	}
	view, err := h.service().GetReport(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// POST /api/v1/coaching-reports/generate
func (h *CoachingReportHandlers) APIGenerate(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, true)
	if !ok {
		return
	}
	session, ok := h.getUserFromContext(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var in struct {
		WeekStart string `json:"week_start"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
	}
	run, created, err := h.service().GenerateFromDate(r.Context(), tenant, in.WeekStart, session.UserID)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "created": created})
}

// POST /api/v1/coaching-reports/reports/{id}/retry
func (h *CoachingReportHandlers) APIRetryDelivery(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.coachingTenant(w, r, true)
	if !ok {
		return
	}
	rep, err := h.service().RetryDelivery(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// coachingAPIError maps domain errors; cross-tenant and unknown ids are both
// 404 so the API is not an existence oracle.
func coachingAPIError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, coaching.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, coaching.ErrInvalidInput):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, coaching.ErrInvalidTransition):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}
