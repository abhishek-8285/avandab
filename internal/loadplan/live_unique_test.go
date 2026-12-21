package loadplan_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/loadplan"
)

// TestCreateFromTripMapsLivePlanUniqueViolation simulates the race the
// pre-check cannot see: another writer opens a live plan for the trip between
// the check and our insert. uq_load_plans_trip_live rejects the insert and the
// service must answer with ErrLivePlanExists, not a raw driver error.
func TestCreateFromTripMapsLivePlanUniqueViolation(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	s := seedFleet(t, db, "tenant-a", "race", false)
	svc := loadplan.NewService(db)

	_, err := db.Exec(`CREATE TRIGGER race_live_plan BEFORE INSERT ON load_plans
		WHEN NEW.trip_id IS NOT NULL AND NEW.id != 'plan-racer'
		BEGIN
			INSERT INTO load_plans (id, tenant_id, plan_number, status, trip_id)
			VALUES ('plan-racer', NEW.tenant_id, 'LP-RACER', 'DRAFT', NEW.trip_id);
		END`)
	require.NoError(t, err)

	_, err = svc.CreateFromTrip(ctx, "tenant-a", s.tripID, "user-a")
	assert.ErrorIs(t, err, loadplan.ErrLivePlanExists)
}
