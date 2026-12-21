package coaching

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMonitorOutcome_Rules(t *testing.T) {
	cases := []struct {
		name     string
		mapped   bool
		pre      int
		post     int
		expected string
	}{
		{"no mapped event types", false, 5, 1, MonitorInsufficient},
		{"no baseline", true, 0, 3, MonitorInsufficient},
		{"both zero", true, 0, 0, MonitorInsufficient},
		{"fewer after", true, 4, 1, MonitorImproved},
		{"same", true, 4, 4, MonitorUnchanged},
		{"more after", true, 1, 4, MonitorWorsened},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.expected, EvaluateMonitorOutcome(c.mapped, c.pre, c.post))
		})
	}
}

func TestMonitorWindow_CreatedOnCompletionOnce(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	a := f.assign(t, "drv-A", "mod-1", nil)
	_, raw, err := f.svc.CreateInvitation(context.Background(), "tenant-A", a.ID, ChannelWhatsApp)
	require.NoError(t, err)
	_, err = f.svc.Redeem(context.Background(), raw)
	require.NoError(t, err)
	res, err := f.svc.SubmitQuiz(context.Background(), raw, map[int]int{2: 1})
	require.NoError(t, err)
	require.True(t, res.Passed)

	window, created, err := f.svc.EnsureMonitorWindow(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	assert.False(t, created, "completion already created it")
	require.NotNil(t, window)
	assert.Equal(t, MonitorPending, window.Outcome)
	assert.Equal(t, a.DriverID, window.DriverID)
	assert.Equal(t, a.ModuleID, window.ModuleID)
	assert.WithinDuration(t, f.now.AddDate(0, 0, -DefaultMonitorWindowDays), window.WindowStart, time.Second)
	assert.WithinDuration(t, f.now.AddDate(0, 0, DefaultMonitorWindowDays), window.WindowEnd, time.Second)

	var count int
	require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM coaching_monitor_windows WHERE assignment_id = $1`, a.ID).Scan(&count))
	assert.Equal(t, 1, count)

	// A window needs a completed assignment.
	a2 := f.assign(t, "drv-A", "mod-1", nil)
	_, _, err = f.svc.EnsureMonitorWindow(context.Background(), "tenant-A", a2.ID)
	assert.ErrorIs(t, err, ErrInvalidInput)
}

func TestMonitorEvaluation_CountMathAndTenantIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)

	_, err := f.db.Exec(`INSERT INTO vehicles (id, tenant_id, vehicle_number, registration_number, vehicle_type, capacity, current_mileage)
		VALUES ('veh-mon', 'tenant-A', 'DL01MON1', 'DL01MON1', 'truck', 12000, 50000)`)
	require.NoError(t, err)

	// Mapped types: one VIDEO and one BEHAVIOUR.
	_, err = f.db.Exec(`INSERT INTO coaching_module_risk_events (id, tenant_id, module_id, event_source, event_type) VALUES
		('mre-1', 'tenant-A', 'mod-1', 'VIDEO', 'DROWSINESS'),
		('mre-2', 'tenant-A', 'mod-1', 'BEHAVIOUR', 'HARSH_BRAKING')`)
	require.NoError(t, err)

	a := f.assign(t, "drv-A", "mod-1", nil)
	completion := f.now.AddDate(0, 0, -31) // the 30-day post period has elapsed
	window := &MonitorWindow{
		ID: "win-1", TenantID: "tenant-A", AssignmentID: a.ID, DriverID: "drv-A", ModuleID: "mod-1",
		WindowStart: completion.AddDate(0, 0, -DefaultMonitorWindowDays),
		WindowEnd:   completion.AddDate(0, 0, DefaultMonitorWindowDays),
	}
	created, err := f.repo.InsertMonitorWindow(ctx, window)
	require.NoError(t, err)
	require.True(t, created)

	videoEvent := func(id string, at time.Time, eventType string) {
		t.Helper()
		_, err := f.db.Exec(`INSERT INTO video_safety_events (id, tenant_id, vehicle_id, driver_id, category, event_type, severity, event_time)
			VALUES ($1, 'tenant-A', 'veh-mon', 'drv-A', 'DMS', $2, 'HIGH', $3)`, id, eventType, dbTimestamp(at))
		require.NoError(t, err)
	}
	behaviourEvent := func(id string, at time.Time, eventType string) {
		t.Helper()
		_, err := f.db.Exec(`INSERT INTO driver_behaviour_events (id, driver_id, event_type, severity, occurred_at)
			VALUES ($1, 'drv-A', $2, 'medium', $3)`, id, eventType, dbTimestamp(at))
		require.NoError(t, err)
	}

	// Mapped events: 2 pre + 1 post video, 1 pre + 2 post behaviour.
	videoEvent("v1", completion.Add(-48*time.Hour), "DROWSINESS")
	videoEvent("v2", completion.Add(-24*time.Hour), "DROWSINESS")
	videoEvent("v3", completion.Add(24*time.Hour), "DROWSINESS")
	// Unmapped events must not count.
	videoEvent("v4", completion.Add(48*time.Hour), "CELLPHONE_DISTRACTION")
	behaviourEvent("b1", completion.Add(-72*time.Hour), "harsh_braking")
	behaviourEvent("b2", completion.Add(72*time.Hour), "harsh_braking")
	behaviourEvent("b3", completion.Add(96*time.Hour), "harsh_braking")
	behaviourEvent("b4", completion.Add(96*time.Hour), "speeding")

	evaluated, err := f.svc.EvaluateMonitorWindow(ctx, "tenant-A", window.ID)
	require.NoError(t, err)
	assert.Equal(t, 3, evaluated.PreEventCount)
	assert.Equal(t, 3, evaluated.PostEventCount)
	assert.Equal(t, MonitorUnchanged, evaluated.Outcome)
	require.NotNil(t, evaluated.EvaluatedAt)

	// Two more post events flip the outcome.
	videoEvent("v5", completion.Add(30*time.Hour), "DROWSINESS")
	videoEvent("v6", completion.Add(31*time.Hour), "DROWSINESS")
	evaluated, err = f.svc.EvaluateMonitorWindow(ctx, "tenant-A", window.ID)
	require.NoError(t, err)
	assert.Equal(t, 5, evaluated.PostEventCount)
	assert.Equal(t, MonitorWorsened, evaluated.Outcome)

	// Tenant isolation: tenant-B sees nothing.
	_, err = f.svc.GetMonitorWindow(ctx, "tenant-B", window.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	windowsB, totalB, err := f.svc.ListMonitorWindows(ctx, "tenant-B", MonitorFilter{})
	require.NoError(t, err)
	assert.Equal(t, 0, totalB)
	assert.Empty(t, windowsB)

	// A window whose post period has not elapsed is not evaluated.
	_, err = f.db.Exec(`UPDATE coaching_monitor_windows SET window_end = $2 WHERE id = $1`,
		window.ID, dbTimestamp(f.now.Add(time.Hour)))
	require.NoError(t, err)
	_, err = f.svc.EvaluateMonitorWindow(ctx, "tenant-A", window.ID)
	assert.ErrorIs(t, err, ErrInvalidInput)
}

func TestMonitorNightly_BackfillsAndEvaluates(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	_, err := f.db.Exec(`INSERT INTO vehicles (id, tenant_id, vehicle_number, registration_number, vehicle_type, capacity, current_mileage)
		VALUES ('veh-night', 'tenant-A', 'DL01NGT1', 'DL01NGT1', 'truck', 12000, 1000)`)
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO coaching_module_risk_events (id, tenant_id, module_id, event_source, event_type)
		VALUES ('mre-n', 'tenant-A', 'mod-1', 'VIDEO', 'DROWSINESS')`)
	require.NoError(t, err)

	// Completed assignment without a window: the nightly pass backfills it.
	completion := f.now.AddDate(0, 0, -31) // the 30-day post period has elapsed
	_, err = f.db.Exec(`INSERT INTO coaching_assignments (id, tenant_id, driver_id, module_id, status, completed_at)
		VALUES ('asg-night', 'tenant-A', 'drv-A', 'mod-1', 'COMPLETED', $1)`, dbTimestamp(completion))
	require.NoError(t, err)
	_, err = f.db.Exec(`INSERT INTO video_safety_events (id, tenant_id, vehicle_id, driver_id, category, event_type, severity, event_time)
		VALUES ('vn1', 'tenant-A', 'veh-night', 'drv-A', 'DMS', 'DROWSINESS', 'HIGH', $1),
		       ('vn2', 'tenant-A', 'veh-night', 'drv-A', 'DMS', 'DROWSINESS', 'HIGH', $2)`,
		dbTimestamp(completion.Add(-48*time.Hour)), dbTimestamp(completion.Add(-24*time.Hour)))
	require.NoError(t, err)

	created, evaluated, err := f.svc.RunMonitorNightly(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, created)
	assert.Equal(t, 1, evaluated)

	window, err := f.repo.GetMonitorWindowByAssignment(ctx, "tenant-A", "asg-night")
	require.NoError(t, err)
	assert.Equal(t, 2, window.PreEventCount)
	assert.Equal(t, 0, window.PostEventCount)
	assert.Equal(t, MonitorImproved, window.Outcome)

	// Second pass: nothing to create, nothing pending.
	created, evaluated, err = f.svc.RunMonitorNightly(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, created)
	assert.Equal(t, 0, evaluated)
}

func TestMonitorWindow_ThirtyDayDefaultAndConfigurable(t *testing.T) {
	f := newFixture(t)
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	complete := func() *AssignmentView {
		a := f.assign(t, "drv-A", "mod-1", nil)
		_, err := f.db.Exec(`UPDATE coaching_assignments SET status = 'COMPLETED', completed_at = $2 WHERE id = $1`,
			a.ID, dbTimestamp(f.now))
		require.NoError(t, err)
		return a
	}

	a := complete()
	window, created, err := f.svc.EnsureMonitorWindow(context.Background(), "tenant-A", a.ID)
	require.NoError(t, err)
	require.True(t, created)
	assert.Equal(t, f.now.AddDate(0, 0, -30), window.WindowStart, "30-day pre window")
	assert.Equal(t, f.now.AddDate(0, 0, 30), window.WindowEnd, "30-day post window")
	assert.Equal(t, f.now, window.MonitorCompletion())

	f.svc.WithMonitorWindowDays(45)
	a2 := complete()
	window2, created, err := f.svc.EnsureMonitorWindow(context.Background(), "tenant-A", a2.ID)
	require.NoError(t, err)
	require.True(t, created)
	assert.Equal(t, f.now.AddDate(0, 0, -45), window2.WindowStart)
	assert.Equal(t, f.now.AddDate(0, 0, 45), window2.WindowEnd)
	assert.Equal(t, f.now, window2.MonitorCompletion())
}
