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

	"transport-app/internal/addressbook"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
)

// AddressBookHandlers serves the reusable address directory: HTML pages plus
// JSON twins, gated by the existing customers RBAC (no new permissions).
type AddressBookHandlers struct {
	*App
	Svc *addressbook.Service
}

func NewAddressBookHandlers(app *App) *AddressBookHandlers {
	return &AddressBookHandlers{App: app}
}

func (h *AddressBookHandlers) svc() *addressbook.Service {
	if h.Svc == nil {
		h.Svc = addressbook.NewService(h.DB)
	}
	return h.Svc
}

func (h *AddressBookHandlers) Routes(r chi.Router) {
	read := middleware.ResourcePermission(h.AuthSrv, "customers", "read")
	create := middleware.ResourcePermission(h.AuthSrv, "customers", "create")
	update := middleware.ResourcePermission(h.AuthSrv, "customers", "update")

	r.With(read).Get("/", h.Directory)
	r.With(read).Get("/api/entries", h.DirectoryJSON)
	r.With(read).Get("/analytics", h.Analytics)
	r.With(read).Get("/api/analytics", h.AnalyticsJSON)
	r.With(create).Get("/new", h.NewForm)
	r.With(create).Post("/", h.Create)
	r.With(update).Get("/{id}/edit", h.EditForm)
	r.With(update).Post("/{id}", h.Update)
	r.With(update).Post("/{id}/archive", h.Archive)
	r.With(update).Post("/{id}/tags", h.SetTags)
}

func addressBookTenant(r *http.Request) string {
	return string(shared.TenantIDFromContext(r.Context()))
}

func addressBookFilter(r *http.Request) addressbook.ListFilter {
	q := r.URL.Query()
	return addressbook.ListFilter{
		PartyType:       addressbook.PartyType(strings.TrimSpace(q.Get("party_type"))),
		CustomerID:      strings.TrimSpace(q.Get("customer_id")),
		Tag:             strings.TrimSpace(q.Get("tag")),
		Query:           strings.TrimSpace(q.Get("q")),
		IncludeArchived: q.Get("archived") == "1",
		Limit:           100,
	}
}

// Directory renders the searchable directory page.
func (h *AddressBookHandlers) Directory(w http.ResponseWriter, r *http.Request) {
	tenantID := addressBookTenant(r)
	user, _ := h.getUserFromContext(r)
	filter := addressBookFilter(r)

	entries, total, err := h.svc().List(r.Context(), tenantID, filter)
	if err != nil {
		http.Error(w, "failed to load address book", http.StatusInternalServerError)
		return
	}
	tags, err := h.svc().ListTags(r.Context(), tenantID)
	if err != nil {
		http.Error(w, "failed to load address book tags", http.StatusInternalServerError)
		return
	}

	h.renderPage(w, r, "address_book.html", PageData{
		Title: "Address Book",
		User:  user,
		Extra: map[string]interface{}{
			"Entries":   entries,
			"Total":     total,
			"Tags":      tags,
			"Query":     filter.Query,
			"PartyType": string(filter.PartyType),
			"Tag":       filter.Tag,
			"Archived":  filter.IncludeArchived,
		},
	})
}

// DirectoryJSON is the machine-readable directory search.
func (h *AddressBookHandlers) DirectoryJSON(w http.ResponseWriter, r *http.Request) {
	entries, total, err := h.svc().List(r.Context(), addressBookTenant(r), addressBookFilter(r))
	if err != nil {
		http.Error(w, "failed to load address book", http.StatusInternalServerError)
		return
	}
	if entries == nil {
		entries = []addressbook.Entry{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"entries": entries, "total": total})
}

// Analytics renders the usage dashboard.
func (h *AddressBookHandlers) Analytics(w http.ResponseWriter, r *http.Request) {
	tenantID := addressBookTenant(r)
	user, _ := h.getUserFromContext(r)
	cutoff := time.Now().AddDate(0, 0, -90)

	summary, err := h.svc().Summary(r.Context(), tenantID, cutoff)
	if err != nil {
		http.Error(w, "failed to load address book analytics", http.StatusInternalServerError)
		return
	}
	mostUsed, err := h.svc().MostUsed(r.Context(), tenantID, 10)
	if err != nil {
		http.Error(w, "failed to load address book analytics", http.StatusInternalServerError)
		return
	}
	perCustomer, err := h.svc().CustomerUsage(r.Context(), tenantID)
	if err != nil {
		http.Error(w, "failed to load address book analytics", http.StatusInternalServerError)
		return
	}
	dormant, err := h.svc().Dormant(r.Context(), tenantID, cutoff, 50)
	if err != nil {
		http.Error(w, "failed to load address book analytics", http.StatusInternalServerError)
		return
	}

	h.renderPage(w, r, "address_book_analytics.html", PageData{
		Title: "Address Book Analytics",
		User:  user,
		Extra: map[string]interface{}{
			"Summary":       summary,
			"MostUsed":      mostUsed,
			"CustomerUsage": perCustomer,
			"Dormant":       dormant,
		},
	})
}

// AnalyticsJSON is the machine-readable analytics twin.
func (h *AddressBookHandlers) AnalyticsJSON(w http.ResponseWriter, r *http.Request) {
	tenantID := addressBookTenant(r)
	cutoff := time.Now().AddDate(0, 0, -90)
	summary, err := h.svc().Summary(r.Context(), tenantID, cutoff)
	if err != nil {
		http.Error(w, "failed to load address book analytics", http.StatusInternalServerError)
		return
	}
	mostUsed, _ := h.svc().MostUsed(r.Context(), tenantID, 10)
	perCustomer, _ := h.svc().CustomerUsage(r.Context(), tenantID)
	dormant, _ := h.svc().Dormant(r.Context(), tenantID, cutoff, 50)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"summary":        summary,
		"most_used":      mostUsed,
		"customer_usage": perCustomer,
		"dormant":        dormant,
	})
}

// NewForm renders an empty entry form.
func (h *AddressBookHandlers) NewForm(w http.ResponseWriter, r *http.Request) {
	h.renderEntryForm(w, r, "", addressbook.EntryInput{Country: "IN"}, false, "")
}

// EditForm renders an existing entry.
func (h *AddressBookHandlers) EditForm(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	entry, err := h.svc().Get(r.Context(), addressBookTenant(r), id)
	if err != nil {
		h.entryError(w, r, err)
		return
	}
	in := entryInput(entry)
	h.renderEntryForm(w, r, entry.ID, in, true, "")
}

// Create saves a new entry.
func (h *AddressBookHandlers) Create(w http.ResponseWriter, r *http.Request) {
	in, err := entryInputFromForm(r)
	if err != nil {
		h.renderEntryForm(w, r, "", in, false, err.Error())
		return
	}
	entry, err := h.svc().Create(r.Context(), addressBookTenant(r), in)
	if err != nil {
		if isAddressBookInputError(err) {
			h.renderEntryForm(w, r, "", in, false, err.Error())
			return
		}
		h.entryError(w, r, err)
		return
	}
	http.Redirect(w, r, "/address-book/"+url.PathEscape(entry.ID)+"/edit", http.StatusSeeOther)
}

// Update edits an entry's mutable fields.
func (h *AddressBookHandlers) Update(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	in, err := entryInputFromForm(r)
	if err != nil {
		h.renderEntryForm(w, r, id, in, true, err.Error())
		return
	}
	entry, err := h.svc().Update(r.Context(), addressBookTenant(r), id, in)
	if err != nil {
		if errors.Is(err, addressbook.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if isAddressBookInputError(err) {
			h.renderEntryForm(w, r, id, in, true, err.Error())
			return
		}
		http.Error(w, "failed to update address book entry", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/address-book/"+url.PathEscape(entry.ID)+"/edit", http.StatusSeeOther)
}

// Archive soft-deletes an entry.
func (h *AddressBookHandlers) Archive(w http.ResponseWriter, r *http.Request) {
	if err := h.svc().Archive(r.Context(), addressBookTenant(r), chi.URLParam(r, "id")); err != nil {
		h.entryError(w, r, err)
		return
	}
	http.Redirect(w, r, "/address-book", http.StatusSeeOther)
}

// SetTags replaces an entry's tags.
func (h *AddressBookHandlers) SetTags(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	tags := strings.Split(r.PostFormValue("tags"), ",")
	if err := h.svc().SetTags(r.Context(), addressBookTenant(r), id, tags); err != nil {
		h.entryError(w, r, err)
		return
	}
	http.Redirect(w, r, "/address-book/"+url.PathEscape(id)+"/edit", http.StatusSeeOther)
}

func (h *AddressBookHandlers) entryError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, addressbook.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	http.Error(w, "address book request failed", http.StatusInternalServerError)
}

func isAddressBookInputError(err error) bool {
	return errors.Is(err, addressbook.ErrValidation) || errors.Is(err, addressbook.ErrNotFound)
}

func (h *AddressBookHandlers) renderEntryForm(w http.ResponseWriter, r *http.Request, id string, in addressbook.EntryInput, isEdit bool, flash string) {
	user, _ := h.getUserFromContext(r)
	parties, err := h.svc().Parties(r.Context(), addressBookTenant(r))
	if err != nil {
		http.Error(w, "failed to load address book parties", http.StatusInternalServerError)
		return
	}
	title := "New Address"
	if isEdit {
		title = "Edit Address"
	}
	h.renderPage(w, r, "address_book_form.html", PageData{
		Title:      title,
		User:       user,
		FlashError: flash,
		Extra: map[string]interface{}{
			"Input":   in,
			"Parties": parties,
			"IsEdit":  isEdit,
			"EntryID": id,
		},
	})
}

// entryInputFromForm mirrors EntryInput onto the HTML form fields.
func entryInputFromForm(r *http.Request) (addressbook.EntryInput, error) {
	in := addressbook.EntryInput{
		PartyType:    addressbook.PartyType(strings.TrimSpace(r.PostFormValue("party_type"))),
		CustomerID:   r.PostFormValue("customer_id"),
		FacilityID:   r.PostFormValue("facility_id"),
		Label:        r.PostFormValue("label"),
		ContactName:  r.PostFormValue("contact_name"),
		ContactPhone: r.PostFormValue("contact_phone"),
		ContactEmail: r.PostFormValue("contact_email"),
		AddressLine1: r.PostFormValue("address_line1"),
		AddressLine2: r.PostFormValue("address_line2"),
		City:         r.PostFormValue("city"),
		State:        r.PostFormValue("state"),
		Pincode:      r.PostFormValue("pincode"),
		Country:      r.PostFormValue("country"),
		IsDefault:    r.PostFormValue("is_default") != "",
		Tags:         strings.Split(r.PostFormValue("tags"), ","),
	}
	lat, err := optionalFloat(r.PostFormValue("latitude"))
	if err != nil {
		return in, errors.New("latitude must be a number")
	}
	lng, err := optionalFloat(r.PostFormValue("longitude"))
	if err != nil {
		return in, errors.New("longitude must be a number")
	}
	in.Latitude, in.Longitude = lat, lng
	return in, nil
}

func optionalFloat(raw string) (*float64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func entryInput(e *addressbook.Entry) addressbook.EntryInput {
	return addressbook.EntryInput{
		PartyType:    e.PartyType,
		CustomerID:   e.CustomerID,
		FacilityID:   e.FacilityID,
		Label:        e.Label,
		ContactName:  e.ContactName,
		ContactPhone: e.ContactPhone,
		ContactEmail: e.ContactEmail,
		AddressLine1: e.AddressLine1,
		AddressLine2: e.AddressLine2,
		City:         e.City,
		State:        e.State,
		Pincode:      e.Pincode,
		Country:      e.Country,
		Latitude:     e.Latitude,
		Longitude:    e.Longitude,
		IsDefault:    e.IsDefault,
		Tags:         e.Tags,
	}
}
