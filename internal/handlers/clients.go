package handlers

// Internal 3PL client console (list/detail, agreements, contacts, portal
// scoping and margin). The HTTP layer only parses/validates input and renders;
// all SQL lives in internal/client.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	clientapp "transport-app/internal/client"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// ClientHandlers serves the internal client hierarchy pages and JSON API.
type ClientHandlers struct {
	*App
}

// NewClientHandlers builds the client console handler set.
func NewClientHandlers(app *App) *ClientHandlers { return &ClientHandlers{App: app} }

// Routes mounts /clients. Permissions are the existing customer permissions:
// a 3PL client is a customer-of-customer, so no new RBAC resource is needed.
func (h *ClientHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "read")).Get("/", h.List)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "create")).Post("/", h.Create)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "read")).Get("/{id}", h.View)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "read")).Get("/{id}/margin", h.Margin)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "update")).Post("/{id}/contracts", h.CreateContract)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "update")).Post("/{id}/contacts", h.CreateContact)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "update")).Post("/{id}/portal-users", h.LinkPortalUser)
}

func (h *ClientHandlers) svc() *clientapp.Service { return clientapp.NewService(h.DB) }

func (h *ClientHandlers) tenantID(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func clientError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if wantsJSON(r) {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	http.Error(w, msg, status)
}

// List handles GET /clients.
func (h *ClientHandlers) List(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := h.tenantID(r)
	if tenantID == "" {
		clientError(w, r, http.StatusBadRequest, "tenant required")
		return
	}
	pp := parsePaginationParams(r)
	clients, total, err := h.svc().List(r.Context(), tenantID, clientapp.Filter{
		Status: pp.Status, Search: pp.Query, Limit: pp.Limit, Offset: pp.Offset,
	})
	if err != nil {
		clientError(w, r, http.StatusInternalServerError, "failed to list clients")
		return
	}
	pd := newPaginationData(pp, int64(total), "/clients")
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"clients": clients, "total": total})
		return
	}
	h.renderPage(w, r, "client_list.html", PageData{
		Title: "3PL Clients",
		User:  session,
		Extra: map[string]interface{}{"Clients": clients, "Pagination": pd, "Query": pp.Query, "StatusFilter": pp.Status},
	})
}

// Create handles POST /clients (JSON body or form).
func (h *ClientHandlers) Create(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	if tenantID == "" {
		clientError(w, r, http.StatusBadRequest, "tenant required")
		return
	}
	var in clientapp.CreateClientInput
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			clientError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
	} else {
		_ = r.ParseForm()
		in = clientapp.CreateClientInput{
			Code:           r.PostFormValue("code"),
			Name:           r.PostFormValue("name"),
			BillingName:    r.PostFormValue("billing_name"),
			BillingEmail:   r.PostFormValue("billing_email"),
			BillingAddress: r.PostFormValue("billing_address"),
			GSTIN:          r.PostFormValue("gstin"),
			BillingCycle:   r.PostFormValue("billing_cycle"),
			BrandName:      r.PostFormValue("brand_name"),
			BrandLogoURL:   r.PostFormValue("brand_logo_url"),
			BrandColor:     r.PostFormValue("brand_color"),
			Status:         r.PostFormValue("status"),
		}
		in.CreditLimit, _ = parseClientFloat(r.PostFormValue("credit_limit"))
		in.ContractValidFrom = parseClientTimePtr(r.PostFormValue("contract_valid_from"))
		in.ContractValidTo = parseClientTimePtr(r.PostFormValue("contract_valid_to"))
	}
	c, err := h.svc().Create(r.Context(), tenantID, in)
	if err != nil {
		if errors.Is(err, clientapp.ErrInvalidInput) {
			clientError(w, r, http.StatusBadRequest, "code, name, billing cycle, credit limit and validity window are invalid")
			return
		}
		clientError(w, r, http.StatusInternalServerError, "failed to create client")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusCreated, c)
		return
	}
	http.Redirect(w, r, "/clients/"+url.PathEscape(c.ID), http.StatusSeeOther)
}

// View handles GET /clients/{id}.
func (h *ClientHandlers) View(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := h.tenantID(r)
	if tenantID == "" {
		clientError(w, r, http.StatusBadRequest, "tenant required")
		return
	}
	d, err := h.svc().Detail(r.Context(), tenantID, chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, clientapp.ErrNotFound) {
			clientError(w, r, http.StatusNotFound, "client not found")
			return
		}
		clientError(w, r, http.StatusInternalServerError, "failed to load client")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, d)
		return
	}
	h.renderPage(w, r, "client_detail.html", PageData{Title: "3PL Client", User: session, Extra: map[string]interface{}{"Detail": d}})
}

// Margin handles GET /clients/{id}/margin?from=&to=.
func (h *ClientHandlers) Margin(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	if tenantID == "" {
		clientError(w, r, http.StatusBadRequest, "tenant required")
		return
	}
	rows, err := h.svc().Margin(r.Context(), tenantID, clientapp.MarginFilter{
		ClientID: chi.URLParam(r, "id"),
		From:     r.URL.Query().Get("from"),
		To:       r.URL.Query().Get("to"),
	})
	if err != nil {
		clientError(w, r, http.StatusInternalServerError, "failed to compute margin")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"margin": rows})
}

// CreateContract handles POST /clients/{id}/contracts.
func (h *ClientHandlers) CreateContract(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	if tenantID == "" {
		clientError(w, r, http.StatusBadRequest, "tenant required")
		return
	}
	var in clientapp.CreateContractInput
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			clientError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
	} else {
		_ = r.ParseForm()
		in.AgreementNumber = r.PostFormValue("agreement_number")
		in.Name = r.PostFormValue("name")
		in.Notes = r.PostFormValue("notes")
		if t := parseClientTimePtr(r.PostFormValue("valid_from")); t != nil {
			in.ValidFrom = *t
		}
		in.ValidTo = parseClientTimePtr(r.PostFormValue("valid_to"))
		if rc := strings.TrimSpace(r.PostFormValue("rate_card_id")); rc != "" {
			in.RateCardID = &rc
		}
	}
	c, err := h.svc().AddContract(r.Context(), tenantID, chi.URLParam(r, "id"), in)
	if err != nil {
		switch {
		case errors.Is(err, clientapp.ErrNotFound):
			clientError(w, r, http.StatusNotFound, "client not found")
		case errors.Is(err, clientapp.ErrInvalidInput):
			clientError(w, r, http.StatusBadRequest, "agreement_number and valid_from are required; valid_to must follow valid_from")
		default:
			clientError(w, r, http.StatusInternalServerError, "failed to create contract")
		}
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusCreated, c)
		return
	}
	http.Redirect(w, r, "/clients/"+url.PathEscape(c.ClientID), http.StatusSeeOther)
}

// CreateContact handles POST /clients/{id}/contacts.
func (h *ClientHandlers) CreateContact(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	if tenantID == "" {
		clientError(w, r, http.StatusBadRequest, "tenant required")
		return
	}
	var in clientapp.CreateContactInput
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			clientError(w, r, http.StatusBadRequest, "invalid request body")
			return
		}
	} else {
		_ = r.ParseForm()
		in = clientapp.CreateContactInput{
			Name: r.PostFormValue("name"), Email: r.PostFormValue("email"),
			Phone: r.PostFormValue("phone"), Role: r.PostFormValue("role"),
			UserID: r.PostFormValue("user_id"),
		}
	}
	c, err := h.svc().AddContact(r.Context(), tenantID, chi.URLParam(r, "id"), in)
	if err != nil {
		if errors.Is(err, clientapp.ErrNotFound) {
			clientError(w, r, http.StatusNotFound, "client not found")
			return
		}
		clientError(w, r, http.StatusInternalServerError, "failed to create contact")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusCreated, c)
		return
	}
	http.Redirect(w, r, "/clients/"+url.PathEscape(c.ClientID), http.StatusSeeOther)
}

// LinkPortalUser handles POST /clients/{id}/portal-users: pins an existing
// shipper-portal login to this client so it only sees this client's rows.
func (h *ClientHandlers) LinkPortalUser(w http.ResponseWriter, r *http.Request) {
	tenantID := h.tenantID(r)
	if tenantID == "" {
		clientError(w, r, http.StatusBadRequest, "tenant required")
		return
	}
	userID := strings.TrimSpace(r.PostFormValue("user_id"))
	if userID == "" {
		var body struct {
			UserID string `json:"user_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		userID = strings.TrimSpace(body.UserID)
	}
	if userID == "" {
		clientError(w, r, http.StatusBadRequest, "user_id required")
		return
	}
	err := h.svc().LinkPortalUser(r.Context(), tenantID, chi.URLParam(r, "id"), userID)
	if err != nil {
		if errors.Is(err, clientapp.ErrNotFound) {
			clientError(w, r, http.StatusNotFound, "client or portal user not found")
			return
		}
		clientError(w, r, http.StatusInternalServerError, "failed to link portal user")
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "linked"})
		return
	}
	http.Redirect(w, r, "/clients/"+url.PathEscape(chi.URLParam(r, "id")), http.StatusSeeOther)
}

func parseClientFloat(s string) (float64, bool) {
	var f float64
	if err := json.Unmarshal([]byte(strings.TrimSpace(s)), &f); err != nil {
		return 0, false
	}
	return f, true
}

func parseClientTimePtr(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}
