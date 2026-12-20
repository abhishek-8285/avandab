package application

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/shared"
	clock "transport-app/internal/shared/clock"
	id "transport-app/internal/shared/id"
	"transport-app/internal/shared/uow"
)

// TestUpdateBooking_RejectsCrossTenantReferences pins M41: editing a booking
// must not point it at another org's customer or route.
func TestUpdateBooking_RejectsCrossTenantReferences(t *testing.T) {
	db := newCascadeTestDB(t)
	seedCascadeLane(t, db)
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES ('tenant-foreign', 'Foreign', 'tenant-foreign')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO customers (id, tenant_id, name, email, phone) VALUES ('cust_foreign', 'tenant-foreign', 'Foreign Buyer', 'f@example.com', '9999999991')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO routes (id, tenant_id, source, destination, distance, estimated_hours, standard_fare) VALUES ('rt_foreign', 'tenant-foreign', 'A', 'B', 10, 1, 999999)`)
	require.NoError(t, err)

	unitOfWork := uow.NewSQLUnitOfWork(db)
	ctx := context.Background()
	tenantID := shared.TenantID("tenant-1")
	bookingID, err := NewCreateBookingUseCase(unitOfWork, id.NewUUIDGenerator(), clock.NewRealClock()).
		Execute(ctx, gateTestCmd(tenantID))
	require.NoError(t, err)

	updateUC := NewUpdateBookingUseCase(unitOfWork)
	base := UpdateBookingCommand{
		BookingID:   bookingID,
		TenantID:    tenantID,
		CustomerID:  "cust_cas_1",
		RouteID:     "rt_cas_1",
		PickupDate:  time.Now().Add(48 * time.Hour).Format("2006-01-02"),
		VehicleType: "truck",
		Passengers:  1,
		Price:       12000,
	}

	for _, tc := range []struct {
		name                string
		customerID, routeID string
	}{
		{"foreign_customer", "cust_foreign", "rt_cas_1"},
		{"foreign_route", "cust_cas_1", "rt_foreign"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := base
			cmd.CustomerID, cmd.RouteID = tc.customerID, tc.routeID
			err := updateUC.Execute(ctx, cmd)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "does not belong to this tenant")
		})
	}
}
