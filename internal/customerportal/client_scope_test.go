package customerportal

// Cross-client scoping: a portal login pinned to one 3PL client
// (customer_users.client_id) must never see another client's rows, even when
// both clients belong to the same parent customer. Unpinned logins keep the
// legacy customer-wide scope.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/shared"
)

const clientScopeSchema = `
CREATE TABLE tenant_company_profiles (tenant_id TEXT PRIMARY KEY, company_name TEXT, logo_path TEXT);
CREATE TABLE company_settings (id INTEGER PRIMARY KEY, company_name TEXT, logo_path TEXT);
CREATE TABLE clients (id TEXT PRIMARY KEY, tenant_id TEXT, brand_name TEXT, brand_logo_url TEXT, brand_color TEXT);
CREATE TABLE customers (id TEXT PRIMARY KEY, tenant_id TEXT, name TEXT, company TEXT);
CREATE TABLE customer_users (id TEXT PRIMARY KEY, customer_id TEXT, user_id TEXT, client_id TEXT);
CREATE TABLE routes (id TEXT PRIMARY KEY, tenant_id TEXT, source TEXT, destination TEXT);
CREATE TABLE bookings (
    id TEXT PRIMARY KEY, tenant_id TEXT, booking_number TEXT, customer_id TEXT, route_id TEXT,
    pickup_date TEXT, vehicle_type TEXT, passengers INTEGER, cargo_weight REAL, price REAL,
    notes TEXT, status TEXT, created_at TEXT, updated_at TEXT, client_id TEXT
);
CREATE TABLE trips (
    id TEXT PRIMARY KEY, tenant_id TEXT, booking_id TEXT, trip_number TEXT, status TEXT,
    vehicle_id TEXT, arrival_time TEXT, departure_time TEXT
);
CREATE TABLE vehicles (id TEXT PRIMARY KEY, registration_number TEXT, vehicle_number TEXT);
CREATE TABLE invoices (
    id TEXT PRIMARY KEY, tenant_id TEXT, invoice_number TEXT, booking_id TEXT, customer_id TEXT,
    trip_id TEXT, subtotal REAL, tax REAL, discount REAL, total REAL, payment_status TEXT,
    created_at TEXT, updated_at TEXT, client_id TEXT
);
`

func newClientScopeDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("clientscope_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared")
	require.NoError(t, err)
	_, err = db.Exec(clientScopeSchema)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.Exec(q, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO customers (id, tenant_id, name, company) VALUES ('cust-1','tenant-1','Shipper','Shipper Co')`)
	exec(`INSERT INTO customer_users (id, customer_id, user_id, client_id) VALUES
		('cu-a','cust-1','u-a','client-a'), ('cu-b','cust-1','u-b','client-b'), ('cu-legacy','cust-1','u-legacy',NULL)`)
	exec(`INSERT INTO routes (id, tenant_id, source, destination) VALUES ('r-1','tenant-1','Pune','Mumbai')`)
	exec(`INSERT INTO bookings (id, tenant_id, booking_number, customer_id, route_id, pickup_date, vehicle_type, passengers, price, notes, status, created_at, updated_at, client_id) VALUES
		('b-a','tenant-1','BK-A','cust-1','r-1','2026-12-01','truck',1,100,'','confirmed','2026-12-01','2026-12-01','client-a'),
		('b-b','tenant-1','BK-B','cust-1','r-1','2026-12-02','truck',1,200,'','confirmed','2026-12-02','2026-12-02','client-b'),
		('b-none','tenant-1','BK-N','cust-1','r-1','2026-12-03','truck',1,300,'','pending','2026-12-03','2026-12-03',NULL)`)
	exec(`INSERT INTO trips (id, tenant_id, booking_id, trip_number, status) VALUES
		('t-a','tenant-1','b-a','TR-A','in_transit'), ('t-b','tenant-1','b-b','TR-B','in_transit')`)
	exec(`INSERT INTO invoices (id, tenant_id, invoice_number, booking_id, customer_id, subtotal, tax, discount, total, payment_status, created_at, updated_at, client_id) VALUES
		('i-a','tenant-1','INV-A','b-a','cust-1',100,18,0,118,'paid','2026-12-01','2026-12-01','client-a'),
		('i-b','tenant-1','INV-B','b-b','cust-1',200,36,0,236,'unpaid','2026-12-02','2026-12-02','client-b')`)
	exec(`INSERT INTO clients (id, tenant_id, brand_name, brand_logo_url, brand_color) VALUES
		('client-a','tenant-1','Alpha 3PL','/a.svg','#123456'), ('client-b','tenant-1','Beta 3PL','/b.svg','#654321')`)
	return db
}

func TestPortalBookingsAreClientScoped(t *testing.T) {
	db := newClientScopeDB(t)
	svc := New(db)
	ctx := context.Background()

	rows, total, err := svc.Bookings(ctx, "tenant-1", "u-a", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, rows, 1)
	assert.Equal(t, "b-a", rows[0].ID, "pinned login sees only its client, not the sibling client of the same customer")

	rows, total, err = svc.Bookings(ctx, "tenant-1", "u-legacy", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(3), total, "unpinned login keeps the legacy customer-wide scope")
	assert.Len(t, rows, 3)
}

func TestPortalInvoicesAreClientScoped(t *testing.T) {
	db := newClientScopeDB(t)
	svc := New(db)
	rows, total, err := svc.Invoices(context.Background(), "tenant-1", "u-b", "", "", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, rows, 1)
	assert.Equal(t, "i-b", rows[0].ID)
}

func TestPortalTrackingCrossClientIsNotFound(t *testing.T) {
	db := newClientScopeDB(t)
	svc := New(db)
	ctx := context.Background()

	trip, err := svc.Tracking(ctx, "tenant-1", "u-a", "t-a")
	require.NoError(t, err)
	require.NotNil(t, trip)

	trip, err = svc.Tracking(ctx, "tenant-1", "u-a", "t-b")
	require.NoError(t, err)
	assert.Nil(t, trip, "cross-client trip must resolve to nil so the handler returns 404")

	trip, err = svc.Tracking(ctx, "tenant-1", "u-legacy", "t-b")
	require.NoError(t, err)
	assert.NotNil(t, trip)
}

func TestPortalBrandUsesClientWhiteLabel(t *testing.T) {
	db := newClientScopeDB(t)
	ctx := shared.ContextWithTenantID(context.Background(), "tenant-1")

	b := BrandForUser(ctx, db, "u-a")
	assert.Equal(t, "Alpha 3PL", b.Name)
	assert.Equal(t, "/a.svg", b.Logo)
	assert.Equal(t, "#123456", b.Color)

	b = BrandForUser(ctx, db, "u-legacy")
	assert.Equal(t, "Avandab", b.Name, "no client pin falls back to the product/tenant brand")
}
