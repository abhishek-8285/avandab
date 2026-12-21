package accounting_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/accounting"
)

// Closing out of order would post the later period's closing entry against
// books whose earlier periods are still open.
func TestClosePeriod_RequiresPriorPeriodsClosed(t *testing.T) {
	_, svc := newTestService(t)
	ctx := tenantCtx("t1")

	jan, err := svc.CreatePeriod(ctx, "2026-01-01", "2026-01-31")
	require.NoError(t, err)
	feb, err := svc.CreatePeriod(ctx, "2026-02-01", "2026-02-28")
	require.NoError(t, err)

	_, err = svc.ClosePeriod(ctx, feb.ID, "u-closer")
	assert.ErrorIs(t, err, accounting.ErrPeriodOrder, "Feb must not close while Jan is open")

	_, err = svc.ClosePeriod(ctx, jan.ID, "u-closer")
	require.NoError(t, err)
	_, err = svc.ClosePeriod(ctx, feb.ID, "u-closer")
	require.NoError(t, err, "in-order close succeeds")
}

// Carry-forward must never mutate a period that is already closed.
func TestClosePeriod_RejectsAlreadyClosedNextPeriod(t *testing.T) {
	db, svc := newTestService(t)
	ctx := tenantCtx("t1")

	jan, err := svc.CreatePeriod(ctx, "2026-01-01", "2026-01-31")
	require.NoError(t, err)
	feb, err := svc.CreatePeriod(ctx, "2026-02-01", "2026-02-28")
	require.NoError(t, err)

	// A closed next period can only exist from legacy/out-of-order data.
	_, err = db.Exec(`UPDATE accounting_periods SET status = 'closed' WHERE id = ?`, feb.ID)
	require.NoError(t, err)

	_, err = svc.ClosePeriod(ctx, jan.ID, "u-closer")
	assert.ErrorIs(t, err, accounting.ErrPeriodOrder)
}
