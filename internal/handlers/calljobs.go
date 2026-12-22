package handlers

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/calljobs"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// CallJobsHandlers serves the AI dispatch caller queue and the provider
// callback. Reuses the existing dispatch RBAC (read/create/update).
type CallJobsHandlers struct {
	*App
	Svc *calljobs.Service
}

func NewCallJobsHandlers(app *App) *CallJobsHandlers {
	h := &CallJobsHandlers{App: app}
	provider := calljobs.NewTwilioProvider(calljobs.TwilioConfig{})
	twimlURL := ""
	if app.Config != nil {
		provider = calljobs.NewTwilioProvider(calljobs.TwilioConfig{
			AccountSID: app.Config.Notify.SMSTwilioAccountSID,
			AuthToken:  app.Config.Notify.SMSTwilioAuthToken,
			FromNumber: app.Config.Notify.SMSTwilioFromNumber,
			Endpoint:   app.Config.Notify.SMSTwilioEndpoint,
		})
		twimlURL = strings.TrimRight(app.Config.PublicBaseURL, "/") + "/api/v1/call-jobs/webhook/twilio"
	}
	h.Svc = calljobs.NewService(app.DB, calljobs.Options{Provider: provider, TwiMLURL: twimlURL})
	return h
}

func (h *CallJobsHandlers) svc() *calljobs.Service { return h.Svc }

// Routes mounts the authenticated call queue UI and JSON twins.
func (h *CallJobsHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "dispatch", "read")
	create := middleware.ResourcePermission(h.AuthSrv, "dispatch", "create")
	update := middleware.ResourcePermission(h.AuthSrv, "dispatch", "update")

	r.With(read).Get("/", h.Queue)
	r.With(read).Get("/api/jobs", h.QueueJSON)
	r.With(read).Get("/{id}", h.Detail)
	r.With(read).Get("/api/jobs/{id}", h.DetailJSON)
	r.With(create).Post("/", h.CreateFromOffer)
	r.With(create).Post("/from-alert", h.CreateFromAlert)
	r.With(create).Post("/{id}/dial", h.Dial)
	r.With(update).Post("/{id}/cancel", h.Cancel)
}

func callJobTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func callJobFilter(r *http.Request) calljobs.ListFilter {
	return calljobs.ListFilter{Status: strings.TrimSpace(r.URL.Query().Get("status"))}
}

// Queue renders the call queue.
func (h *CallJobsHandlers) Queue(w http.ResponseWriter, r *http.Request) {
	tenantID := callJobTenant(r)
	user, _ := h.getUserFromContext(r)
	filter := callJobFilter(r)
	jobs, err := h.svc().List(r.Context(), tenantID, filter)
	if err != nil {
		http.Error(w, "failed to load call queue", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "call_jobs.html", PageData{
		Title: "Dispatch Calls",
		User:  user,
		Extra: map[string]interface{}{
			"Jobs":   jobs,
			"Status": filter.Status,
			"Flash":  r.URL.Query().Get("flash"),
			"Error":  r.URL.Query().Get("error"),
		},
	})
}

// QueueJSON is the machine-readable call queue.
func (h *CallJobsHandlers) QueueJSON(w http.ResponseWriter, r *http.Request) {
	jobs, err := h.svc().List(r.Context(), callJobTenant(r), callJobFilter(r))
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load call queue"})
		return
	}
	if jobs == nil {
		jobs = []calljobs.Job{}
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"jobs": jobs, "total": len(jobs)})
}

// Detail renders one job with its attempt timeline.
func (h *CallJobsHandlers) Detail(w http.ResponseWriter, r *http.Request) {
	user, _ := h.getUserFromContext(r)
	detail, err := h.svc().Detail(r.Context(), callJobTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.callJobError(w, r, err)
		return
	}
	h.renderPage(w, r, "call_job_detail.html", PageData{
		Title: "Call " + detail.Job.ID,
		User:  user,
		Extra: map[string]interface{}{
			"Detail": detail,
			"Flash":  r.URL.Query().Get("flash"),
			"Error":  r.URL.Query().Get("error"),
		},
	})
}

// DetailJSON is the machine-readable job detail.
func (h *CallJobsHandlers) DetailJSON(w http.ResponseWriter, r *http.Request) {
	detail, err := h.svc().Detail(r.Context(), callJobTenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.callJobError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, detail)
}

// CreateFromOffer queues a call for a dispatch offer (manual phone optional).
func (h *CallJobsHandlers) CreateFromOffer(w http.ResponseWriter, r *http.Request) {
	job, err := h.svc().CreateFromOffer(r.Context(), calljobs.CreateFromOfferInput{
		TenantID:      callJobTenant(r),
		OfferID:       r.PostFormValue("offer_id"),
		ManualPhone:   r.PostFormValue("phone"),
		RecipientName: r.PostFormValue("recipient_name"),
	})
	if err != nil {
		h.callJobActionError(w, r, err)
		return
	}
	h.redirectToJob(w, r, job.ID, "call queued")
}

// CreateFromAlert queues an IVR call for an operational alert (phone
// resolution happens in the service; the alert is never mutated here).
func (h *CallJobsHandlers) CreateFromAlert(w http.ResponseWriter, r *http.Request) {
	job, err := h.svc().CreateFromAlert(r.Context(), calljobs.CreateFromAlertInput{
		TenantID:      callJobTenant(r),
		AlertID:       r.PostFormValue("alert_id"),
		ManualPhone:   r.PostFormValue("phone"),
		RecipientName: r.PostFormValue("recipient_name"),
	})
	if err != nil {
		h.callJobActionError(w, r, err)
		return
	}
	h.redirectToJob(w, r, job.ID, "alert call queued")
}

// Dial triggers the next attempt for a queued job.
func (h *CallJobsHandlers) Dial(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "id")
	if _, err := h.svc().Trigger(r.Context(), callJobTenant(r), jobID); err != nil {
		h.callJobActionError(w, r, err)
		return
	}
	h.redirectToJob(w, r, jobID, "call dialed")
}

// Cancel stops a live job.
func (h *CallJobsHandlers) Cancel(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "id")
	if _, err := h.svc().Cancel(r.Context(), callJobTenant(r), jobID); err != nil {
		h.callJobActionError(w, r, err)
		return
	}
	h.redirectToJob(w, r, jobID, "call cancelled")
}

// TwilioWebhook is the public provider callback. It is authenticated by the
// X-Twilio-Signature HMAC and fails closed when no auth token is configured.
func (h *CallJobsHandlers) TwilioWebhook(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid callback", http.StatusBadRequest)
		return
	}
	params := make(map[string]string, len(r.PostForm))
	for k, v := range r.PostForm {
		if len(v) > 0 {
			params[k] = v[0]
		}
	}
	if err := h.svc().ValidateWebhook(h.webhookURL(r), params, r.Header.Get("X-Twilio-Signature")); err != nil {
		status := http.StatusForbidden
		if errors.Is(err, calljobs.ErrProviderNotConfigured) {
			status = http.StatusServiceUnavailable
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	_, err := h.svc().HandleCallback(r.Context(), calljobs.CallbackEvent{
		ProviderCallID: params["CallSid"],
		Status:         params["CallStatus"],
		DTMF:           params["Digits"],
		Speech:         params["SpeechResult"],
		TranscriptRef:  params["TranscriptionSid"],
		RecordingRef:   params["RecordingUrl"],
	})
	if err != nil {
		h.callJobError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	hasInput := params["Digits"] != "" || params["SpeechResult"] != ""
	purpose, _ := h.svc().PurposeForProviderCall(r.Context(), params["CallSid"])
	_, _ = fmt.Fprint(w, twimlResponse(html.EscapeString(h.webhookURL(r)), hasInput, purpose))
}

// twimlResponse serves the IVR script: a first request gets the Gather prompt
// for the job's purpose, a DTMF/speech answer gets the closing thanks.
// twimlResponse builds the TwiML document. actionURL must already be
// HTML/XML-escaped by the caller: it is embedded verbatim in an attribute.
func twimlResponse(actionURL string, hasInput bool, purpose string) string {
	if hasInput {
		return `<?xml version="1.0" encoding="UTF-8"?><Response><Say>Thank you. Goodbye.</Say></Response>`
	}
	prompt := `<Say>New dispatch offer. Press 1 to accept, 2 to decline, 3 for a callback, or 4 for your ETA.</Say>`
	if purpose == calljobs.PurposeAlertIVR {
		prompt = `<Say>Operational alert. Press 1 to acknowledge, 2 to escalate now, or 3 for a callback.</Say>`
	}
	return `<?xml version="1.0" encoding="UTF-8"?><Response><Gather input="dtmf speech" numDigits="1" timeout="8" action="` +
		actionURL + `" method="POST">` + prompt +
		`</Gather><Say>No answer received. Goodbye.</Say></Response>`
}

func (h *CallJobsHandlers) webhookURL(r *http.Request) string {
	path := "/api/v1/call-jobs/webhook/twilio"
	if r != nil && r.URL != nil && r.URL.Path != "" {
		path = r.URL.Path
	}
	base := ""
	if h.Config != nil {
		base = strings.TrimRight(h.Config.PublicBaseURL, "/")
	}
	if base == "" {
		return path
	}
	return base + path
}

func (h *CallJobsHandlers) redirectToJob(w http.ResponseWriter, r *http.Request, jobID, flash string) {
	http.Redirect(w, r, "/call-jobs/"+url.PathEscape(jobID)+"?flash="+url.QueryEscape(flash), http.StatusSeeOther)
}

func (h *CallJobsHandlers) callJobError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, calljobs.ErrNotFound) || errors.Is(err, calljobs.ErrAttemptNotFound) {
		http.NotFound(w, r)
		return
	}
	http.Error(w, "call job request failed", http.StatusInternalServerError)
}

// callJobActionError maps the action errors onto honest status codes; the
// queue page gets the reason in the query string.
func (h *CallJobsHandlers) callJobActionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, calljobs.ErrNotFound), errors.Is(err, calljobs.ErrAttemptNotFound):
		http.NotFound(w, r)
	case errors.Is(err, calljobs.ErrLiveCallExists):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, calljobs.ErrProviderNotConfigured):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, calljobs.ErrValidation), errors.Is(err, calljobs.ErrNoPhone),
		errors.Is(err, calljobs.ErrNotDialable), errors.Is(err, calljobs.ErrNotCancellable):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	default:
		http.Error(w, "call job action failed", http.StatusInternalServerError)
	}
}
