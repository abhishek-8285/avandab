package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/alerts/domain"
	sqliterepo "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/events"
	"transport-app/internal/shared"
)

// The automatic-IVR hook runs once per newly created alert, never on a
// deduplicated occurrence, and a hook failure never fails the alert.
func TestEngine_EscalationHookOncePerNewAlert(t *testing.T) {
	db := newAlertsTestDB(t)
	repo := sqliterepo.NewAlertRepository(db)
	engine := NewEngine(repo, nil, nil)
	clk := &mockClock{current: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	engine.SetClock(clk)

	var hooked []string
	engine.SetEscalationHook(func(_ context.Context, a *domain.Alert) error {
		hooked = append(hooked, a.ID)
		return nil
	})

	ctx := shared.ContextWithTenantID(context.Background(), "tenant-42")
	ev := events.Event{Type: "AlertEvent", Payload: map[string]interface{}{
		"source": "telemetry", "alert_type": "cargo_lock_tamper",
		"severity": "critical", "vehicle_id": "v-hook-1",
		"title": "Cargo lock tamper", "details": "tamper",
	}}
	require.NoError(t, engine.ProcessEvent(ctx, ev))
	require.Len(t, hooked, 1)

	// Deduplicated occurrence: same open alert, no second hook.
	clk.Advance(30 * time.Second)
	require.NoError(t, engine.ProcessEvent(ctx, ev))
	assert.Len(t, hooked, 1)

	// After the cooldown a new alert is created and the hook runs again.
	clk.Advance(10 * time.Minute)
	require.NoError(t, engine.ProcessEvent(ctx, ev))
	assert.Len(t, hooked, 2)

	// A failing hook is logged, not propagated.
	engine.SetEscalationHook(func(context.Context, *domain.Alert) error {
		return errors.New("ivr provider down")
	})
	clk.Advance(10 * time.Minute)
	require.NoError(t, engine.ProcessEvent(ctx, ev))
}
