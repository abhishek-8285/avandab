package vendorportal

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// newVendorDB opens a fresh migrated in-memory database for one test.
func newVendorDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:vendorportal_%d?mode=memory&cache=shared&_pragma=journal_mode(WAL)", time.Now().UnixNano()))
	require.NoError(t, err)
	goose.SetLogger(goose.NopLogger())
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, "../../db/migrations"), "migrate")
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedTenant(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ($1,$2,$3)`, id, "Tenant "+id, "slug-"+id)
	require.NoError(t, err)
}

func seedVendor(t *testing.T, db *sql.DB, tenantID, name string) *Vendor {
	t.Helper()
	seedTenant(t, db, tenantID)
	v, err := New(db).CreateVendor(context.Background(), tenantID, VendorInput{Name: name, VendorType: "CARRIER"})
	require.NoError(t, err)
	return v
}

func seedVendorUser(t *testing.T, db *sql.DB, tenantID, vendorID, email string, role int64) string {
	t.Helper()
	seedTenant(t, db, tenantID)
	id := "u-" + strings.ReplaceAll(email, "@", "-")
	_, err := db.Exec(`INSERT INTO users (id,email,password_hash,name,role_id,status,tenant_id)
		VALUES ($1,$2,'x',$3,$4,'active',$5)`, id, email, email, role, tenantID)
	require.NoError(t, err)
	return id
}

func customerRoleID(t *testing.T, db *sql.DB) int64 {
	t.Helper()
	var id int64
	require.NoError(t, db.QueryRow(`SELECT id FROM roles WHERE name='customer'`).Scan(&id))
	return id
}

func TestVendorTenantIsolationAndSoftDelete(t *testing.T) {
	db := newVendorDB(t)
	ctx := context.Background()
	svc := New(db)
	seedTenant(t, db, "vp-a")
	seedTenant(t, db, "vp-b")

	v, err := svc.CreateVendor(ctx, "vp-a", VendorInput{Name: "Alpha Carriers"})
	require.NoError(t, err)
	assert.NotEmpty(t, v.VendorCode, "blank code is generated")

	_, err = svc.GetVendor(ctx, "vp-b", v.ID)
	assert.ErrorIs(t, err, ErrNotFound, "cross-tenant detail must look missing")

	list, total, err := svc.ListVendors(ctx, "vp-b", "", "", 20, 0)
	require.NoError(t, err)
	assert.Empty(t, list)
	assert.Zero(t, total)

	require.NoError(t, svc.SetVendorStatus(ctx, "vp-a", v.ID, VendorStatusDeleted, "duplicate record"))
	list, _, err = svc.ListVendors(ctx, "vp-a", "", "", 20, 0)
	require.NoError(t, err)
	assert.Empty(t, list, "soft-deleted vendors are hidden by default")
	list, _, err = svc.ListVendors(ctx, "vp-a", "", VendorStatusDeleted, 20, 0)
	require.NoError(t, err)
	assert.Len(t, list, 1, "explicit status still shows the row for audit")
}

func TestVendorBlacklistLifecycle(t *testing.T) {
	db := newVendorDB(t)
	ctx := context.Background()
	svc := New(db)
	v := seedVendor(t, db, "vp-bl", "Blacklist Carrier")

	require.NoError(t, svc.SetVendorStatus(ctx, "vp-bl", v.ID, VendorStatusBlacklisted, "docs forged"))
	got, err := svc.GetVendor(ctx, "vp-bl", v.ID)
	require.NoError(t, err)
	assert.Equal(t, VendorStatusBlacklisted, got.Status)
	assert.Equal(t, "docs forged", got.BlacklistReason)
	assert.NotNil(t, got.BlacklistedAt)

	require.NoError(t, svc.SetVendorStatus(ctx, "vp-bl", v.ID, VendorStatusActive, ""))
	got, err = svc.GetVendor(ctx, "vp-bl", v.ID)
	require.NoError(t, err)
	assert.Equal(t, VendorStatusActive, got.Status)
	assert.Empty(t, got.BlacklistReason)
	assert.Nil(t, got.BlacklistedAt)
}

func TestMembershipTenantIsolationAndPortalRoles(t *testing.T) {
	db := newVendorDB(t)
	ctx := context.Background()
	svc := New(db)
	v1 := seedVendor(t, db, "vp-m1", "Carrier One")
	v2 := seedVendor(t, db, "vp-m2", "Carrier Two")
	role := customerRoleID(t, db)
	u1 := seedVendorUser(t, db, "vp-m1", v1.ID, "one@carrier.test", role)
	u2 := seedVendorUser(t, db, "vp-m2", v2.ID, "two@carrier.test", role)

	_, err := svc.LinkVendorUser(ctx, "vp-m1", v1.ID, u1, PortalOwner)
	require.NoError(t, err)
	_, err = svc.LinkVendorUser(ctx, "vp-m2", v2.ID, u2, PortalDispatcher)
	require.NoError(t, err)

	m1, err := svc.MembershipForUser(ctx, "vp-m1", u1)
	require.NoError(t, err)
	assert.Equal(t, v1.ID, m1.VendorID)
	assert.Equal(t, PortalOwner, m1.PortalRole)
	assert.True(t, m1.Allows(ActionDocumentWrite))

	// A suspended/blacklisted vendor blocks every portal action, not only
	// bids: documents and profile edits go through Membership.Allows too.
	require.NoError(t, svc.SetVendorStatus(ctx, "vp-m1", v1.ID, VendorStatusSuspended, "kyc pending"))
	m1, err = svc.MembershipForUser(ctx, "vp-m1", u1)
	require.NoError(t, err)
	assert.False(t, m1.Allows(ActionDocumentWrite), "suspended vendor cannot upload documents")
	assert.False(t, m1.Allows(ActionProfileWrite), "suspended vendor cannot edit profile")
	require.NoError(t, svc.SetVendorStatus(ctx, "vp-m1", v1.ID, VendorStatusBlacklisted, "fraud"))
	m1, err = svc.MembershipForUser(ctx, "vp-m1", u1)
	require.NoError(t, err)
	assert.False(t, m1.Allows(ActionDocumentWrite), "blacklisted vendor cannot upload documents")

	_, err = svc.MembershipForUser(ctx, "vp-m2", u1)
	assert.ErrorIs(t, err, ErrNotFound, "membership never crosses tenants")

	// Portal roles are independent of any internal role: the same user id
	// resolves to the vendor role stored in vendor_users.
	assert.True(t, PortalAllows(PortalOwner, ActionProfileWrite))
	assert.True(t, PortalAllows(PortalDispatcher, ActionBidWrite))
	assert.False(t, PortalAllows(PortalDispatcher, ActionProfileWrite))
	assert.False(t, PortalAllows(PortalViewer, ActionBidWrite))
	assert.False(t, PortalAllows("accountant", ActionBidWrite), "internal role names are not portal roles")
}

func TestDocumentsExpirySweepAndCrossVendorIsolation(t *testing.T) {
	db := newVendorDB(t)
	ctx := context.Background()
	svc := New(db)
	v1 := seedVendor(t, db, "vp-d1", "Docs One")
	v2 := seedVendor(t, db, "vp-d2", "Docs Two")
	yesterday := time.Now().Add(-24 * time.Hour)
	sixtyDays := time.Now().Add(60 * 24 * time.Hour)

	expired, err := svc.AddDocument(ctx, "vp-d1", v1.ID, DocumentInput{DocumentType: "INSURANCE", ExpiresAt: &yesterday, FileURL: "/uploads/a.pdf"})
	require.NoError(t, err)
	valid, err := svc.AddDocument(ctx, "vp-d1", v1.ID, DocumentInput{DocumentType: "PAN_CARD", ExpiresAt: &sixtyDays, FileURL: "/uploads/b.pdf"})
	require.NoError(t, err)
	otherTenant, err := svc.AddDocument(ctx, "vp-d2", v2.ID, DocumentInput{DocumentType: "INSURANCE", ExpiresAt: &yesterday})
	require.NoError(t, err)

	// Simulate a document that expired after it was verified.
	_, err = db.Exec(`UPDATE vendor_documents SET verification_status='VERIFIED' WHERE id IN ($1,$2)`, expired.ID, otherTenant.ID)
	require.NoError(t, err)

	_, err = svc.GetDocument(ctx, "vp-d1", v2.ID, expired.ID)
	assert.ErrorIs(t, err, ErrNotFound, "document ids are vendor-scoped")

	require.NoError(t, svc.ReviewDocument(ctx, "vp-d1", v1.ID, valid.ID, "reviewer", DocVerified, ""))
	n, err := svc.SweepExpiredDocuments(ctx, "vp-d1", time.Now())
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	gotExpired, err := svc.GetDocument(ctx, "vp-d1", v1.ID, expired.ID)
	require.NoError(t, err)
	assert.Equal(t, DocExpired, gotExpired.VerificationStatus)
	gotValid, err := svc.GetDocument(ctx, "vp-d1", v1.ID, valid.ID)
	require.NoError(t, err)
	assert.Equal(t, DocVerified, gotValid.VerificationStatus, "non-expired verified doc is untouched")

	var tenant2Expired int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM vendor_documents WHERE tenant_id='vp-d2' AND verification_status='EXPIRED'`).Scan(&tenant2Expired))
	assert.Zero(t, tenant2Expired, "sweep is tenant-scoped")

	// The background worker discovers every tenant with an expiring document.
	n, err = svc.SweepExpiredDocumentsAllTenants(ctx, time.Now())
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM vendor_documents WHERE tenant_id='vp-d2' AND verification_status='EXPIRED'`).Scan(&tenant2Expired))
	assert.Equal(t, 1, tenant2Expired)

	assert.Equal(t, ExpiryExpired, ExpiryState(*gotExpired, time.Now()))
	assert.Equal(t, ExpiryValid, ExpiryState(*gotValid, time.Now()))
	assert.Equal(t, ExpiryNone, ExpiryState(VendorDocument{}, time.Now()))
}

func TestBidVendorLinkageAndScopedReads(t *testing.T) {
	db := newVendorDB(t)
	ctx := context.Background()
	svc := New(db)
	v1 := seedVendor(t, db, "vp-b1", "Bid Carrier One")
	v2 := seedVendor(t, db, "vp-b2", "Bid Carrier Two")
	v3 := seedVendor(t, db, "vp-b1", "Bid Carrier Three")
	role := customerRoleID(t, db)
	u1 := seedVendorUser(t, db, "vp-b1", v1.ID, "bid1@carrier.test", role)
	u2 := seedVendorUser(t, db, "vp-b2", v2.ID, "bid2@carrier.test", role)
	u3 := seedVendorUser(t, db, "vp-b1", v3.ID, "bid3@carrier.test", role)

	future := time.Now().Add(48 * time.Hour).Format("2006-01-02 15:04:05")
	_, err := db.Exec(`INSERT INTO customers (id,name,phone,tenant_id) VALUES ('cust-1','Shipper','9999999999','vp-b1')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO routes (id,source,destination,distance,estimated_hours,standard_fare,tenant_id)
		VALUES ('rt-1','Pune','Mumbai',150,3,5000,'vp-b1')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO bookings (id,booking_number,customer_id,pickup_date,route_id,vehicle_type,price,tenant_id)
		VALUES ('bk-1','BK-1','cust-1',$1,'rt-1','TRUCK',5000,'vp-b1')`, future)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO rfqs (id, tenant_id, rfq_number, title, origin_city, destination_city,
		vehicle_type_required, pickup_date, delivery_deadline, bid_deadline, status)
		VALUES ('rfq-open','vp-b1','RFQ-1','Pune to Mumbai','Pune','Mumbai','TRUCK',$1,$1,$1,'OPEN')`, future)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO rfqs (id, tenant_id, rfq_number, title, origin_city, destination_city,
		vehicle_type_required, pickup_date, delivery_deadline, bid_deadline, status)
		VALUES ('rfq-closed','vp-b1','RFQ-2','Closed','Pune','Nashik','TRUCK',$1,$1,$1,'CLOSED')`, future)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO load_board_listings (id, tenant_id, origin_city, destination_city,
		vehicle_type_required, target_rate, max_rate, expires_at, booking_id)
		VALUES ('lb-open','vp-b1','Pune','Delhi','TRUCK',1000,1500,$1,'bk-1')`, future)
	require.NoError(t, err)

	bidID, err := svc.SubmitRFQBid(ctx, "vp-b1", v1.ID, u1, "rfq-open", 1200, 2, 1, "can load today")
	require.NoError(t, err)
	_, err = svc.SubmitRFQBid(ctx, "vp-b1", v1.ID, u1, "rfq-open", 1100, 2, 1, "duplicate")
	assert.ErrorIs(t, err, ErrDuplicate)
	_, err = svc.SubmitRFQBid(ctx, "vp-b1", v1.ID, u1, "rfq-closed", 1100, 2, 1, "")
	assert.ErrorIs(t, err, ErrBiddingClosed)
	_, err = svc.SubmitRFQBid(ctx, "vp-b2", v2.ID, u2, "rfq-open", 1000, 2, 1, "")
	assert.ErrorIs(t, err, ErrNotFound, "another tenant's vendor cannot even see the RFQ")
	_, err = svc.SubmitRFQBid(ctx, "vp-b1", v3.ID, u3, "rfq-open", 1000, 2, 1, "")
	require.NoError(t, err, "second vendor in the tenant may bid on the same RFQ")
	_, err = svc.SubmitRFQBid(ctx, "vp-b1", v3.ID, u3, "rfq-open", 900, 2, 1, "")
	assert.ErrorIs(t, err, ErrDuplicate, "duplicate guard is per vendor")

	lbBid, err := svc.SubmitLoadBoardBid(ctx, "vp-b1", v1.ID, u1, "lb-open", 1400, "available")
	require.NoError(t, err)

	var vendorID, userID string
	require.NoError(t, db.QueryRow(`SELECT vendor_id, vendor_user_id FROM rfq_bids WHERE id=$1`, bidID).Scan(&vendorID, &userID))
	assert.Equal(t, v1.ID, vendorID)
	assert.Equal(t, u1, userID)
	require.NoError(t, db.QueryRow(`SELECT vendor_id FROM load_board_bids WHERE id=$1`, lbBid).Scan(&vendorID))
	assert.Equal(t, v1.ID, vendorID)

	bids, err := svc.VendorBids(ctx, "vp-b1", v1.ID)
	require.NoError(t, err)
	assert.Len(t, bids, 2, "only vendor one's two bids")
	for _, b := range bids {
		assert.Equal(t, v1.ID, b.VendorID)
	}
	bids2, err := svc.VendorBids(ctx, "vp-b2", v2.ID)
	require.NoError(t, err)
	assert.Empty(t, bids2)
	bids3, err := svc.VendorBids(ctx, "vp-b1", v3.ID)
	require.NoError(t, err)
	require.Len(t, bids3, 1)
	for _, b := range bids3 {
		assert.Equal(t, v3.ID, b.VendorID)
	}

	// A won bid exposes the trip and its payments to that vendor only.
	_, err = db.Exec(`UPDATE rfq_bids SET status='ACCEPTED' WHERE id=$1`, bidID)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE rfqs SET booking_id='bk-1' WHERE id='rfq-open'`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO trips (id,trip_number,booking_id,route_id,departure_time,status,tenant_id)
		VALUES ('tr-1','TRIP-1','bk-1','rt-1',$1,'scheduled','vp-b1')`, future)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO invoices (id,invoice_number,booking_id,customer_id,subtotal,total,tenant_id)
		VALUES ('inv-1','INV-1','bk-1','cust-1',5000,5000,'vp-b1')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO payments (id,invoice_id,payment_date,amount,method,tenant_id)
		VALUES ('pay-1','inv-1',$1,2500,'bank_transfer','vp-b1')`, future)
	require.NoError(t, err)

	trips, err := svc.VendorTrips(ctx, "vp-b1", v1.ID)
	require.NoError(t, err)
	require.Len(t, trips, 1)
	assert.Equal(t, "tr-1", trips[0].ID)
	tripsOther, err := svc.VendorTrips(ctx, "vp-b2", v2.ID)
	require.NoError(t, err)
	assert.Empty(t, tripsOther, "another vendor never sees this trip")

	payments, err := svc.VendorPayments(ctx, "vp-b1", v1.ID)
	require.NoError(t, err)
	require.Len(t, payments, 1)
	assert.Equal(t, 2500.0, payments[0].Amount)
	paymentsOther, err := svc.VendorPayments(ctx, "vp-b2", v2.ID)
	require.NoError(t, err)
	assert.Empty(t, paymentsOther)
}
