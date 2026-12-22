package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/auth"
	"transport-app/internal/shared"
	"transport-app/internal/vendorportal"
)

func vendorTestRouter(t *testing.T, db *sql.DB, authSrv auth.AuthorizationService, invites *auth.ResetTokenStore) (*App, chi.Router) {
	t.Helper()
	app := newCustomersSelectedApp(t, db, authSrv)
	if invites == nil {
		invites = auth.NewResetTokenStore(time.Hour)
	}
	app.VendorPortal = NewVendorPortalHandlers(app, invites)
	r := chi.NewRouter()
	r.Route("/vendors", app.VendorPortal.Routes)
	r.Route("/vendor-portal", app.VendorPortal.PortalRoutes)
	r.Get("/vendor-invite", app.VendorPortal.InviteAcceptPage)
	r.Post("/vendor-invite", app.VendorPortal.AcceptInvite)
	return app, r
}

func vendorSession(r *http.Request, tenant, userID, role string) *http.Request {
	ctx := shared.ContextWithTenantID(r.Context(), shared.TenantID(tenant))
	ctx = context.WithValue(ctx, auth.ContextUser, &auth.SessionData{UserID: userID, Role: role, Name: userID})
	return r.WithContext(ctx)
}

func vendorGet(r chi.Router, path, tenant, userID, role string) *httptest.ResponseRecorder {
	req := vendorSession(httptest.NewRequest(http.MethodGet, path, nil), tenant, userID, role)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func vendorPostForm(r chi.Router, path, tenant, userID, role string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = vendorSession(req, tenant, userID, role)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func seedUserDirect(t *testing.T, db *sql.DB, tenant, id, email string, roleID int64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO users (id,email,password_hash,name,role_id,status,tenant_id)
		VALUES ($1,$2,'x',$3,$4,'active',$5)`, id, email, email, roleID, tenant)
	require.NoError(t, err)
}

func seedVendorDirect(t *testing.T, db *sql.DB, tenant, id, code, name string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vendors (id, tenant_id, vendor_code, name, vendor_type, status)
		VALUES ($1,$2,$3,$4,'CARRIER','ACTIVE')`, id, tenant, code, name)
	require.NoError(t, err)
}

func linkVendorUserDirect(t *testing.T, db *sql.DB, tenant, vendorID, userID, role string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vendor_users (id, tenant_id, vendor_id, user_id, portal_role, status)
		VALUES ($1,$2,$3,$4,$5,'ACTIVE')`, "vu-"+userID, tenant, vendorID, userID, role)
	require.NoError(t, err)
}

func customerRoleIDForTest(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var id int64
	require.NoError(t, db.QueryRow(`SELECT id FROM roles WHERE name='customer'`).Scan(&id))
	return id
}

// TestVendorUserCannotAccessInternalRoutes is the security keystone: a portal
// login must pass vendor_users, not internal RBAC.
func TestVendorUserCannotAccessInternalRoutes(t *testing.T) {
	db := newCustomersSelectedDB(t)
	customerRole := customerRoleIDForTest(t, db)
	seedVendorDirect(t, db, "1", "v-sec", "VND-SEC", "Secure Carrier")
	seedUserDirect(t, db, "1", "u-vendor", "vendor@carrier.test", customerRole)
	seedUserDirect(t, db, "1", "u-dispatch", "dispatch@avandab.test", 2)
	linkVendorUserDirect(t, db, "1", "v-sec", "u-vendor", vendorportal.PortalOwner)

	authSrv, err := auth.NewCasbinAuthorizationService(db)
	require.NoError(t, err)
	_, r := vendorTestRouter(t, db, authSrv, nil)

	internal := vendorGet(r, "/vendors", "1", "u-vendor", "customer")
	assert.Equal(t, http.StatusForbidden, internal.Code, "vendor OWNER must not inherit customers:read")
	portal := vendorGet(r, "/vendor-portal/", "1", "u-vendor", "customer")
	assert.Equal(t, http.StatusOK, portal.Code, portal.Body.String())

	// Internal RBAC still works for a real internal role.
	allowed := vendorGet(r, "/vendors", "1", "u-dispatch", "dispatcher")
	assert.Equal(t, http.StatusOK, allowed.Code, allowed.Body.String())
}

func TestVendorPortalGuardRejectsNonVendorAndCrossTenant(t *testing.T) {
	db := newCustomersSelectedDB(t)
	customerRole := customerRoleIDForTest(t, db)
	seedVendorDirect(t, db, "1", "v-guard", "VND-GUARD", "Guard Carrier")
	seedUserDirect(t, db, "1", "u-linked", "linked@carrier.test", customerRole)
	seedUserDirect(t, db, "1", "u-stranger", "stranger@carrier.test", customerRole)
	linkVendorUserDirect(t, db, "1", "v-guard", "u-linked", vendorportal.PortalViewer)
	_, r := vendorTestRouter(t, db, nil, nil)

	noVendor := vendorGet(r, "/vendor-portal/", "1", "u-stranger", "customer")
	assert.Equal(t, http.StatusForbidden, noVendor.Code)

	otherTenant := vendorGet(r, "/vendor-portal/", "2", "u-linked", "customer")
	assert.Equal(t, http.StatusForbidden, otherTenant.Code, "membership is tenant-scoped")

	ok := vendorGet(r, "/vendor-portal/", "1", "u-linked", "customer")
	assert.Equal(t, http.StatusOK, ok.Code, ok.Body.String())
}

func TestVendorDetailCrossTenantIs404(t *testing.T) {
	db := newCustomersSelectedDB(t)
	seedVendorDirect(t, db, "1", "v-tenant", "VND-TENANT", "Tenant Carrier")
	_, r := vendorTestRouter(t, db, nil, nil)

	other := vendorGet(r, "/vendors/v-tenant", "2", "admin", "admin")
	assert.Equal(t, http.StatusNotFound, other.Code, "cross-tenant ids must look missing")

	own := vendorGet(r, "/vendors/v-tenant", "1", "admin", "admin")
	assert.Equal(t, http.StatusOK, own.Code, own.Body.String())
}

func TestVendorInviteTokenIsSingleUse(t *testing.T) {
	db := newCustomersSelectedDB(t)
	_, r := vendorTestRouter(t, db, nil, auth.NewResetTokenStore(time.Hour))
	seedVendorDirect(t, db, "1", "v-invite", "VND-INV", "Invite Carrier")

	invite := vendorPostForm(r, "/vendors/v-invite/users", "1", "admin", "admin", url.Values{
		"email":       {"invitee@carrier.test"},
		"name":        {"Invitee"},
		"portal_role": {"OWNER"},
	})
	require.Equal(t, http.StatusOK, invite.Code, invite.Body.String())
	m := regexp.MustCompile(`token=([A-Za-z0-9._~%-]+)`).FindStringSubmatch(invite.Body.String())
	require.Len(t, m, 2, "invite link must be rendered: %s", invite.Body.String())
	token, err := url.QueryUnescape(m[1])
	require.NoError(t, err)

	accept := vendorPostForm(r, "/vendor-invite", "1", "", "", url.Values{
		"token": {token}, "password": {"Str0ngPass!"}, "confirm": {"Str0ngPass!"},
	})
	assert.Equal(t, http.StatusSeeOther, accept.Code, accept.Body.String())

	var hash string
	require.NoError(t, db.QueryRow(`SELECT password_hash FROM users WHERE email='invitee@carrier.test'`).Scan(&hash))
	assert.NoError(t, auth.CheckPassword("Str0ngPass!", hash))

	var roleGrants int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM user_roles WHERE user_id=(SELECT id FROM users WHERE email='invitee@carrier.test')`).Scan(&roleGrants))
	assert.Zero(t, roleGrants, "vendor login keeps no internal RBAC grant")

	replay := vendorPostForm(r, "/vendor-invite", "1", "", "", url.Values{
		"token": {token}, "password": {"OtherPass1"}, "confirm": {"OtherPass1"},
	})
	assert.NotEqual(t, http.StatusSeeOther, replay.Code, "token must not redeem twice")
	assert.Contains(t, replay.Body.String(), "invalid or has expired")
}

func TestVendorPortalBidUsesMembershipAndRoleGates(t *testing.T) {
	db := newCustomersSelectedDB(t)
	customerRole := customerRoleIDForTest(t, db)
	seedVendorDirect(t, db, "1", "v-a", "VND-A", "Carrier A")
	seedVendorDirect(t, db, "1", "v-b", "VND-B", "Carrier B")
	seedUserDirect(t, db, "1", "u-a", "a@carrier.test", customerRole)
	seedUserDirect(t, db, "1", "u-b", "b@carrier.test", customerRole)
	linkVendorUserDirect(t, db, "1", "v-a", "u-a", vendorportal.PortalDispatcher)
	linkVendorUserDirect(t, db, "1", "v-b", "u-b", vendorportal.PortalViewer)

	future := time.Now().Add(48 * time.Hour).Format("2006-01-02 15:04:05")
	_, err := db.Exec(`INSERT INTO rfqs (id, tenant_id, rfq_number, title, origin_city, destination_city,
		vehicle_type_required, pickup_date, delivery_deadline, bid_deadline, status)
		VALUES ('rfq-h','1','RFQ-H','Handler RFQ','Pune','Mumbai','TRUCK',$1,$1,$1,'OPEN')`, future)
	require.NoError(t, err)
	_, r := vendorTestRouter(t, db, nil, nil)

	post := vendorPostForm(r, "/vendor-portal/bids", "1", "u-a", "customer", url.Values{
		"entity_type": {"RFQ"}, "entity_id": {"rfq-h"}, "amount": {"1500"},
		"transit_days": {"2"}, "vendor_id": {"v-b"}, "tenant_id": {"2"},
	})
	assert.Equal(t, http.StatusSeeOther, post.Code, post.Body.String())

	var vendorID, userID, tenantID string
	require.NoError(t, db.QueryRow(`SELECT vendor_id, vendor_user_id, tenant_id FROM rfq_bids WHERE rfq_id='rfq-h'`).
		Scan(&vendorID, &userID, &tenantID))
	assert.Equal(t, "v-a", vendorID, "vendor identity comes from membership, not the form")
	assert.Equal(t, "u-a", userID)
	assert.Equal(t, "1", tenantID)

	viewer := vendorPostForm(r, "/vendor-portal/bids", "1", "u-b", "customer", url.Values{
		"entity_type": {"RFQ"}, "entity_id": {"rfq-h"}, "amount": {"1400"}, "transit_days": {"2"},
	})
	assert.Equal(t, http.StatusForbidden, viewer.Code, "VIEWER cannot bid")
	var count int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM rfq_bids WHERE rfq_id='rfq-h'`).Scan(&count))
	assert.Equal(t, 1, count)

	req := vendorSession(httptest.NewRequest(http.MethodGet, "/vendor-portal/profile", nil), "1", "u-a", "customer")
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Header().Get("Content-Type"), "application/json")
	assert.Contains(t, rr.Body.String(), `"PortalRole":"DISPATCHER"`)
	assert.Contains(t, rr.Body.String(), `"ID":"v-a"`)
	assert.NotContains(t, rr.Body.String(), "v-b")
}
