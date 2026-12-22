package calljobs_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/calljobs"
)

// TestCreateFromOfferMapsLiveCallUniqueViolation simulates the race the
// pre-check cannot see: another writer opens a live dispatch call for the
// offer between the check and our insert. uq_call_jobs_dispatch_live rejects
// the insert and the service must answer ErrLiveCallExists.
func TestCreateFromOfferMapsLiveCallUniqueViolation(t *testing.T) {
	db := openTestDB(t)
	svc := newTestService(t, db, &fakeProvider{}, nil)
	ctx := context.Background()
	_, offerID := seedOffer(t, db, "tenant-a", "race", "+919876543210", "")

	_, err := db.Exec(`CREATE TRIGGER race_live_call BEFORE INSERT ON call_jobs
		WHEN NEW.dispatch_offer_id IS NOT NULL AND NEW.id != 'cj-racer'
		BEGIN
			INSERT INTO call_jobs (id, tenant_id, purpose, dispatch_offer_id, recipient_type, status)
			VALUES ('cj-racer', NEW.tenant_id, 'dispatch_ai', NEW.dispatch_offer_id, 'driver', 'queued');
		END`)
	require.NoError(t, err)

	_, err = svc.CreateFromOffer(ctx, calljobs.CreateFromOfferInput{TenantID: "tenant-a", OfferID: offerID})
	assert.ErrorIs(t, err, calljobs.ErrLiveCallExists)
}
