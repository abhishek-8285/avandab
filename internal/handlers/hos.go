package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	"transport-app/internal/fuel"
	"transport-app/internal/hos"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// HOSHandlers serves the hours-of-service board and its JSON API. It reuses
// the drivers RBAC resource: HOS is a driver-master concern, not a new module.
type HOSHandlers struct {
	*App
	svc *hos.Service
}

// NewHOSHandlers wires the HOS service over the application database.
func NewHOSHandlers(app *App) *HOSHandlers {
	return &HOSHandlers{App: app, svc: hos.NewService(app.DB, fuel.NewConfigReader(app.DB))}
}

// Run derives duty status from telemetry for every active tenant until ctx
// ends. Wired by the server as a leader-elected background job.
func (h *HOSHandlers) Run(ctx context.Context) { h.svc.Run(ctx) }

// Routes mounts the HTML board at /hos.
func (h *HOSHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "drivers", "read")
	write := middleware.ResourcePermission(h.AuthSrv, "drivers", "update")
	r.With(read).Get("/", h.Board)
	r.With(write).Post("/status", h.SetStatus)
}

// RegisterAPIRoutes mounts the JSON API under /api/v1/hos.
func (h *HOSHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/hos", func(r chi.Router) {
		read := middleware.RequirePermission(h.AuthSrv, "drivers", "read")
		write := middleware.RequirePermission(h.AuthSrv, "drivers", "update")
		r.With(read).Get("/board", h.APIBoard)
		r.With(read).Get("/violations", h.APIListViolations)
		r.With(read).Get("/drivers/{id}", h.APIDriver)
		r.With(write).Post("/drivers/{id}/status", h.APISetStatus)
	})
}

// hosTenant resolves the acting org and fails closed.
func (h *HOSHandlers) hosTenant(w http.ResponseWriter, r *http.Request, api bool) (string, bool) {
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

type hosDriverView struct {
	DriverID       string
	Code           string
	Name           string
	Status         string
	StatusLabel    string
	Source         string
	Since          string
	RemainingBreak string
	RemainingDaily string
	RemainingWeek  string
	RestDue        string
	OpenViolations int
	Badge          string
}

type hosViolationView struct {
	ID            string
	DriverID      string
	Rule          string
	RuleLabel     string
	Severity      string
	Detail        string
	DetectedAt    string
	Status        string
	SeverityBadge string
}

func hm(d time.Duration) string {
	if d <= 0 {
		return "0m"
	}
	d = d.Truncate(time.Minute)
	hours := int(d / time.Hour)
	mins := int((d % time.Hour) / time.Minute)
	if hours > 0 {
		return strconv.Itoa(hours) + "h " + strconv.Itoa(mins) + "m"
	}
	return strconv.Itoa(mins) + "m"
}

func dutyBadge(s hos.DutyStatus) string {
	switch s {
	case hos.StatusDriving:
		return "badge-warning"
	case hos.StatusOnDutyNotDriving:
		return "badge-info"
	case hos.StatusSleeper:
		return "badge-accent"
	default:
		return "badge-neutral"
	}
}

func severityBadge(s string) string {
	switch s {
	case "high":
		return "badge-alert"
	case "medium":
		return "badge-warning"
	default:
		return "badge-neutral"
	}
}

// GET /hos - board per driver plus the open violations list.
func (h *HOSHandlers) Board(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.hosTenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	board, err := h.svc.Board(r.Context(), tenant, time.Now().UTC())
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "HOS Board Error", err.Error(), session)
		return
	}
	drivers := make([]hosDriverView, 0, len(board.Drivers))
	for _, d := range board.Drivers {
		drivers = append(drivers, hosDriverView{
			DriverID: d.DriverID, Code: d.Code, Name: d.Name,
			Status: string(d.Status), StatusLabel: d.StatusLabel, Source: string(d.Source),
			Since:          d.Since.Format("02 Jan 15:04"),
			RemainingBreak: hm(d.RemainingBreak),
			RemainingDaily: hm(d.RemainingDaily),
			RemainingWeek:  hm(d.RemainingWeek),
			RestDue:        hm(d.RestDueIn),
			OpenViolations: d.OpenViolations,
			Badge:          dutyBadge(d.Status),
		})
	}
	violations := make([]hosViolationView, 0, len(board.Violations))
	for _, v := range board.Violations {
		violations = append(violations, hosViolationView{
			ID: v.ID, DriverID: v.DriverID, Rule: v.Rule, RuleLabel: hos.RuleLabel(v.Rule),
			Severity: v.Severity, Detail: v.Detail, Status: v.Status,
			DetectedAt:    v.DetectedAt.Format("02 Jan 15:04"),
			SeverityBadge: severityBadge(v.Severity),
		})
	}
	h.renderPage(w, r, "hos_board.html", PageData{
		Title: "Hours of Service",
		User:  session,
		Extra: map[string]interface{}{
			"Drivers":          drivers,
			"Violations":       violations,
			"Statuses":         []string{"off_duty", "sleeper", "driving", "on_duty_not_driving"},
			"Rules":            board.Rules,
			"Now":              board.Now,
			"RuleBreakAfter":   hm(board.Rules.BreakAfterDrive),
			"RuleBreak":        hm(board.Rules.BreakDuration),
			"RuleDailyDrive":   hm(board.Rules.DailyDriveLimit),
			"RuleDailyRest":    hm(board.Rules.DailyRest),
			"RuleDailyWindow":  hm(board.Rules.DailyWindow),
			"RuleWeekly":       hm(board.Rules.WeeklyDriveLimit),
			"RuleWeeklyWindow": hm(board.Rules.WeeklyWindow),
		},
	})
}

// POST /hos/status - manual/app duty-status change from the board form.
func (h *HOSHandlers) SetStatus(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.hosTenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid Form", err.Error(), session)
		return
	}
	actor := ""
	if session != nil {
		actor = session.UserID
	}
	source := hos.Source(strings.TrimSpace(r.FormValue("source")))
	if source == "" {
		source = hos.SourceApp
	}
	_, _, err := h.svc.SetDutyStatus(r.Context(), tenant, r.FormValue("driver_id"),
		hos.DutyStatus(r.FormValue("status")), source, time.Now().UTC(), actor, r.FormValue("note"))
	if err != nil {
		h.renderHOSError(w, err, session)
		return
	}
	http.Redirect(w, r, "/hos", http.StatusSeeOther)
}

// GET /api/v1/hos/board
func (h *HOSHandlers) APIBoard(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.hosTenant(w, r, true)
	if !ok {
		return
	}
	board, err := h.svc.Board(r.Context(), tenant, time.Now().UTC())
	if err != nil {
		h.renderHOSAPIError(w, err)
		return
	}
	drivers := make([]map[string]any, 0, len(board.Drivers))
	for _, d := range board.Drivers {
		drivers = append(drivers, map[string]any{
			"driver_id": d.DriverID, "code": d.Code, "name": d.Name,
			"status": string(d.Status), "source": string(d.Source),
			"since": d.Since, "remaining_break_seconds": int64(d.RemainingBreak.Seconds()),
			"remaining_daily_seconds":  int64(d.RemainingDaily.Seconds()),
			"remaining_weekly_seconds": int64(d.RemainingWeek.Seconds()),
			"rest_due_seconds":         int64(d.RestDueIn.Seconds()),
			"open_violations":          d.OpenViolations,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"drivers": drivers, "violations": board.Violations,
		"rules": map[string]any{
			"break_after_drive":   board.Rules.BreakAfterDrive.String(),
			"break_duration":      board.Rules.BreakDuration.String(),
			"daily_drive_limit":   board.Rules.DailyDriveLimit.String(),
			"daily_rest":          board.Rules.DailyRest.String(),
			"daily_window":        board.Rules.DailyWindow.String(),
			"weekly_drive_limit":  board.Rules.WeeklyDriveLimit.String(),
			"weekly_window":       board.Rules.WeeklyWindow.String(),
			"legal_certification": false,
		},
		"now": board.Now,
	})
}

// GET /api/v1/hos/violations?status=&limit=
func (h *HOSHandlers) APIListViolations(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.hosTenant(w, r, true)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := h.svc.ListViolations(r.Context(), tenant, strings.TrimSpace(r.URL.Query().Get("status")), limit)
	if err != nil {
		h.renderHOSAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"violations": list, "count": len(list)})
}

// GET /api/v1/hos/drivers/{id}
func (h *HOSHandlers) APIDriver(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.hosTenant(w, r, true)
	if !ok {
		return
	}
	proj, err := h.svc.DriverProjection(r.Context(), tenant, chi.URLParam(r, "id"), time.Now().UTC())
	if err != nil {
		h.renderHOSAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, proj)
}

// POST /api/v1/hos/drivers/{id}/status
func (h *HOSHandlers) APISetStatus(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.hosTenant(w, r, true)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	actor := ""
	if session != nil {
		actor = session.UserID
	}
	var in struct {
		Status    string `json:"status"`
		Source    string `json:"source"`
		StartedAt string `json:"started_at"`
		Note      string `json:"note"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
			return
		}
	}
	at := time.Now().UTC()
	if in.StartedAt != "" {
		parsed, err := time.Parse(time.RFC3339, in.StartedAt)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "started_at must be RFC3339"})
			return
		}
		at = parsed
	}
	source := hos.Source(in.Source)
	if source == "" {
		source = hos.SourceApp
	}
	rec, created, err := h.svc.SetDutyStatus(r.Context(), tenant, chi.URLParam(r, "id"),
		hos.DutyStatus(in.Status), source, at, actor, in.Note)
	if err != nil {
		h.renderHOSAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"record": rec, "created": created})
}

func (h *HOSHandlers) renderHOSError(w http.ResponseWriter, err error, session *auth.SessionData) {
	status := http.StatusInternalServerError
	title := "HOS Error"
	switch {
	case errors.Is(err, hos.ErrDriverNotFound):
		status, title = http.StatusNotFound, "Driver Not Found"
	case errors.Is(err, hos.ErrInvalidStatus), errors.Is(err, hos.ErrInvalidSource):
		status, title = http.StatusBadRequest, "Invalid Duty Status"
	case errors.Is(err, hos.ErrBackdated):
		status, title = http.StatusConflict, "Backdated Status"
	default:
		var ve *hos.ValidationError
		if errors.As(err, &ve) {
			status, title = http.StatusBadRequest, "Invalid Input"
		}
	}
	h.renderError(w, status, title, err.Error(), session)
}

func (h *HOSHandlers) renderHOSAPIError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, hos.ErrDriverNotFound):
		status = http.StatusNotFound
	case errors.Is(err, hos.ErrInvalidStatus), errors.Is(err, hos.ErrInvalidSource):
		status = http.StatusBadRequest
	case errors.Is(err, hos.ErrBackdated):
		status = http.StatusConflict
	default:
		var ve *hos.ValidationError
		if errors.As(err, &ve) {
			status = http.StatusBadRequest
		}
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
