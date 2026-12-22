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

	"transport-app/internal/collection"
	"transport-app/internal/middleware"
	"transport-app/internal/payrequest"
	"transport-app/internal/shared"
)

// CollectionHandlers serves the collections desk. Permissions are reused:
// invoices:read for the desk, invoices:update for promise/outcome writes, and
// settings:update (admin-only in 00012_rbac.sql) for the sweep trigger.
type CollectionHandlers struct {
	*App
	svc    *collection.Service
	payReq *payrequest.Service
}

func NewCollectionHandlers(app *App, svc *collection.Service) *CollectionHandlers {
	if svc == nil && app != nil {
		svc = collection.NewService(app.DB)
	}
	h := &CollectionHandlers{App: app, svc: svc}
	if app != nil && app.DB != nil {
		h.payReq = payrequest.NewService(app.DB)
	}
	return h
}

func (h *CollectionHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).Get("/", h.Index)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).Get("/api/cases", h.ListJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).Get("/cases/{id}", h.Show)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/cases/{id}/promise", h.Promise)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/cases/{id}/outcome", h.Outcome)

	// Multi-bill payment links reuse invoices:read/update.
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).Get("/links/new", h.NewLink)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/links", h.CreateLink)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).Get("/links/{id}", h.ShowLink)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/links/{id}/pay", h.PayLink)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/links/{id}/dispute", h.DisputeLink)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/links/{id}/reject-dispute", h.RejectDispute)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).Get("/api/links/{id}", h.LinkJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/api/links", h.CreateLinkJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/api/links/{id}/pay", h.PayLinkJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).Post("/api/links/{id}/dispute", h.DisputeLinkJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).Get("/api/customers/{id}/unpaid-invoices", h.UnpaidInvoicesJSON)
	// Sweep is an operator trigger, not a desk action: settings:update is the
	// existing admin-only permission (dispatchers/accountants hold read only).
	r.With(middleware.ResourcePermission(h.AuthSrv, "settings", "update")).Post("/sweep", h.Sweep)
}

// CollectionStats is the small KPI strip on the desk.
type CollectionStats struct {
	Cases            int
	Open             int
	Promised         int
	Escalated        int
	OutstandingMinor int64
	OutstandingINR   string
}

func statsFor(cases []collection.Case) CollectionStats {
	st := CollectionStats{Cases: len(cases)}
	for _, c := range cases {
		st.OutstandingMinor += c.OutstandingMinor
		switch c.Status {
		case "promised":
			st.Promised++
		case "escalated":
			st.Escalated++
		default:
			st.Open++
		}
	}
	st.OutstandingINR = fmt.Sprintf("%.2f", float64(st.OutstandingMinor)/100)
	return st
}

func filterFrom(r *http.Request) collection.CaseFilter {
	return collection.CaseFilter{
		Status:   strings.TrimSpace(r.URL.Query().Get("status")),
		Priority: strings.TrimSpace(r.URL.Query().Get("priority")),
		Query:    strings.TrimSpace(r.URL.Query().Get("q")),
	}
}

func (h *CollectionHandlers) tenantOrFail(w http.ResponseWriter, r *http.Request) (string, bool) {
	tenant, err := shared.RequireTenantID(r.Context())
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return "", false
	}
	return string(tenant), true
}

// GET /collections
func (h *CollectionHandlers) Index(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	filter := filterFrom(r)
	cases, err := h.svc.ListCases(r.Context(), filter)
	if err != nil {
		http.Error(w, "Failed to load collection cases", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "collection_desk.html", PageData{
		Title: "Collections",
		User:  session,
		Extra: map[string]interface{}{
			"Cases":  cases,
			"Filter": filter,
			"Stats":  statsFor(cases),
			"Error":  r.URL.Query().Get("error"),
			"OK":     r.URL.Query().Get("ok"),
		},
	})
}

// GET /collections/api/cases
func (h *CollectionHandlers) ListJSON(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	cases, err := h.svc.ListCases(r.Context(), filterFrom(r))
	if err != nil {
		writeCollectionJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to list cases"})
		return
	}
	writeCollectionJSON(w, http.StatusOK, map[string]any{"cases": cases, "count": len(cases)})
}

// GET /collections/cases/{id}
func (h *CollectionHandlers) Show(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	detail, err := h.svc.GetCase(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, collection.ErrCaseNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Failed to load collection case", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, r, "collection_case.html", PageData{
		Title: "Collection case " + detail.Case.InvoiceNumber,
		User:  session,
		Extra: map[string]interface{}{
			"Detail": detail,
			"Error":  r.URL.Query().Get("error"),
			"OK":     r.URL.Query().Get("ok"),
		},
	})
}

// POST /collections/cases/{id}/promise
func (h *CollectionHandlers) Promise(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	caseID := chi.URLParam(r, "id")

	amount, err := strconv.ParseFloat(strings.TrimSpace(r.PostFormValue("amount")), 64)
	if err != nil {
		h.backToCase(w, r, caseID, "invalid amount", "")
		return
	}
	dueAt, err := time.Parse("2006-01-02", strings.TrimSpace(r.PostFormValue("due_date")))
	if err != nil {
		h.backToCase(w, r, caseID, "invalid due date", "")
		return
	}
	recordedBy := ""
	if session != nil {
		recordedBy = session.UserID
	}
	if _, err := h.svc.RecordPromise(r.Context(), caseID, shared.FloatToMoney(amount, "INR").Amount,
		dueAt, strings.TrimSpace(r.PostFormValue("notes")), recordedBy); err != nil {
		h.backToCase(w, r, caseID, err.Error(), "")
		return
	}
	h.backToCase(w, r, caseID, "", "Promise recorded")
}

// POST /collections/cases/{id}/outcome
func (h *CollectionHandlers) Outcome(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	caseID := chi.URLParam(r, "id")
	amount := 0.0
	if raw := strings.TrimSpace(r.PostFormValue("amount")); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			h.backToCase(w, r, caseID, "invalid amount", "")
			return
		}
		amount = v
	}
	recordedBy := ""
	if session != nil {
		recordedBy = session.UserID
	}
	out, err := h.svc.RecordOutcome(r.Context(), caseID, strings.TrimSpace(r.PostFormValue("outcome")),
		shared.FloatToMoney(amount, "INR").Amount, strings.TrimSpace(r.PostFormValue("notes")), recordedBy)
	if err != nil {
		h.backToCase(w, r, caseID, err.Error(), "")
		return
	}
	h.backToCase(w, r, caseID, "", fmt.Sprintf("Outcome %s recorded (reward %.2f)", out.Outcome, out.Reward))
}

// POST /collections/sweep
func (h *CollectionHandlers) Sweep(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	triggeredBy := ""
	if session != nil {
		triggeredBy = session.UserID
	}
	res, err := h.svc.Sweep(r.Context(), triggeredBy)
	if err != nil {
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			writeCollectionJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		http.Redirect(w, r, "/collections?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	// Payment-request cadence rides the same sweep (config-gated per tenant;
	// disabled tenants return Enabled=false and nothing is queued).
	cad := payrequest.CadenceResult{}
	if h.payReq != nil {
		cad, _ = h.payReq.RunCadence(r.Context(), h.publicBaseURL(r), time.Now().UTC())
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeCollectionJSON(w, http.StatusOK, map[string]any{"sweep": res, "payment_requests": cad})
		return
	}
	msg := fmt.Sprintf("Sweep %s: scanned %d, opened %d, messaged %d, escalated %d",
		res.RunID, res.Scanned, res.Opened, res.Messaged, res.Escalated)
	if cad.Enabled {
		msg += fmt.Sprintf("; payment requests queued %d, duplicates %d, resolved %d, errors %d",
			cad.Queued, cad.Duplicates, cad.Resolved, cad.Errors)
	}
	http.Redirect(w, r, fmt.Sprintf("/collections?ok=%s", url.QueryEscape(msg)), http.StatusSeeOther)
}

func (h *CollectionHandlers) backToCase(w http.ResponseWriter, r *http.Request, caseID, errMsg, okMsg string) {
	q := url.Values{}
	if errMsg != "" {
		q.Set("error", errMsg)
	}
	if okMsg != "" {
		q.Set("ok", okMsg)
	}
	target := "/collections/cases/" + url.PathEscape(caseID)
	if enc := q.Encode(); enc != "" {
		target += "?" + enc
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func writeCollectionJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
