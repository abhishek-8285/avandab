package coaching

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedAutoVehicle(t *testing.T, f *fixture, id, tenantID string) {
	t.Helper()
	_, err := f.db.Exec(`INSERT INTO vehicles
		(id, tenant_id, vehicle_number, registration_number, vehicle_type, capacity, current_mileage)
		VALUES ($1, $2, $1, $1, 'truck', 12000, 1000)`, id, tenantID)
	require.NoError(t, err)
}

func seedVideoRiskEvent(t *testing.T, f *fixture, id, tenantID, vehicleID, driverID, eventType string, at time.Time) {
	t.Helper()
	_, err := f.db.Exec(`INSERT INTO video_safety_events
		(id, tenant_id, vehicle_id, driver_id, category, event_type, severity, event_time)
		VALUES ($1, $2, $3, $4, 'DMS', $5, 'HIGH', $6)`,
		id, tenantID, vehicleID, driverID, eventType, dbTimestamp(at))
	require.NoError(t, err)
}

func seedBehaviourRiskEvent(t *testing.T, f *fixture, id, driverID, eventType string, at time.Time) {
	t.Helper()
	_, err := f.db.Exec(`INSERT INTO driver_behaviour_events
		(id, driver_id, event_type, severity, occurred_at)
		VALUES ($1, $2, $3, 'medium', $4)`, id, driverID, eventType, dbTimestamp(at))
	require.NoError(t, err)
}

func TestAutoCoaching_RepeatedEventCreatesOneAssignment(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	_, err := f.svc.MapRiskEvent(ctx, "tenant-A", "mod-1", RiskSourceVideo, "DROWSINESS")
	require.NoError(t, err)
	seedAutoVehicle(t, f, "veh-auto", "tenant-A")
	seedVideoRiskEvent(t, f, "evt-1", "tenant-A", "veh-auto", "drv-A", "DROWSINESS", f.now.Add(-time.Hour))

	res, err := f.svc.ProcessRiskEvents(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Assignments)
	assert.Equal(t, 1, res.Invitations, "consented driver gets the invitation")

	rows, err := f.svc.ListAssignments(ctx, "tenant-A", AssignmentFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, SourceRiskEvent, rows[0].Source)
	assert.Equal(t, "evt-1", rows[0].TriggerEventID)

	// The same event is never processed twice, and a repeat event of the same
	// type is inside the cooldown.
	res, err = f.svc.ProcessRiskEvents(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Zero(t, res.Assignments)
	assert.Zero(t, res.Invitations)

	seedVideoRiskEvent(t, f, "evt-2", "tenant-A", "veh-auto", "drv-A", "DROWSINESS", f.now.Add(-30*time.Minute))
	res, err = f.svc.ProcessRiskEvents(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Zero(t, res.Assignments, "cooldown per event type")

	var count int
	require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM coaching_assignments WHERE trigger_event_id IN ('evt-1','evt-2')`).Scan(&count))
	assert.Equal(t, 1, count)
}

func TestAutoCoaching_BehaviourEventNormalizesType(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	seedModule(t, f.db, "tenant-A", "mod-b", "SAFE-B", false, 80)
	_, err := f.svc.MapRiskEvent(ctx, "tenant-A", "mod-b", RiskSourceBehaviour, "HARSH_BRAKING")
	require.NoError(t, err)
	// Stored lowercase, mapped uppercase.
	seedBehaviourRiskEvent(t, f, "bev-1", "drv-A", "harsh_braking", f.now.Add(-time.Hour))

	res, err := f.svc.ProcessRiskEvents(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Assignments)

	rows, err := f.svc.ListAssignments(ctx, "tenant-A", AssignmentFilter{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "bev-1", rows[0].TriggerEventID)
}

func TestAutoCoaching_ConsentGatesInvitation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	seedModule(t, f.db, "tenant-A", "mod-1", "SAFE-1", false, 80)
	_, err := f.svc.MapRiskEvent(ctx, "tenant-A", "mod-1", RiskSourceVideo, "DROWSINESS")
	require.NoError(t, err)
	seedAutoVehicle(t, f, "veh-auto", "tenant-A")
	seedVideoRiskEvent(t, f, "evt-1", "tenant-A", "veh-auto", "drv-A", "DROWSINESS", f.now.Add(-time.Hour))
	_, err = f.db.Exec(`UPDATE drivers SET coaching_opt_in = 0 WHERE id = 'drv-A'`)
	require.NoError(t, err)

	res, err := f.svc.ProcessRiskEvents(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Assignments, "assignment is still recorded for the console")
	assert.Zero(t, res.Invitations)
	assert.Zero(t, f.outbox.calls, "nothing may be sent without consent")

	var invitations int
	require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM coaching_invitations WHERE driver_id = 'drv-A'`).Scan(&invitations))
	assert.Zero(t, invitations)
}

func TestAutoCoaching_WeeklyCapThrottle(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.WithAutoWeeklyMax(2)
	seedAutoVehicle(t, f, "veh-auto", "tenant-A")

	types := []string{"DROWSINESS", "CELLPHONE_DISTRACTION", "SEATBELT_UNBUCKLED"}
	for i, eventType := range types {
		moduleID := fmt.Sprintf("mod-%d", i)
		seedModule(t, f.db, "tenant-A", moduleID, "SAFE-"+moduleID, false, 80)
		_, err := f.svc.MapRiskEvent(ctx, "tenant-A", moduleID, RiskSourceVideo, eventType)
		require.NoError(t, err)
		seedVideoRiskEvent(t, f, fmt.Sprintf("evt-%d", i), "tenant-A", "veh-auto", "drv-A", eventType, f.now.Add(-time.Duration(i+1)*time.Hour))
	}

	res, err := f.svc.ProcessRiskEvents(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 2, res.Assignments, "weekly cap stops the third event")
}

func TestAutoCoaching_TenantIsolation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	seedModule(t, f.db, "tenant-A", "mod-A", "SAFE-A", false, 80)
	seedModule(t, f.db, "tenant-B", "mod-B", "SAFE-B", false, 80)
	_, err := f.svc.MapRiskEvent(ctx, "tenant-A", "mod-A", RiskSourceVideo, "DROWSINESS")
	require.NoError(t, err)
	_, err = f.svc.MapRiskEvent(ctx, "tenant-B", "mod-B", RiskSourceVideo, "DROWSINESS")
	require.NoError(t, err)
	seedAutoVehicle(t, f, "veh-A", "tenant-A")
	seedAutoVehicle(t, f, "veh-B", "tenant-B")
	seedVideoRiskEvent(t, f, "evt-A", "tenant-A", "veh-A", "drv-A", "DROWSINESS", f.now.Add(-time.Hour))
	seedVideoRiskEvent(t, f, "evt-B", "tenant-B", "veh-B", "drv-B", "DROWSINESS", f.now.Add(-time.Hour))

	res, err := f.svc.ProcessRiskEvents(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Assignments)

	res, err = f.svc.ProcessRiskEvents(ctx, "tenant-B")
	require.NoError(t, err)
	assert.Equal(t, 1, res.Assignments)

	rowsA, err := f.svc.ListAssignments(ctx, "tenant-A", AssignmentFilter{})
	require.NoError(t, err)
	require.Len(t, rowsA, 1)
	assert.Equal(t, "evt-A", rowsA[0].TriggerEventID)
	assert.Equal(t, "drv-A", rowsA[0].DriverID)

	rowsB, err := f.svc.ListAssignments(ctx, "tenant-B", AssignmentFilter{})
	require.NoError(t, err)
	require.Len(t, rowsB, 1)
	assert.Equal(t, "evt-B", rowsB[0].TriggerEventID)
	assert.Equal(t, "drv-B", rowsB[0].DriverID)
}
