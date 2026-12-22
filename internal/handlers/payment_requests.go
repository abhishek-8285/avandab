package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/middleware"
	"transport-app/internal/payrequest"
	"transport-app/internal/shared"
)

// PayRequestHandlers are methods on InvoiceHandlers: payment requests are an
// invoice action and reuse invoices:read / invoices:update (settings writes
// reuse settings:update, the same admin gate as the collection sweep).
type channelOption struct {
	Name    string
	Checked bool
}

type payRequestView struct {
	InvoiceID      string
	Requests       []payrequest.Request
	Settings       payrequest.Settings
	ChannelOptions []channelOption
}

func payRequestChannelOptions(st payrequest.Settings) []channelOption {
	checked := map[string]bool{}
	for _, ch := range st.Channels {
		checked[ch] = true
	}
	return []channelOption{
		{Name: payrequest.ChannelEmail, Checked: checked[payrequest.ChannelEmail]},
		{Name: payrequest.ChannelWhatsApp, Checked: checked[payrequest.ChannelWhatsApp]},
		{Name: payrequest.ChannelSMS, Checked: checked[payrequest.ChannelSMS]},
	}
}

func (h *InvoiceHandlers) payRequestService() *payrequest.Service {
	if h.payReq == nil {
		h.payReq = payrequest.NewService(h.DB)
	}
	return h.payReq
}

// publicBaseURL is the customer-facing origin for pay links: configured
// APP_PUBLIC_URL wins, otherwise the request host.
func (a *App) publicBaseURL(r *http.Request) string {
	if a != nil && a.Config != nil && strings.TrimSpace(a.Config.PublicBaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(a.Config.PublicBaseURL), "/")
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	if r.Host == "" {
		return ""
	}
	return scheme + "://" + r.Host
}

func (h *InvoiceHandlers) payRequestRoutes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).
		Get("/payment-request-settings", h.PayRequestSettings)
	r.With(middleware.ResourcePermission(h.AuthSrv, "settings", "update")).
		Post("/payment-request-settings", h.UpdatePayRequestSettings)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "read")).
		Get("/{id}/payment-requests", h.PayRequestHistory)
	r.With(middleware.ResourcePermission(h.AuthSrv, "invoices", "update")).
		Post("/{id}/payment-requests", h.SendPaymentRequest)
}

func payRequestError(w http.ResponseWriter, err error, asJSON bool) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, payrequest.ErrInvoiceNotFound):
		status = http.StatusNotFound
	case errors.Is(err, payrequest.ErrInvoicePaid):
		status = http.StatusConflict
	case errors.Is(err, payrequest.ErrNoRecipient):
		status = http.StatusUnprocessableEntity
	case errors.Is(err, payrequest.ErrChannel), errors.Is(err, payrequest.ErrTenantRequired):
		status = http.StatusBadRequest
	}
	if asJSON {
		writeCollectionJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	http.Error(w, err.Error(), status)
}

// PayRequestHistory is the per-invoice request trail (JSON or the panel
// fragment). The invoice must belong to the caller's tenant.
func (h *InvoiceHandlers) PayRequestHistory(w http.ResponseWriter, r *http.Request) {
	h.init()
	invoiceID := chi.URLParam(r, "id")
	svc := h.payRequestService()
	reqs, err := svc.History(r.Context(), invoiceID)
	if err != nil {
		payRequestError(w, err, wantsJSON(r))
		return
	}
	st, err := svc.Settings(r.Context())
	if err != nil {
		payRequestError(w, err, wantsJSON(r))
		return
	}
	if wantsJSON(r) || r.URL.Query().Get("format") == "json" {
		writeCollectionJSON(w, http.StatusOK, map[string]any{
			"invoice_id": invoiceID,
			"requests":   reqs,
			"settings":   st,
		})
		return
	}
	h.renderFragment(w, r, "payment_requests_panel.html", payRequestView{
		InvoiceID:      invoiceID,
		Requests:       reqs,
		Settings:       st,
		ChannelOptions: payRequestChannelOptions(st),
	})
}

// SendPaymentRequest queues one request for the invoice. Idempotent per
// invoice+channel+day: a repeat returns the existing row with duplicate=true.
func (h *InvoiceHandlers) SendPaymentRequest(w http.ResponseWriter, r *http.Request) {
	h.init()
	invoiceID := chi.URLParam(r, "id")
	channel := payrequest.ChannelEmail
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var in struct {
			Channel string `json:"channel"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Channel != "" {
			channel = in.Channel
		}
	} else {
		_ = r.ParseForm()
		if v := r.PostFormValue("channel"); v != "" {
			channel = v
		}
	}
	res, err := h.payRequestService().Send(r.Context(), payrequest.SendInput{
		InvoiceID: invoiceID,
		Channel:   channel,
		Trigger:   payrequest.TriggerManual,
		BaseURL:   h.publicBaseURL(r),
		Now:       time.Now().UTC(),
	})
	if err != nil {
		payRequestError(w, err, wantsJSON(r))
		return
	}
	if wantsJSON(r) {
		status := http.StatusCreated
		if res.Duplicate {
			status = http.StatusOK
		}
		writeCollectionJSON(w, status, res)
		return
	}
	http.Redirect(w, r, "/invoices/"+url.PathEscape(invoiceID)+"#payment-requests", http.StatusSeeOther)
}

// PayRequestSettings returns the tenant cadence configuration as JSON.
func (h *InvoiceHandlers) PayRequestSettings(w http.ResponseWriter, r *http.Request) {
	h.init()
	st, err := h.payRequestService().Settings(r.Context())
	if err != nil {
		payRequestError(w, err, true)
		return
	}
	writeCollectionJSON(w, http.StatusOK, st)
}

// UpdatePayRequestSettings writes the cadence configuration (admin gate).
func (h *InvoiceHandlers) UpdatePayRequestSettings(w http.ResponseWriter, r *http.Request) {
	h.init()
	var in payrequest.Settings
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeCollectionJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
	} else {
		_ = r.ParseForm()
		in.Enabled = r.PostFormValue("enabled") == "true" || r.PostFormValue("enabled") == "on" || r.PostFormValue("enabled") == "1"
		in.BeforeDueDays, _ = strconv.Atoi(r.PostFormValue("before_due_days"))
		in.OverdueCadenceDays, _ = strconv.Atoi(r.PostFormValue("overdue_cadence_days"))
		in.Channels = r.Form["channels"]
		if len(in.Channels) == 0 {
			in.Channels = strings.Split(r.PostFormValue("channels"), ",")
		}
		if len(in.Channels) == 1 && in.Channels[0] == "" {
			in.Channels = nil
		}
	}
	if err := h.payRequestService().SaveSettings(r.Context(), in); err != nil {
		payRequestError(w, err, wantsJSON(r))
		return
	}
	if wantsJSON(r) {
		writeCollectionJSON(w, http.StatusOK, in)
		return
	}
	http.Redirect(w, r, "/invoices", http.StatusSeeOther)
}

// payRequestPanelData assembles the panel payload for the invoice view.
func (h *InvoiceHandlers) payRequestPanelData(r *http.Request, invoiceID string) ([]payrequest.Request, payrequest.Settings, []channelOption) {
	svc := h.payRequestService()
	reqs, err := svc.History(r.Context(), invoiceID)
	if err != nil {
		return nil, payrequest.DefaultSettings(), payRequestChannelOptions(payrequest.DefaultSettings())
	}
	st, err := svc.Settings(r.Context())
	if err != nil {
		st = payrequest.DefaultSettings()
	}
	return reqs, st, payRequestChannelOptions(st)
}

// markPayRequestOpened records the customer opening the public pay page.
func (h *PaymentHandlers) markPayRequestOpened(r *http.Request, invoiceID string) {
	if h.DB == nil {
		return
	}
	canonicalID, tenantID, err := h.publicPayQueries().ResolvePublicInvoice(r.Context(), invoiceID)
	if err != nil {
		return
	}
	ctx := shared.ContextWithTenantID(r.Context(), shared.TenantID(tenantID))
	_ = payrequest.NewService(h.DB).MarkOpened(ctx, canonicalID)
}
