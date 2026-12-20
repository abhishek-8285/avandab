package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"transport-app/internal/auth"
	"transport-app/internal/domain"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/vendorportal"
)

// VendorPortalHandlers serves the vendor/carrier collaboration portal.
//
// Internal admin routes reuse the existing customers:* permissions (vendors:*
// are not seeded and this slice adds no migration). External routes never use
// RBAC: RequireVendorUser resolves a vendor_users membership and the portal
// role attached to it. A vendor login therefore cannot inherit internal
// permissions even if its users.role_id points at an internal role.
type VendorPortalHandlers struct {
	*App
	InviteTokens *auth.ResetTokenStore
}

// NewVendorPortalHandlers builds the vendor portal handler group.
func NewVendorPortalHandlers(app *App, inviteTokens *auth.ResetTokenStore) *VendorPortalHandlers {
	return &VendorPortalHandlers{App: app, InviteTokens: inviteTokens}
}

// Routes registers the internal admin surface under /vendors.
func (h *VendorPortalHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "read")).Get("/", h.ListVendors)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "create")).Get("/new", h.NewVendor)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "create")).Post("/new", h.CreateVendor)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "read")).Get("/{id}", h.ViewVendor)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "update")).Post("/{id}/edit", h.UpdateVendor)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "update")).Post("/{id}/status", h.UpdateVendorStatus)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "update")).Post("/{id}/users", h.InviteVendorUser)
	r.With(middleware.ResourcePermission(h.AuthSrv, "customers", "update")).Post("/{id}/documents/{docID}/review", h.ReviewVendorDocument)
}

// PortalRoutes registers the external vendor-user surface under /vendor-portal.
func (h *VendorPortalHandlers) PortalRoutes(r chi.Router) {
	r.Use(h.RequireVendorUser)
	r.Get("/", h.PortalDashboard)
	r.Get("/bids", h.PortalBids)
	r.Post("/bids", h.PortalSubmitBid)
	r.Get("/documents", h.PortalDocuments)
	r.Post("/documents", h.PortalUploadDocument)
	r.Get("/profile", h.PortalProfile)
	r.Post("/profile", h.PortalProfile)
}

// ── vendor-user session guard ───────────────────────────────────────────────

type vendorMembershipKey struct{}

// VendorMembershipFromContext returns the membership resolved by
// RequireVendorUser. Handlers never re-read user ids from the query string.
func VendorMembershipFromContext(ctx context.Context) *vendorportal.Membership {
	m, _ := ctx.Value(vendorMembershipKey{}).(*vendorportal.Membership)
	return m
}

// RequireVendorUser is the external-portal equivalent of RequireAuth+RBAC: a
// login is not enough, the session user must have an active vendor_users row
// in the request tenant. No internal permission is ever consulted.
func (h *VendorPortalHandlers) RequireVendorUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok := h.getUserFromContext(r)
		if !ok || session == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		tenantID := string(shared.TenantIDFromContext(r.Context()))
		if tenantID == "" || h.DB == nil {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		m, err := vendorportal.New(h.DB).MembershipForUser(r.Context(), tenantID, session.UserID)
		if err != nil {
			if errors.Is(err, vendorportal.ErrNotFound) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			slog.Error("vendor portal membership lookup failed", "error", err)
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		if m.VendorStatus == vendorportal.VendorStatusDeleted {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		ctx := context.WithValue(r.Context(), vendorMembershipKey{}, m)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ── internal admin: vendor master ──────────────────────────────────────────

func (h *VendorPortalHandlers) ListVendors(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	pp := parsePaginationParams(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))

	list, total, err := vendorportal.New(h.DB).ListVendors(r.Context(), tenantID, pp.Query, pp.Status, pp.Limit, pp.Offset)
	if err != nil {
		h.vendorError(w, r, err, "Failed to list vendors")
		return
	}
	pd := newPaginationData(pp, total, "/vendors")
	h.renderPage(w, r, "vendor_list.html", PageData{
		Title: "Vendors",
		User:  session,
		Extra: map[string]interface{}{"Vendors": list, "Pagination": pd, "Query": pp.Query, "StatusFilter": pp.Status},
	})
}

func (h *VendorPortalHandlers) NewVendor(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "vendor_edit.html", PageData{Title: "New Vendor", User: session})
}

func (h *VendorPortalHandlers) CreateVendor(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	in := vendorInputFromForm(r)
	v, err := vendorportal.New(h.DB).CreateVendor(r.Context(), tenantID, in)
	if err != nil {
		h.renderPage(w, r, "vendor_edit.html", PageData{Title: "New Vendor", User: session, FlashError: err.Error(), Extra: map[string]interface{}{"Vendor": in}})
		return
	}
	http.Redirect(w, r, "/vendors/"+v.ID, http.StatusSeeOther)
}

func (h *VendorPortalHandlers) ViewVendor(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	if !h.renderVendorDetail(w, r, session, chi.URLParam(r, "id"), "", "") {
		return
	}
}

// renderVendorDetail loads vendor + documents + members and renders the detail
// page. It returns false after writing a 404 for missing/cross-tenant ids.
func (h *VendorPortalHandlers) renderVendorDetail(w http.ResponseWriter, r *http.Request, session *auth.SessionData, vendorID, inviteEmail, inviteLink string) bool {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	svc := vendorportal.New(h.DB)
	v, err := svc.GetVendor(r.Context(), tenantID, vendorID)
	if err != nil {
		if errors.Is(err, vendorportal.ErrNotFound) {
			http.NotFound(w, r)
			return false
		}
		h.vendorError(w, r, err, "Failed to load vendor")
		return false
	}
	docs, err := svc.ListDocuments(r.Context(), tenantID, vendorID)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load documents")
		return false
	}
	members, err := svc.ListVendorUsers(r.Context(), tenantID, vendorID)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load portal users")
		return false
	}
	h.renderPage(w, r, "vendor_view.html", PageData{
		Title: v.Name,
		User:  session,
		Extra: map[string]interface{}{
			"Vendor": v, "Documents": docs, "Members": members,
			"InviteEmail": inviteEmail, "InviteLink": inviteLink,
			"PortalRoles": []string{vendorportal.PortalOwner, vendorportal.PortalAdmin, vendorportal.PortalDispatcher, vendorportal.PortalViewer, vendorportal.PortalDriver},
		},
	})
	return true
}

func (h *VendorPortalHandlers) UpdateVendor(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	vendorID := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := vendorportal.New(h.DB).UpdateVendor(r.Context(), tenantID, vendorID, vendorInputFromForm(r)); err != nil {
		if errors.Is(err, vendorportal.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.vendorError(w, r, err, "Failed to update vendor")
		return
	}
	http.Redirect(w, r, "/vendors/"+vendorID, http.StatusSeeOther)
}

func (h *VendorPortalHandlers) UpdateVendorStatus(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	vendorID := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := vendorportal.New(h.DB).SetVendorStatus(r.Context(), tenantID, vendorID,
		r.PostFormValue("status"), r.PostFormValue("reason"))
	if err != nil {
		if errors.Is(err, vendorportal.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.vendorError(w, r, err, "Failed to update vendor status")
		return
	}
	http.Redirect(w, r, "/vendors/"+vendorID, http.StatusSeeOther)
}

// InviteVendorUser creates (or reuses) the login, links it to the vendor and
// mints a single-use auth token. The token link is rendered on the detail
// page because this deployment has no email delivery in the request path.
func (h *VendorPortalHandlers) InviteVendorUser(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	vendorID := chi.URLParam(r, "id")
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	svc := vendorportal.New(h.DB)
	if _, err := svc.GetVendor(r.Context(), tenantID, vendorID); err != nil {
		if errors.Is(err, vendorportal.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.vendorError(w, r, err, "Failed to load vendor")
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.PostFormValue("email")))
	name := strings.TrimSpace(r.PostFormValue("name"))
	phone := strings.TrimSpace(r.PostFormValue("phone"))
	portalRole := strings.ToUpper(strings.TrimSpace(r.PostFormValue("portal_role")))
	if email == "" {
		h.renderVendorDetail(w, r, session, vendorID, "", "")
		return
	}
	if portalRole == "" {
		portalRole = vendorportal.PortalViewer
	}
	if !vendorportal.ValidPortalRole(portalRole) {
		http.Error(w, "Unknown portal role", http.StatusBadRequest)
		return
	}

	userID, existingName, userTenant, err := svc.FindUserByEmail(r.Context(), email)
	inviteLink := ""
	switch {
	case errors.Is(err, vendorportal.ErrNotFound):
		roleID, roleErr := h.externalPortalRoleID(r.Context())
		if roleErr != nil {
			h.vendorError(w, r, roleErr, "Portal role not seeded")
			return
		}
		randomPassword, genErr := auth.GenerateSecureToken()
		if genErr != nil {
			h.vendorError(w, r, genErr, "Failed to prepare invite")
			return
		}
		if name == "" {
			name = email
		}
		u, createErr := h.Services.Users.CreateUserWithPassword(r.Context(), email, name, phone, randomPassword, roleID, domain.UserStatusActive, tenantID)
		if createErr != nil {
			h.vendorError(w, r, createErr, "Failed to create portal user")
			return
		}
		userID = u.ID.String()
		// Portal authority is vendor_users.portal_role only. users.role_id is
		// NOT NULL, so the row is created with the external role, but its
		// Casbin grants are removed: a vendor login inherits no internal
		// permission even if it later reaches an RBAC-guarded route.
		if _, err := h.DB.ExecContext(r.Context(), `DELETE FROM user_roles WHERE user_id = $1`, userID); err != nil {
			h.vendorError(w, r, err, "Failed to isolate portal user permissions")
			return
		}
		if h.AuthSrv != nil {
			_ = h.AuthSrv.DeleteRolesForUser(userID)
		}
		inviteLink, err = h.mintInviteToken(email)
		if err != nil {
			h.vendorError(w, r, err, "Failed to issue invite token")
			return
		}
	case err != nil:
		h.vendorError(w, r, err, "Failed to look up user")
		return
	default:
		if userTenant != "" && userTenant != tenantID {
			http.NotFound(w, r)
			return
		}
		if existingName != "" {
			name = existingName
		}
	}

	if _, err := svc.LinkVendorUser(r.Context(), tenantID, vendorID, userID, portalRole); err != nil {
		h.vendorError(w, r, err, "Failed to link portal user")
		return
	}
	h.renderVendorDetail(w, r, session, vendorID, email, inviteLink)
}

func (h *VendorPortalHandlers) mintInviteToken(email string) (string, error) {
	if h.InviteTokens == nil {
		return "", errors.New("invite tokens are not configured")
	}
	token, err := h.InviteTokens.Create(email)
	if err != nil {
		return "", err
	}
	return "/vendor-invite?token=" + url.QueryEscape(token), nil
}

// externalPortalRoleID finds the seeded external-user role (customer). Vendor
// logins deliberately get the least-privileged external role; portal authority
// comes from vendor_users.portal_role, not from this role.
func (h *VendorPortalHandlers) externalPortalRoleID(ctx context.Context) (int64, error) {
	var id int64
	err := h.DB.QueryRowContext(ctx, `SELECT id FROM roles WHERE name = 'customer'`).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("customer role missing: %w", err)
	}
	return id, nil
}

func (h *VendorPortalHandlers) ReviewVendorDocument(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	vendorID := chi.URLParam(r, "id")
	docID := chi.URLParam(r, "docID")
	session, _ := h.getUserFromContext(r)
	reviewer := ""
	if session != nil {
		reviewer = session.UserID
	}
	if reviewer == "" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := vendorportal.New(h.DB).ReviewDocument(r.Context(), tenantID, vendorID, docID,
		reviewer, r.PostFormValue("status"), r.PostFormValue("reason"))
	if err != nil {
		if errors.Is(err, vendorportal.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		h.vendorError(w, r, err, "Failed to review document")
		return
	}
	http.Redirect(w, r, "/vendors/"+vendorID, http.StatusSeeOther)
}

// ── external portal ────────────────────────────────────────────────────────

func (h *VendorPortalHandlers) PortalDashboard(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	m := VendorMembershipFromContext(r.Context())
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	dash, err := vendorportal.New(h.DB).Dashboard(r.Context(), tenantID, m)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load dashboard")
		return
	}
	h.renderPage(w, r, "vendor_portal_dashboard.html", PageData{
		Title: "Vendor Dashboard",
		User:  session,
		Extra: h.withBrand(r.Context(), map[string]interface{}{"Dashboard": dash, "Membership": m}),
	})
}

func (h *VendorPortalHandlers) PortalBids(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	m := VendorMembershipFromContext(r.Context())
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	svc := vendorportal.New(h.DB)
	bids, err := svc.VendorBids(r.Context(), tenantID, m.VendorID)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load bids")
		return
	}
	opps, err := svc.OpenOpportunities(r.Context(), tenantID, 20)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load opportunities")
		return
	}
	h.renderPage(w, r, "vendor_portal_bids.html", PageData{
		Title: "My Bids",
		User:  session,
		Extra: h.withBrand(r.Context(), map[string]interface{}{
			"Bids": bids, "Opportunities": opps, "Membership": m,
			"CanBid": m.Allows(vendorportal.ActionBidWrite),
		}),
	})
}

func (h *VendorPortalHandlers) PortalSubmitBid(w http.ResponseWriter, r *http.Request) {
	m := VendorMembershipFromContext(r.Context())
	if !m.Allows(vendorportal.ActionBidWrite) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	entityType := strings.ToUpper(strings.TrimSpace(r.PostFormValue("entity_type")))
	entityID := strings.TrimSpace(r.PostFormValue("entity_id"))
	amount, _ := strconv.ParseFloat(r.PostFormValue("amount"), 64)
	transitDays, _ := strconv.Atoi(r.PostFormValue("transit_days"))
	remarks := r.PostFormValue("remarks")

	var err error
	switch entityType {
	case vendorportal.EntityRFQ:
		_, err = vendorportal.New(h.DB).SubmitRFQBid(r.Context(), tenantID, m.VendorID, m.UserID, entityID, amount, transitDays, 1, remarks)
	case vendorportal.EntityLoadBoard:
		_, err = vendorportal.New(h.DB).SubmitLoadBoardBid(r.Context(), tenantID, m.VendorID, m.UserID, entityID, amount, remarks)
	default:
		err = fmt.Errorf("%w: unknown entity type", vendorportal.ErrInvalidInput)
	}
	if err != nil {
		h.portalFormError(w, r, err)
		return
	}
	http.Redirect(w, r, "/vendor-portal/bids", http.StatusSeeOther)
}

func (h *VendorPortalHandlers) PortalDocuments(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	m := VendorMembershipFromContext(r.Context())
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	docs, err := vendorportal.New(h.DB).ListDocuments(r.Context(), tenantID, m.VendorID)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load documents")
		return
	}
	h.renderPage(w, r, "vendor_portal_documents.html", PageData{
		Title: "My Documents",
		User:  session,
		Extra: h.withBrand(r.Context(), map[string]interface{}{
			"Documents": docs, "Membership": m,
			"CanUpload":     m.Allows(vendorportal.ActionDocumentWrite),
			"DocumentTypes": []string{"GST_CERTIFICATE", "PAN_CARD", "TRANSPORT_LICENSE", "INSURANCE", "AGREEMENT", "BANK_PROOF", "OTHER"},
		}),
	})
}

func (h *VendorPortalHandlers) PortalUploadDocument(w http.ResponseWriter, r *http.Request) {
	m := VendorMembershipFromContext(r.Context())
	if !m.Allows(vendorportal.ActionDocumentWrite) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	r.Body = http.MaxBytesReader(w, r.Body, maxMultipartBodyBytes)
	if strings.Contains(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	} else if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	fileURL := strings.TrimSpace(r.PostFormValue("file_url"))
	if file, _, err := r.FormFile("file"); err == nil {
		defer func() { _ = file.Close() }()
		uploadDir := "uploads"
		if h.Config != nil && h.Config.UploadDir != "" {
			uploadDir = h.Config.UploadDir
		}
		saved, saveErr := saveVendorDocument(file, uploadDir, m.VendorID)
		if saveErr != nil {
			h.portalFormError(w, r, saveErr)
			return
		}
		fileURL = saved
	}
	if fileURL != "" && !strings.HasPrefix(fileURL, "/") &&
		!strings.HasPrefix(fileURL, "http://") && !strings.HasPrefix(fileURL, "https://") {
		h.portalFormError(w, r, fmt.Errorf("%w: file url must be http(s) or site-relative", vendorportal.ErrInvalidInput))
		return
	}

	var issued, expires *time.Time
	if t, err := time.Parse("2006-01-02", r.PostFormValue("issued_at")); err == nil {
		issued = &t
	}
	if t, err := time.Parse("2006-01-02", r.PostFormValue("expires_at")); err == nil {
		expires = &t
	}
	_, err := vendorportal.New(h.DB).AddDocument(r.Context(), tenantID, m.VendorID, vendorportal.DocumentInput{
		DocumentType:   r.PostFormValue("document_type"),
		DocumentNumber: r.PostFormValue("document_number"),
		FileURL:        fileURL,
		IssuedAt:       issued,
		ExpiresAt:      expires,
	})
	if err != nil {
		h.portalFormError(w, r, err)
		return
	}
	http.Redirect(w, r, "/vendor-portal/documents", http.StatusSeeOther)
}

func (h *VendorPortalHandlers) PortalProfile(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	m := VendorMembershipFromContext(r.Context())
	tenantID := string(shared.TenantIDFromContext(r.Context()))
	svc := vendorportal.New(h.DB)

	if r.Method == http.MethodPost {
		if !m.Allows(vendorportal.ActionProfileWrite) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := svc.UpdateContact(r.Context(), tenantID, m.VendorID, vendorportal.ContactInput{
			ContactPerson: r.PostFormValue("contact_person"),
			ContactEmail:  r.PostFormValue("contact_email"),
			ContactPhone:  r.PostFormValue("contact_phone"),
			Address:       r.PostFormValue("address"),
			City:          r.PostFormValue("city"),
			State:         r.PostFormValue("state"),
			Pincode:       r.PostFormValue("pincode"),
		}); err != nil {
			h.portalFormError(w, r, err)
			return
		}
		if !wantsJSON(r) {
			http.Redirect(w, r, "/vendor-portal/profile", http.StatusSeeOther)
			return
		}
	}

	v, err := svc.GetVendor(r.Context(), tenantID, m.VendorID)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load profile")
		return
	}
	members, err := svc.ListVendorUsers(r.Context(), tenantID, m.VendorID)
	if err != nil {
		h.vendorError(w, r, err, "Failed to load portal users")
		return
	}
	if wantsJSON(r) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"vendor": v, "membership": m, "members": members,
		})
		return
	}
	h.renderPage(w, r, "vendor_portal_profile.html", PageData{
		Title: "Vendor Profile",
		User:  session,
		Extra: h.withBrand(r.Context(), map[string]interface{}{
			"Vendor": v, "Membership": m, "Members": members,
			"CanEdit": m.Allows(vendorportal.ActionProfileWrite),
		}),
	})
}

// ── invite redemption (public: the token is the credential) ────────────────

func (h *VendorPortalHandlers) InviteAcceptPage(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		http.Error(w, "Invite token required", http.StatusBadRequest)
		return
	}
	h.renderAuthPage(w, r, "vendor_invite.html", PageData{Title: "Accept Vendor Invite", Extra: map[string]interface{}{"Token": token}})
}

func (h *VendorPortalHandlers) AcceptInvite(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	token := r.PostFormValue("token")
	password := r.PostFormValue("password")
	if r.PostFormValue("confirm") != password {
		h.renderAuthPage(w, r, "vendor_invite.html", PageData{Title: "Accept Vendor Invite", FlashError: "Passwords do not match.", Extra: map[string]interface{}{"Token": token}})
		return
	}
	if err := auth.ValidatePassword(password); err != nil {
		h.renderAuthPage(w, r, "vendor_invite.html", PageData{Title: "Accept Vendor Invite", FlashError: err.Error(), Extra: map[string]interface{}{"Token": token}})
		return
	}
	if h.InviteTokens == nil {
		http.Error(w, "Invite tokens are not configured", http.StatusInternalServerError)
		return
	}
	email, ok := h.InviteTokens.Consume(token)
	if !ok {
		h.renderAuthPage(w, r, "vendor_invite.html", PageData{Title: "Accept Vendor Invite", FlashError: "This invite link is invalid or has expired."})
		return
	}
	svc := vendorportal.New(h.DB)
	userID, _, _, err := svc.FindUserByEmail(r.Context(), email)
	if err != nil {
		h.renderAuthPage(w, r, "vendor_invite.html", PageData{Title: "Accept Vendor Invite", FlashError: "This invite is no longer valid."})
		return
	}
	hasMembership, err := svc.UserHasVendorMembership(r.Context(), userID)
	if err != nil || !hasMembership {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if err := svc.SetUserPassword(r.Context(), userID, password); err != nil {
		h.renderAuthPage(w, r, "vendor_invite.html", PageData{Title: "Accept Vendor Invite", FlashError: err.Error(), Extra: map[string]interface{}{"Token": token}})
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ── helpers ────────────────────────────────────────────────────────────────

func vendorInputFromForm(r *http.Request) vendorportal.VendorInput {
	return vendorportal.VendorInput{
		VendorCode:    r.PostFormValue("vendor_code"),
		Name:          r.PostFormValue("name"),
		VendorType:    r.PostFormValue("vendor_type"),
		ContactPerson: r.PostFormValue("contact_person"),
		ContactEmail:  r.PostFormValue("contact_email"),
		ContactPhone:  r.PostFormValue("contact_phone"),
		GSTIN:         r.PostFormValue("gstin"),
		PAN:           r.PostFormValue("pan"),
		Address:       r.PostFormValue("address"),
		City:          r.PostFormValue("city"),
		State:         r.PostFormValue("state"),
		Pincode:       r.PostFormValue("pincode"),
	}
}

func (h *VendorPortalHandlers) vendorError(w http.ResponseWriter, r *http.Request, err error, msg string) {
	slog.Error("vendor portal request failed", "message", msg, "error", err)
	http.Error(w, msg, http.StatusInternalServerError)
}

// portalFormError re-renders the active portal page with a flash instead of
// leaking database errors to the vendor.
func (h *VendorPortalHandlers) portalFormError(w http.ResponseWriter, r *http.Request, err error) {
	msg := err.Error()
	switch {
	case errors.Is(err, vendorportal.ErrInvalidInput), errors.Is(err, vendorportal.ErrDuplicate),
		errors.Is(err, vendorportal.ErrBiddingClosed), errors.Is(err, vendorportal.ErrVendorClosed):
		http.Error(w, msg, http.StatusBadRequest)
	case errors.Is(err, vendorportal.ErrNotFound):
		http.NotFound(w, r)
	default:
		slog.Error("vendor portal write failed", "error", err)
		http.Error(w, "Request failed", http.StatusInternalServerError)
	}
}

var vendorDocExt = map[string]string{
	"application/pdf": ".pdf",
	"image/png":       ".png",
	"image/jpeg":      ".jpg",
}

// saveVendorDocument stores an uploaded compliance file under the upload dir
// and returns its public URL. The vendor id comes from the session membership,
// never from the request, so one vendor cannot write into another's folder.
func saveVendorDocument(file io.Reader, uploadDir, vendorID string) (string, error) {
	vendorDir := filepath.Base(vendorID)
	subdir := filepath.Join(uploadDir, "vendor-docs", vendorDir)
	if err := os.MkdirAll(subdir, 0o750); err != nil {
		return "", err
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	if err != nil && err != io.ErrUnexpectedEOF {
		return "", err
	}
	head = head[:n]
	ext, ok := vendorDocExt[http.DetectContentType(head)]
	if !ok {
		return "", fmt.Errorf("unsupported document type: %s", http.DetectContentType(head))
	}
	filename := uuid.NewString() + ext
	out, err := os.Create(filepath.Join(subdir, filename))
	if err != nil {
		return "", err
	}
	defer func() { _ = out.Close() }()
	if _, err := io.Copy(out, io.MultiReader(strings.NewReader(string(head)), file)); err != nil {
		return "", err
	}
	return "/uploads/vendor-docs/" + vendorDir + "/" + filename, nil
}
