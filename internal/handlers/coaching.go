package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	"transport-app/internal/coaching"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// CoachingHandlers serves coaching delivery: the internal assignment console,
// its JSON API, and the public token landing page (no app install). RBAC reuses
// the existing drivers permissions; no new permission rows are introduced.
type CoachingHandlers struct {
	*App
}

func NewCoachingHandlers(app *App) *CoachingHandlers { return &CoachingHandlers{App: app} }

// service builds the application layer with the durable outbox and the
// configured public origin for delivered links.
func (h *CoachingHandlers) service() *coaching.Service {
	base := ""
	windowDays := 0
	if h.Config != nil {
		base = h.Config.PublicBaseURL
		windowDays = h.Config.CoachingMonitorWindowDays
	}
	return coaching.NewService(coaching.NewSQLRepository(h.DB)).
		WithOutbox(coaching.NewCommOutbox(h.DB)).
		WithPublicBaseURL(base).
		WithMonitorWindowDays(windowDays)
}

// Routes mounts the internal HTML console at /coaching.
func (h *CoachingHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "read")).Get("/", h.List)
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "read")).Get("/assignments/{id}", h.Detail)
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "update")).Post("/assignments", h.CreateAssignment)
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "update")).Post("/assignments/{id}/invitations", h.SendInvitation)
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "update")).Post("/invitations/{id}/revoke", h.RevokeInvitation)
	r.With(middleware.ResourcePermission(h.AuthSrv, "drivers", "update")).Post("/drivers/{id}/consent", h.SetConsent)
	h.libraryRoutes(r)
	h.monitorRoutes(r)
}

// RegisterAPIRoutes mounts the tenant-scoped JSON API under /api/v1/coaching.
func (h *CoachingHandlers) RegisterAPIRoutes(r chi.Router) {
	r.Route("/api/v1/coaching", func(r chi.Router) {
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "read")).Get("/assignments", h.APIListAssignments)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "read")).Get("/assignments/{id}", h.APIGetAssignment)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "read")).Get("/drivers", h.APIListDrivers)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "read")).Get("/modules", h.APIListModules)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "read")).Get("/drivers/{id}/progress", h.APIDriverProgress)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "update")).Post("/assignments", h.APICreateAssignment)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "update")).Post("/assignments/{id}/invitations", h.APISendInvitation)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "update")).Post("/invitations/{id}/revoke", h.APIRevokeInvitation)
		r.With(middleware.RequirePermission(h.AuthSrv, "drivers", "update")).Post("/drivers/{id}/consent", h.APISetConsent)
		h.registerLibraryAPIRoutes(r)
		h.registerMonitorAPIRoutes(r)
	})
}

// PublicRoutes mounts the login-free coaching landing page at /coach/{token}.
// The bearer token is the only credential; links are multi-use until expiry.
func (h *CoachingHandlers) PublicRoutes(r chi.Router) {
	r.Get("/coach/{token}", h.PublicLanding)
	r.Post("/coach/{token}/quiz", h.PublicQuiz)
	r.Post("/coach/{token}/ack", h.PublicAcknowledge)
	r.Post("/coach/{token}/opt-out", h.PublicOptOut)
}

// tenant resolves the acting org; handlers fail closed instead of querying
// with an empty tenant.
func (h *CoachingHandlers) tenant(w http.ResponseWriter, r *http.Request, api bool) (string, bool) {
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

// ---- HTML console ----

// GET /coaching
func (h *CoachingHandlers) List(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	svc := h.service()
	ctx := r.Context()
	if _, _, err := svc.ExpireOverdue(ctx, tenant); err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	assignments, err := svc.ListAssignments(ctx, tenant, coaching.AssignmentFilter{
		Status: r.URL.Query().Get("status"), DriverID: r.URL.Query().Get("driver_id"), Limit: 100,
	})
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	drivers, err := svc.ListDrivers(ctx, tenant)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	modules, err := svc.ListModules(ctx, tenant)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	h.renderPage(w, r, "coaching_assignments.html", PageData{
		Title: "Coaching Delivery",
		User:  session,
		Extra: map[string]interface{}{
			"Assignments": assignments,
			"Drivers":     drivers,
			"Modules":     modules,
			"Status":      r.URL.Query().Get("status"),
		},
	})
}

// GET /coaching/assignments/{id}
func (h *CoachingHandlers) Detail(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	svc := h.service()
	a, err := svc.GetAssignment(r.Context(), tenant, chi.URLParam(r, "id"))
	if errors.Is(err, coaching.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Assignment Not Found", "The coaching assignment does not exist for this organisation.", session)
		return
	}
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	invitations, err := svc.ListInvitations(r.Context(), tenant, a.ID)
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	snap, _ := coaching.ParseSnapshot(a.ContentJSON)
	h.renderPage(w, r, "coaching_assignment_detail.html", PageData{
		Title: "Coaching Assignment",
		User:  session,
		Extra: map[string]interface{}{
			"Assignment":  a,
			"Invitations": invitations,
			"Snapshot":    snap,
			"Progress":    coaching.ProgressOf(*a),
			"WindowDays":  svc.MonitorWindowDays(),
		},
	})
}

// POST /coaching/assignments
func (h *CoachingHandlers) CreateAssignment(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid Form", err.Error(), session)
		return
	}
	in := coaching.AssignInput{
		DriverID:  r.FormValue("driver_id"),
		ModuleID:  r.FormValue("module_id"),
		Source:    r.FormValue("source"),
		CreatedBy: session.UserID,
		DueAt:     parseCoachingDue(r.FormValue("due_at")),
	}
	a, err := h.service().Assign(r.Context(), tenant, in)
	if err != nil {
		h.renderCoachingFormError(w, r, err, session)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Coaching module assigned"))
	http.Redirect(w, r, "/coaching/assignments/"+url.PathEscape(a.ID), http.StatusSeeOther)
}

// POST /coaching/assignments/{id}/invitations
func (h *CoachingHandlers) SendInvitation(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid Form", err.Error(), session)
		return
	}
	id := chi.URLParam(r, "id")
	inv, _, err := h.service().CreateInvitation(r.Context(), tenant, id, r.FormValue("channel"))
	if err != nil {
		h.renderCoachingFormError(w, r, err, session)
		return
	}
	msg := "Invitation sent via " + inv.Channel
	if inv.DeliveryStatus != coaching.DeliverySent {
		msg = "Invitation created but delivery failed: " + inv.LastError
	}
	http.SetCookie(w, flashCookie("flash_success", msg))
	http.Redirect(w, r, "/coaching/assignments/"+url.PathEscape(id), http.StatusSeeOther)
}

// POST /coaching/invitations/{id}/revoke
func (h *CoachingHandlers) RevokeInvitation(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	assignmentID, err := h.service().RevokeInvitation(r.Context(), tenant, chi.URLParam(r, "id"))
	if errors.Is(err, coaching.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Invitation Not Found", "The invitation does not exist for this organisation.", session)
		return
	}
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	http.SetCookie(w, flashCookie("flash_success", "Invitation revoked"))
	http.Redirect(w, r, "/coaching/assignments/"+url.PathEscape(assignmentID), http.StatusSeeOther)
}

// POST /coaching/drivers/{id}/consent
func (h *CoachingHandlers) SetConsent(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, false)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	if err := r.ParseForm(); err != nil {
		h.renderError(w, http.StatusBadRequest, "Invalid Form", err.Error(), session)
		return
	}
	optIn := r.FormValue("opt_in") == "1"
	cancelled, err := h.service().SetOptIn(r.Context(), tenant, chi.URLParam(r, "id"), optIn)
	if errors.Is(err, coaching.ErrNotFound) {
		h.renderError(w, http.StatusNotFound, "Driver Not Found", "The driver does not exist for this organisation.", session)
		return
	}
	if err != nil {
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), session)
		return
	}
	msg := "Driver consent recorded"
	if !optIn {
		msg = fmt.Sprintf("Driver opted out; %d open assignment(s) cancelled", cancelled)
	}
	http.SetCookie(w, flashCookie("flash_success", msg))
	http.Redirect(w, r, "/coaching/", http.StatusSeeOther)
}

// renderCoachingFormError maps domain errors to the right status instead of a
// blanket 500. Cross-tenant rows are 404 like everywhere else.
func (h *CoachingHandlers) renderCoachingFormError(w http.ResponseWriter, r *http.Request, err error, user *auth.SessionData) {
	switch {
	case errors.Is(err, coaching.ErrNotFound):
		h.renderError(w, http.StatusNotFound, "Not Found", "The requested coaching record does not exist for this organisation.", user)
	case errors.Is(err, coaching.ErrAlreadyOpen), errors.Is(err, coaching.ErrAssignmentClosed),
		errors.Is(err, coaching.ErrConsentRequired), errors.Is(err, coaching.ErrInvalidInput):
		h.renderError(w, http.StatusBadRequest, "Coaching Request Rejected", err.Error(), user)
	default:
		h.renderError(w, http.StatusInternalServerError, "Coaching Error", err.Error(), user)
	}
}

// ---- JSON API ----

// GET /api/v1/coaching/assignments
func (h *CoachingHandlers) APIListAssignments(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	rows, err := h.service().ListAssignments(r.Context(), tenant, coaching.AssignmentFilter{
		Status: q.Get("status"), DriverID: q.Get("driver_id"), ModuleID: q.Get("module_id"),
		Limit: limit, Offset: offset,
	})
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assignments": rows, "count": len(rows)})
}

// GET /api/v1/coaching/assignments/{id}
func (h *CoachingHandlers) APIGetAssignment(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	a, err := h.service().GetAssignment(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// GET /api/v1/coaching/drivers
func (h *CoachingHandlers) APIListDrivers(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	rows, err := h.service().ListDrivers(r.Context(), tenant)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"drivers": rows, "count": len(rows)})
}

// GET /api/v1/coaching/modules
func (h *CoachingHandlers) APIListModules(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	rows, err := h.service().ListModules(r.Context(), tenant)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"modules": rows, "count": len(rows)})
}

// GET /api/v1/coaching/drivers/{id}/progress
func (h *CoachingHandlers) APIDriverProgress(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	rows, err := h.service().DriverProgress(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"progress": rows, "count": len(rows)})
}

type coachingAssignRequest struct {
	DriverID string     `json:"driver_id"`
	ModuleID string     `json:"module_id"`
	Source   string     `json:"source"`
	DueAt    *time.Time `json:"due_at"`
}

// POST /api/v1/coaching/assignments
func (h *CoachingHandlers) APICreateAssignment(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	session, ok := h.getUserFromContext(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var in coachingAssignRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	a, err := h.service().Assign(r.Context(), tenant, coaching.AssignInput{
		DriverID: in.DriverID, ModuleID: in.ModuleID, Source: in.Source,
		CreatedBy: session.UserID, DueAt: in.DueAt,
	})
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

type coachingInvitationRequest struct {
	Channel string `json:"channel"`
}

// POST /api/v1/coaching/assignments/{id}/invitations
func (h *CoachingHandlers) APISendInvitation(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var in coachingInvitationRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	inv, _, err := h.service().CreateInvitation(r.Context(), tenant, chi.URLParam(r, "id"), in.Channel)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, inv)
}

// POST /api/v1/coaching/invitations/{id}/revoke
func (h *CoachingHandlers) APIRevokeInvitation(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	assignmentID, err := h.service().RevokeInvitation(r.Context(), tenant, chi.URLParam(r, "id"))
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked", "assignment_id": assignmentID})
}

type coachingConsentRequest struct {
	OptIn bool `json:"opt_in"`
}

// POST /api/v1/coaching/drivers/{id}/consent
func (h *CoachingHandlers) APISetConsent(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r, true)
	if !ok {
		return
	}
	var in coachingConsentRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	cancelled, err := h.service().SetOptIn(r.Context(), tenant, chi.URLParam(r, "id"), in.OptIn)
	if err != nil {
		coachingAPIError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"opt_in": in.OptIn, "cancelled": cancelled})
}

// coachingAPIError maps domain errors to status codes. Cross-tenant and
// unknown rows are both 404 so the response is not an existence oracle.
func coachingAPIError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, coaching.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, coaching.ErrAlreadyOpen), errors.Is(err, coaching.ErrAssignmentClosed),
		errors.Is(err, coaching.ErrConsentRequired), errors.Is(err, coaching.ErrInvalidInput),
		errors.Is(err, coaching.ErrDuplicate):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, coaching.ErrInvalidTransition):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
	}
}

// ---- public landing ----

type coachingPublicPage struct {
	Token     string
	Landing   *coaching.Landing
	Snapshot  *coaching.Snapshot
	Steps     []coachingPublicStep
	Error     string
	Success   string
	QuizScore *int
	ExpiresAt time.Time
	OptedOut  bool
	CanQuiz   bool
	CanAck    bool
}

type coachingPublicStep struct {
	Index    int
	Type     string
	Title    string
	Body     string
	MediaURL string
	Question string
	Options  []coachingPublicOption
}

type coachingPublicOption struct {
	Value int
	Text  string
}

func newCoachingPublicPage(token string, l *coaching.Landing) *coachingPublicPage {
	p := &coachingPublicPage{Token: token, Landing: l, Snapshot: l.Snapshot}
	if l.Invitation != nil {
		p.ExpiresAt = l.Invitation.ExpiresAt
	}
	p.QuizScore = l.Assignment.QuizScore
	p.CanQuiz = !l.ReadOnly
	p.CanAck = l.Snapshot.AcknowledgementRequired && l.Assignment.Status == coaching.StatusCompleted
	for i, step := range l.Snapshot.Steps {
		view := coachingPublicStep{Index: i, Type: step.Type, Title: step.Title, Body: step.Body,
			MediaURL: step.MediaURL, Question: step.Question}
		for j, opt := range step.Options {
			view.Options = append(view.Options, coachingPublicOption{Value: j, Text: opt})
		}
		p.Steps = append(p.Steps, view)
	}
	return p
}

// GET /coach/{token}
func (h *CoachingHandlers) PublicLanding(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	l, err := h.service().Redeem(r.Context(), token)
	if err != nil {
		h.renderPublicError(w, r, token, err)
		return
	}
	h.renderPublic(w, r, newCoachingPublicPage(token, l))
}

// POST /coach/{token}/quiz
func (h *CoachingHandlers) PublicQuiz(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	if err := r.ParseForm(); err != nil {
		h.renderPublicError(w, r, token, coaching.ErrInvalidInput)
		return
	}
	l, err := h.service().Redeem(r.Context(), token)
	if err != nil {
		h.renderPublicError(w, r, token, err)
		return
	}
	answers := map[int]int{}
	for _, q := range l.Snapshot.QuizSteps() {
		if v := r.FormValue(fmt.Sprintf("q_%d", q.StepIndex)); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				answers[q.StepIndex] = n
			}
		}
	}
	res, err := h.service().SubmitQuiz(r.Context(), token, answers)
	if err != nil {
		h.renderPublicError(w, r, token, err)
		return
	}
	page := newCoachingPublicPage(token, l)
	page.QuizScore = &res.Score
	if !res.Passed {
		page.Error = fmt.Sprintf("Score %d%% — you need %d%% to pass. Review the module and try again.", res.Score, res.Threshold)
		h.renderPublic(w, r, page)
		return
	}
	page.Success = fmt.Sprintf("Quiz passed with %d%%.", res.Score)
	http.Redirect(w, r, "/coach/"+url.PathEscape(token), http.StatusSeeOther)
}

// POST /coach/{token}/ack
func (h *CoachingHandlers) PublicAcknowledge(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	if err := h.service().Acknowledge(r.Context(), token); err != nil {
		h.renderPublicError(w, r, token, err)
		return
	}
	http.Redirect(w, r, "/coach/"+url.PathEscape(token), http.StatusSeeOther)
}

// POST /coach/{token}/opt-out
func (h *CoachingHandlers) PublicOptOut(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	if _, err := h.service().OptOutByToken(r.Context(), token); err != nil {
		h.renderPublicError(w, r, token, err)
		return
	}
	h.renderPublic(w, r, &coachingPublicPage{
		Token:    token,
		OptedOut: true,
		Success:  "You have opted out of coaching messages. No further reminders will be sent.",
	})
}

func (h *CoachingHandlers) renderPublicError(w http.ResponseWriter, r *http.Request, token string, err error) {
	page := &coachingPublicPage{Token: token}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, coaching.ErrNotFound):
		status = http.StatusNotFound
		page.Error = "This coaching link is not valid."
	case errors.Is(err, coaching.ErrTokenExpired):
		status = http.StatusGone
		page.Error = "This coaching link has expired. Ask your fleet manager for a new one."
	case errors.Is(err, coaching.ErrTokenRevoked):
		status = http.StatusGone
		page.Error = "This coaching link has been revoked. Ask your fleet manager for a new one."
	case errors.Is(err, coaching.ErrAssignmentClosed):
		status = http.StatusGone
		page.Error = "This coaching assignment is closed."
	case errors.Is(err, coaching.ErrAcknowledgement):
		status = http.StatusBadRequest
		page.Error = "Finish the quiz before acknowledging."
	case errors.Is(err, coaching.ErrInvalidInput):
		status = http.StatusBadRequest
		page.Error = "The request was not valid."
	default:
		page.Error = "The coaching page could not be loaded. Try again later."
	}
	h.renderPublicWithStatus(w, r, page, status)
}

func (h *CoachingHandlers) renderPublic(w http.ResponseWriter, r *http.Request, page *coachingPublicPage) {
	h.renderPublicWithStatus(w, r, page, http.StatusOK)
}

func (h *CoachingHandlers) renderPublicWithStatus(w http.ResponseWriter, r *http.Request, page *coachingPublicPage, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	tmpl := h.templatesFor(r).Lookup("coaching_public.html")
	if tmpl == nil {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	if err := tmpl.Execute(w, page); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

// parseCoachingDue accepts the datetime-local/date values the console sends.
// An unparseable value is treated as no due date rather than silently now.
func parseCoachingDue(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	for _, layout := range []string{"2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}
