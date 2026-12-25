package handlers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/shared"
)

func TestIsFKConstraintErr(t *testing.T) {
	assert.True(t, isFKConstraintErr(errors.New("FOREIGN KEY constraint failed (787)")))
	assert.True(t, isFKConstraintErr(errors.New(`pq: update or delete on table "customers" violates foreign key constraint "bookings_customer_id_fkey"`)))
	assert.True(t, isFKConstraintErr(errors.New("ERROR: SQLSTATE 23503")))
	assert.False(t, isFKConstraintErr(errors.New("database is locked")))
	assert.False(t, isFKConstraintErr(nil))
}

// Ratchet: deleting a customer referenced by a booking used to return raw
// text/plain HTTP 500 ("Failed to delete customer") instead of a branded
// 409 Conflict explaining the linked records.
func TestCustomerDelete_FKConstraintReturns409(t *testing.T) {
	db := newShareTestDB(t)
	_, err := db.Exec(`PRAGMA foreign_keys = ON`)
	require.NoError(t, err)
	app := newCustomersSelectedApp(t, db, allowAuthSvc{})
	const tid = "tenant-fk-del"
	const cid = "cust-fk-1"
	const rid = "route-fk-1"
	const bid = "bk-fk-1"

	_, err = db.Exec(`INSERT INTO tenants (id, slug, name, status) VALUES (?, 'fk-del', 'FK Del', 'active')`, tid)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO customers (id, tenant_id, name, phone) VALUES (?, ?, 'Linked Cust', '9822000011')`, cid, tid)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO routes (id, tenant_id, source, destination, distance, estimated_hours, standard_fare) VALUES (?, ?, 'A', 'B', 100, 2, 1000)`, rid, tid)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO bookings (id, booking_number, tenant_id, customer_id, route_id, pickup_date, vehicle_type, price, status) VALUES (?, 'BK-FK-1', ?, ?, ?, '2027-01-01', 'truck', 1000, 'pending')`, bid, tid, cid, rid)
	require.NoError(t, err)

	r := chi.NewRouter()
	r.Post("/customers/{id}/delete", app.Customers.Delete)

	req := httptest.NewRequest(http.MethodPost, "/customers/"+cid+"/delete", nil)
	req = req.WithContext(shared.ContextWithTenantID(req.Context(), shared.TenantID(tid)))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code, "expected 409 Conflict for linked customer delete, got %d (%s)", rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "linked")
}
