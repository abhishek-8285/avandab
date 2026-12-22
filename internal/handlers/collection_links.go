package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/collection"
	"transport-app/internal/shared"
)

// Multi-bill collection link handlers. Permissions are reused from the desk:
// invoices:read for views, invoices:update for link/payment/dispute writes.

func parseMoneyMinor(raw string) (int64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return shared.FloatToMoney(v, "INR").Amount, true
}

func decodeCollectionJSON(r *http.Request, dst any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(dst); err != nil {
		return err
	}
	return nil
}

func writeLinkJSONError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, collection.ErrLinkNotFound):
		status = http.StatusNotFound
	case errors.Is(err, collection.ErrLinkClosed), errors.Is(err, collection.ErrLinkExists):
		status = http.StatusConflict
	case errors.Is(err, collection.ErrCustomerNotFound), errors.Is(err, collection.ErrInvalidLinkBill),
		errors.Is(err, collection.ErrNoLinkBills), errors.Is(err, collection.ErrInvalidAllocation),
		errors.Is(err, collection.ErrAmountExceedsBalance):
		status = http.StatusUnprocessableEntity
	}
	writeCollectionJSON(w, status, map[string]any{"error": err.Error()})
}

func (h *CollectionHandlers) linkOrFail(w http.ResponseWriter, r *http.Request) (*collection.PaymentLink, bool) {
	link, err := h.svc.GetPaymentLink(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, collection.ErrLinkNotFound) {
		http.NotFound(w, r)
		return nil, false
	}
	if err != nil {
		http.Error(w, "Failed to load payment link", http.StatusInternalServerError)
		return nil, false
	}
	return link, true
}

func (h *CollectionHandlers) backToLink(w http.ResponseWriter, r *http.Request, linkID, errMsg, okMsg string) {
	q := url.Values{}
	if errMsg != "" {
		q.Set("error", errMsg)
	}
	if okMsg != "" {
		q.Set("ok", okMsg)
	}
	target := "/collections/links/" + url.PathEscape(linkID)
	if enc := q.Encode(); enc != "" {
		target += "?" + enc
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// NewLink renders the multi-bill builder.
func (h *CollectionHandlers) NewLink(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	customers, err := h.svc.ListDueCustomers(r.Context())
	if err != nil {
		http.Error(w, "Failed to load customers", http.StatusInternalServerError)
		return
	}
	customerID := strings.TrimSpace(r.URL.Query().Get("customer_id"))
	var invoices []collection.UnpaidInvoice
	if customerID != "" {
		invoices, err = h.svc.ListUnpaidInvoices(r.Context(), customerID)
		if err != nil {
			http.Error(w, "Failed to load unpaid invoices", http.StatusInternalServerError)
			return
		}
	}
	h.renderPage(w, r, "collection_link_new.html", PageData{
		Title: "New payment link",
		User:  session,
		Extra: map[string]interface{}{
			"Customers":        customers,
			"SelectedCustomer": customerID,
			"Invoices":         invoices,
			"Error":            r.URL.Query().Get("error"),
		},
	})
}

// CreateLink opens a link over the selected bills.
func (h *CollectionHandlers) CreateLink(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	createdBy := ""
	if session != nil {
		createdBy = session.UserID
	}
	customerID := strings.TrimSpace(r.PostFormValue("customer_id"))
	link, err := h.svc.CreatePaymentLink(r.Context(), collection.CreatePaymentLinkInput{
		CustomerID:     customerID,
		InvoiceIDs:     r.PostForm["invoice_ids"],
		AllocationMode: strings.TrimSpace(r.PostFormValue("allocation_mode")),
		CreatedBy:      createdBy,
	})
	if err != nil {
		target := "/collections/links/new?error=" + url.QueryEscape(err.Error())
		if customerID != "" {
			target += "&customer_id=" + url.QueryEscape(customerID)
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/collections/links/"+link.ID, http.StatusSeeOther)
}

// ShowLink renders the allocation page.
func (h *CollectionHandlers) ShowLink(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	link, ok := h.linkOrFail(w, r)
	if !ok {
		return
	}
	session, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "collection_link_view.html", PageData{
		Title: "Payment link " + link.LinkCode,
		User:  session,
		Extra: map[string]interface{}{
			"Link":  link,
			"Error": r.URL.Query().Get("error"),
			"OK":    r.URL.Query().Get("ok"),
		},
	})
}

func (h *CollectionHandlers) linkPaymentInput(r *http.Request, link *collection.PaymentLink) (collection.ApplyLinkPaymentInput, error) {
	amount, ok := parseMoneyMinor(r.PostFormValue("amount"))
	if !ok {
		return collection.ApplyLinkPaymentInput{}, errors.New("invalid amount")
	}
	tds := int64(0)
	if raw := strings.TrimSpace(r.PostFormValue("tds")); raw != "" {
		tds, ok = parseMoneyMinor(raw)
		if !ok {
			return collection.ApplyLinkPaymentInput{}, errors.New("invalid TDS amount")
		}
	}
	in := collection.ApplyLinkPaymentInput{
		LinkID:      link.ID,
		AmountMinor: amount,
		TDSMinor:    tds,
		Mode:        strings.TrimSpace(r.PostFormValue("mode")),
		Method:      strings.TrimSpace(r.PostFormValue("method")),
		Reference:   strings.TrimSpace(r.PostFormValue("reference")),
		TDSSection:  strings.TrimSpace(r.PostFormValue("tds_section")),
		Notes:       strings.TrimSpace(r.PostFormValue("notes")),
	}
	if session, _ := h.getUserFromContext(r); session != nil {
		in.RecordedBy = session.UserID
	}
	if in.Mode == "manual" {
		for _, b := range link.Bills {
			raw := strings.TrimSpace(r.PostFormValue("bill_" + b.ID))
			if raw == "" {
				continue
			}
			v, ok := parseMoneyMinor(raw)
			if !ok {
				return collection.ApplyLinkPaymentInput{}, errors.New("invalid bill allocation")
			}
			if v > 0 {
				in.ManualAllocations = append(in.ManualAllocations, collection.ManualAllocation{BillID: b.ID, AmountMinor: v})
			}
		}
	}
	return in, nil
}

// PayLink records a payment (with optional TDS) and allocates it.
func (h *CollectionHandlers) PayLink(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	link, ok := h.linkOrFail(w, r)
	if !ok {
		return
	}
	in, err := h.linkPaymentInput(r, link)
	if err == nil {
		_, err = h.svc.ApplyLinkPayment(r.Context(), in)
	}
	if err != nil {
		h.backToLink(w, r, link.ID, err.Error(), "")
		return
	}
	h.backToLink(w, r, link.ID, "", "Payment allocated")
}

// DisputeLink parks the link with a reason.
func (h *CollectionHandlers) DisputeLink(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	link, ok := h.linkOrFail(w, r)
	if !ok {
		return
	}
	if _, err := h.svc.DisputePaymentLink(r.Context(), link.ID, r.PostFormValue("reason")); err != nil {
		h.backToLink(w, r, link.ID, err.Error(), "")
		return
	}
	h.backToLink(w, r, link.ID, "", "Dispute recorded")
}

// RejectDispute records the admin's rejection reason and reopens the link.
func (h *CollectionHandlers) RejectDispute(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	link, ok := h.linkOrFail(w, r)
	if !ok {
		return
	}
	if _, err := h.svc.RejectDispute(r.Context(), link.ID, r.PostFormValue("reason")); err != nil {
		h.backToLink(w, r, link.ID, err.Error(), "")
		return
	}
	h.backToLink(w, r, link.ID, "", "Dispute rejected")
}

// LinkJSON returns one tenant-scoped link.
func (h *CollectionHandlers) LinkJSON(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	link, err := h.svc.GetPaymentLink(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeLinkJSONError(w, err)
		return
	}
	writeCollectionJSON(w, http.StatusOK, link)
}

// CreateLinkJSON is the JSON twin of CreateLink.
func (h *CollectionHandlers) CreateLinkJSON(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	var body struct {
		CustomerID     string   `json:"customer_id"`
		InvoiceIDs     []string `json:"invoice_ids"`
		AllocationMode string   `json:"allocation_mode"`
	}
	if err := decodeCollectionJSON(r, &body); err != nil {
		writeCollectionJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	link, err := h.svc.CreatePaymentLink(r.Context(), collection.CreatePaymentLinkInput{
		CustomerID:     body.CustomerID,
		InvoiceIDs:     body.InvoiceIDs,
		AllocationMode: body.AllocationMode,
	})
	if err != nil {
		writeLinkJSONError(w, err)
		return
	}
	writeCollectionJSON(w, http.StatusCreated, link)
}

// PayLinkJSON is the JSON twin of PayLink.
func (h *CollectionHandlers) PayLinkJSON(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	var body struct {
		AmountMinor       int64                         `json:"amount_minor"`
		TDSMinor          int64                         `json:"tds_minor"`
		Mode              string                        `json:"mode"`
		ManualAllocations []collection.ManualAllocation `json:"manual_allocations"`
		Method            string                        `json:"method"`
		Reference         string                        `json:"reference"`
		TDSSection        string                        `json:"tds_section"`
		Notes             string                        `json:"notes"`
	}
	if err := decodeCollectionJSON(r, &body); err != nil {
		writeCollectionJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	link, err := h.svc.ApplyLinkPayment(r.Context(), collection.ApplyLinkPaymentInput{
		LinkID:            chi.URLParam(r, "id"),
		AmountMinor:       body.AmountMinor,
		TDSMinor:          body.TDSMinor,
		Mode:              body.Mode,
		ManualAllocations: body.ManualAllocations,
		Method:            body.Method,
		Reference:         body.Reference,
		TDSSection:        body.TDSSection,
		Notes:             body.Notes,
	})
	if err != nil {
		writeLinkJSONError(w, err)
		return
	}
	writeCollectionJSON(w, http.StatusOK, link)
}

// DisputeLinkJSON is the JSON twin of DisputeLink.
func (h *CollectionHandlers) DisputeLinkJSON(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeCollectionJSON(r, &body); err != nil {
		writeCollectionJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return
	}
	link, err := h.svc.DisputePaymentLink(r.Context(), chi.URLParam(r, "id"), body.Reason)
	if err != nil {
		writeLinkJSONError(w, err)
		return
	}
	writeCollectionJSON(w, http.StatusOK, link)
}

// UnpaidInvoicesJSON lists a customer's selectable bills.
func (h *CollectionHandlers) UnpaidInvoicesJSON(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.tenantOrFail(w, r); !ok {
		return
	}
	invoices, err := h.svc.ListUnpaidInvoices(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeCollectionJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to list invoices"})
		return
	}
	writeCollectionJSON(w, http.StatusOK, map[string]any{"invoices": invoices, "count": len(invoices)})
}
