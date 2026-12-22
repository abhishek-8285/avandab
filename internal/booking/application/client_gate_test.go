package application

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/shared"
	clock "transport-app/internal/shared/clock"
	id "transport-app/internal/shared/id"
	"transport-app/internal/shared/uow"
)

type fakeClientGate struct {
	gotTenant, gotClient string
	err                  error
}

func (f *fakeClientGate) CheckClientContract(_ context.Context, tenantID, clientID string) error {
	f.gotTenant, f.gotClient = tenantID, clientID
	return f.err
}

func TestCreateBooking_ClientContractGate(t *testing.T) {
	db := newCascadeTestDB(t)
	seedCascadeLane(t, db)
	_, err := db.Exec(`INSERT INTO clients (id, tenant_id, code, name) VALUES ('cl-1','tenant-1','ACME','Acme 3PL')`)
	require.NoError(t, err)

	uc := NewCreateBookingUseCase(uow.NewSQLUnitOfWork(db), id.NewUUIDGenerator(), clock.NewRealClock())
	gate := &fakeClientGate{}
	uc.WithClientContractGate(gate)

	cmd := gateTestCmd(shared.TenantID("tenant-1"))
	cmd.ClientID = "cl-1"
	bookingID, err := uc.Execute(context.Background(), cmd)
	require.NoError(t, err)
	assert.Equal(t, "tenant-1", gate.gotTenant)
	assert.Equal(t, "cl-1", gate.gotClient)

	var saved string
	require.NoError(t, db.QueryRow(`SELECT COALESCE(client_id,'') FROM bookings WHERE id = ?`, string(bookingID)).Scan(&saved))
	assert.Equal(t, "cl-1", saved, "client link is persisted in the same transaction")

	gate.err = errors.New("client contract expired or missing")
	cmd.IdempotencyKey = "" // fresh booking, not a replay
	_, err = uc.Execute(context.Background(), cmd)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "contract expired")
}
