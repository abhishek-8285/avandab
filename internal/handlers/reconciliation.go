package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	"transport-app/internal/middleware"
	paymentapp "transport-app/internal/payment/application"
	paymentagg "transport-app/internal/payment/domain/aggregate"
	"transport-app/internal/reconciliation"
	"transport-app/internal/shared"
	clock "transport-app/internal/shared/clock"
	id "transport-app/internal/shared/id"
	uow "transport-app/internal/shared/uow"
)

// ReconciliationHandlers exposes the settlement/bank reconciliation queue.
type ReconciliationHandlers struct {
	*App
	// Payments overrides the recorder in tests; nil builds the real one from
	// the payment recording use case.
	Payments reconciliation.PaymentRecorder
	svc      *reconciliation.Service
}

func (h *ReconciliationHandlers) init() {
	if h.svc != nil {
		return
	}
	rec := h.Payments
	if rec == nil {
		uc := paymentapp.NewRecordPaymentUseCase(
			uow.NewSQLUnitOfWork(h.DB), id.NewUUIDGenerator(), clock.NewRealClock())
		rec = paymentRecorderAdapter{uc: uc}
	}
	h.svc = reconciliation.NewService(h.DB, rec)
}

// paymentRecorderAdapter posts matched money through the existing payment
// recording use case instead of writing payment rows itself.
type paymentRecorderAdapter struct {
	uc *paymentapp.RecordPaymentUseCase
}

func (a paymentRecorderAdapter) RecordPayment(ctx context.Context, m reconciliation.MatchPayment) error {
	var reference *string
	if ref := strings.TrimSpace(m.Reference); ref != "" {
		reference = &ref
	}
	var remarks *string
	if m.Remarks != "" {
		remarks = &m.Remarks
	}
	paidAt := m.PaidAt
	if paidAt.IsZero() {
		paidAt = time.Now()
	}
	_, err := a.uc.Execute(ctx, paymentapp.RecordPaymentCommand{
		TenantID:    shared.TenantID(m.TenantID),
		InvoiceID:   m.InvoiceID,
		PaymentDate: paidAt,
		Amount:      float64(m.AmountMinor) / 100,
		Method:      paymentagg.PaymentMethod(m.Method),
		Reference:   reference,
		Remarks:     remarks,
	})
	return err
}

// Routes mounts the reconciliation UI and API under /reconciliation.
func (h *ReconciliationHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "read")).Get("/", h.QueuePage)
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "read")).Get("/api/items", h.QueueJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "read")).Get("/api/items/{id}", h.ItemJSON)
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "read")).Get("/{id}", h.ItemPage)
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "update")).Post("/{id}/proposals/{pid}/accept", h.Accept)
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "update")).Post("/{id}/proposals/{pid}/reject", h.Reject)
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "update")).Post("/{id}/match", h.ManualMatch)
	r.With(middleware.ResourcePermission(h.AuthSrv, "payments", "update")).Post("/api/ingest", h.Ingest)
}

func (h *ReconciliationHandlers) tenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func (h *ReconciliationHandlers) QueuePage(w http.ResponseWriter, r *http.Request) {
	h.init()
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "open"
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	const limit = 50
	items, total, err := h.svc.ListItems(r.Context(), h.tenant(r), status, limit, (page-1)*limit)
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	session, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "reconciliation_queue.html", PageData{
		Title: "Reconciliation",
		User:  session,
		Extra: map[string]interface{}{
			"Items":  items,
			"Total":  total,
			"Status": status,
			"Page":   page,
		},
	})
}

func (h *ReconciliationHandlers) QueueJSON(w http.ResponseWriter, r *http.Request) {
	h.init()
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "open"
	}
	items, total, err := h.svc.ListItems(r.Context(), h.tenant(r), status, 50, 0)
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"items": items, "total": total})
}

func (h *ReconciliationHandlers) ItemPage(w http.ResponseWriter, r *http.Request) {
	h.init()
	item, proposals, err := h.svc.GetItem(r.Context(), h.tenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	session, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "reconciliation_item.html", PageData{
		Title: "Reconciliation Item",
		User:  session,
		Extra: map[string]interface{}{"Item": item, "Proposals": proposals},
	})
}

func (h *ReconciliationHandlers) ItemJSON(w http.ResponseWriter, r *http.Request) {
	h.init()
	item, proposals, err := h.svc.GetItem(r.Context(), h.tenant(r), chi.URLParam(r, "id"))
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"item": item, "proposals": proposals})
}

func (h *ReconciliationHandlers) Accept(w http.ResponseWriter, r *http.Request) {
	h.init()
	session, _ := h.getUserFromContext(r)
	reason := r.FormValue("reason")
	p, err := h.svc.AcceptProposal(r.Context(), reconciliation.AcceptCommand{
		TenantID:     h.tenant(r),
		ProposalID:   chi.URLParam(r, "pid"),
		DecidedBy:    userID(session),
		Reason:       reason,
		ApplyPayment: true,
	})
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	h.afterDecision(w, r, p)
}

func (h *ReconciliationHandlers) Reject(w http.ResponseWriter, r *http.Request) {
	h.init()
	session, _ := h.getUserFromContext(r)
	err := h.svc.RejectProposal(r.Context(), h.tenant(r), chi.URLParam(r, "pid"), userID(session), r.FormValue("reason"))
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	h.afterDecision(w, r, nil)
}

func (h *ReconciliationHandlers) ManualMatch(w http.ResponseWriter, r *http.Request) {
	h.init()
	session, _ := h.getUserFromContext(r)
	p, err := h.svc.ManualMatch(r.Context(), reconciliation.ManualMatchCommand{
		TenantID:  h.tenant(r),
		ItemID:    chi.URLParam(r, "id"),
		InvoiceID: strings.TrimSpace(r.FormValue("invoice_id")),
		DecidedBy: userID(session),
		Reason:    r.FormValue("reason"),
	})
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	h.afterDecision(w, r, p)
}

func (h *ReconciliationHandlers) Ingest(w http.ResponseWriter, r *http.Request) {
	h.init()
	var req struct {
		Items []struct {
			Source      string          `json:"source"`
			SourceRef   string          `json:"source_ref"`
			Direction   string          `json:"direction"`
			AmountMinor int64           `json:"amount_minor"`
			Currency    string          `json:"currency"`
			OccurredAt  string          `json:"occurred_at"`
			RawJSON     json.RawMessage `json:"raw_json"`
		} `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	rows := make([]reconciliation.IngestRow, 0, len(req.Items))
	for _, in := range req.Items {
		occurred, err := parseOccurredAt(in.OccurredAt)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid occurred_at: " + err.Error()})
			return
		}
		raw := "{}"
		if len(in.RawJSON) > 0 {
			raw = string(in.RawJSON)
		}
		rows = append(rows, reconciliation.IngestRow{
			Source: in.Source, SourceRef: in.SourceRef, Direction: in.Direction,
			AmountMinor: in.AmountMinor, Currency: in.Currency,
			OccurredAt: occurred, RawJSON: raw,
		})
	}
	n, err := h.svc.Ingest(r.Context(), h.tenant(r), rows)
	if err != nil {
		h.failReconciliation(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ingested": n})
}

func (h *ReconciliationHandlers) afterDecision(w http.ResponseWriter, r *http.Request, p *reconciliation.Proposal) {
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]interface{}{"proposal": p})
		return
	}
	http.Redirect(w, r, "/reconciliation/"+url.PathEscape(chi.URLParam(r, "id")), http.StatusSeeOther)
}

func (h *ReconciliationHandlers) failReconciliation(w http.ResponseWriter, r *http.Request, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, reconciliation.ErrNotFound),
		errors.Is(err, reconciliation.ErrProposalNotFound),
		errors.Is(err, reconciliation.ErrTargetNotFound):
		status = http.StatusNotFound
	case errors.Is(err, reconciliation.ErrAlreadyDecided):
		status = http.StatusConflict
	case errors.Is(err, reconciliation.ErrInvalidInput),
		errors.Is(err, reconciliation.ErrTenantRequired):
		status = http.StatusBadRequest
	}
	if wantsJSON(r) {
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	http.Error(w, err.Error(), status)
}

func userID(s *auth.SessionData) string {
	if s == nil {
		return ""
	}
	return s.UserID
}

func parseOccurredAt(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("expected RFC3339 or YYYY-MM-DD")
}
