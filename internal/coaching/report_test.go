package coaching_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/coaching"
)

// Week under test: Monday 2026-12-14 00:00 IST .. Monday 2026-12-21 00:00 IST.
func testWeek() time.Time { return time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC) }

func testClock() time.Time { return time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) }

func newCoachingTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_coaching_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, "../../db/migrations"))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedCoachingOrg(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('tenant-A', 'Coaching Tenant A', 'tenant-A'),
		('tenant-B', 'Coaching Tenant B', 'tenant-B')`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO tenant_company_profiles (tenant_id, company_name, timezone)
		VALUES ('tenant-A', 'Coaching Tenant A', 'Asia/Kolkata'), ('tenant-B', 'Coaching Tenant B', 'Asia/Kolkata')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO company_config (tenant_id, key, value)
		VALUES ('tenant-A', 'coaching.report_channel', 'EMAIL')`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity,
		 insurance_expiry, fitness_expiry, permit_expiry)
		VALUES
		('veh-A', 'tenant-A', 'KA-01-CR-1001', 'CR-001', 'truck', 15, date('now','+1 year'), date('now','+1 year'), date('now','+1 year')),
		('veh-B', 'tenant-B', 'MH-02-CR-2002', 'CR-002', 'truck', 12, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'))`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, email, license_number, license_expiry, status, coaching_opt_in)
		VALUES
		('drv-A1', 'tenant-A', 'DRV-CA1', 'Ravi', 'Kumar', '+919800000001', 'ravi@example.com', 'DL-CA-1', date('now','+2 year'), 'available', 1),
		('drv-A2', 'tenant-A', 'DRV-CA2', 'Sita', 'Devi', '+919800000002', NULL, 'DL-CA-2', date('now','+2 year'), 'available', 0),
		('drv-B1', 'tenant-B', 'DRV-CB1', 'Asha', 'Rao', '+919800000003', 'asha@example.com', 'DL-CB-1', date('now','+2 year'), 'available', 1)`)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO coaching_modules (id, tenant_id, code, title, status) VALUES
		('mod-A1', 'tenant-A', 'SAFE-1', 'Lane discipline', 'PUBLISHED'),
		('mod-A2', 'tenant-A', 'SAFE-2', 'Fatigue awareness', 'PUBLISHED')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO coaching_assignments
		(id, tenant_id, driver_id, module_id, status, created_at, completed_at)
		VALUES
		('asg-A1', 'tenant-A', 'drv-A1', 'mod-A1', 'COMPLETED', '2026-12-15 09:00:00', '2026-12-16 09:00:00'),
		('asg-A2', 'tenant-A', 'drv-A1', 'mod-A2', 'ASSIGNED',  '2026-12-15 10:00:00', NULL),
		('asg-A3', 'tenant-A', 'drv-A2', 'mod-A1', 'COMPLETED', '2026-12-15 11:00:00', '2026-12-17 09:00:00')`)
	require.NoError(t, err)

	// Video events: HIGH + CRITICAL in the week, one outside it.
	_, err = db.Exec(`INSERT INTO video_safety_events
		(id, tenant_id, vehicle_id, driver_id, category, event_type, severity, event_time)
		VALUES
		('vse-A1', 'tenant-A', 'veh-A', 'drv-A1', 'DMS',  'DROWSINESS',              'HIGH',     '2026-12-15 10:00:00'),
		('vse-A2', 'tenant-A', 'veh-A', 'drv-A1', 'ADAS', 'LANE_DEPARTURE_WARNING',  'CRITICAL', '2026-12-16 10:00:00'),
		('vse-A3', 'tenant-A', 'veh-A', 'drv-A1', 'DMS',  'DROWSINESS',              'CRITICAL', '2026-12-22 10:00:00'),
		('vse-B1', 'tenant-B', 'veh-B', 'drv-B1', 'DMS',  'DROWSINESS',              'HIGH',     '2026-12-15 10:00:00')`)
	require.NoError(t, err)

	// Behaviour events: weight 6 in the week, one outside it.
	_, err = db.Exec(`INSERT INTO driver_behaviour_events
		(id, driver_id, vehicle_id, event_type, severity, weight, occurred_at)
		VALUES
		('dbe-A1', 'drv-A1', 'veh-A', 'harsh_braking', 'high', 6.0, '2026-12-17 10:00:00'),
		('dbe-A2', 'drv-A1', 'veh-A', 'speeding',      'low',  1.0, '2026-12-22 10:00:00'),
		('dbe-B1', 'drv-B1', 'veh-B', 'speeding',      'high', 4.0, '2026-12-17 10:00:00')`)
	require.NoError(t, err)
}

func newCoachingService(t *testing.T, db *sql.DB) *coaching.ReportService {
	t.Helper()
	return coaching.NewReportService(coaching.NewReportRepository(db)).WithClock(testClock)
}

func TestGenerateWeekly_IdempotentPerTenantWeek(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	run1, created1, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	require.True(t, created1, "first run must be created")
	assert.Equal(t, coaching.RunCompleted, run1.Status)
	assert.Equal(t, 2, run1.DriversTotal)
	assert.Equal(t, 2, run1.ReportsGenerated)

	reports1, total1, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run1.WeekStart})
	require.NoError(t, err)
	require.Equal(t, 2, total1)
	require.Len(t, reports1, 2)

	run2, created2, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	assert.False(t, created2, "second run of the same tenant+week must be a no-op")
	assert.Equal(t, run1.ID, run2.ID)

	reports2, total2, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run1.WeekStart})
	require.NoError(t, err)
	assert.Equal(t, total1, total2)
	require.Len(t, reports2, 2)
	byID := map[string]string{}
	for _, r := range reports1 {
		byID[r.ID] = r.ContentHash
	}
	for _, r := range reports2 {
		assert.Equal(t, byID[r.ID], r.ContentHash, "report content must not change on rerun")
	}
}

func TestGenerateWeekly_StaleRunningRunIsReopened(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	run1, _, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)

	// A fresh RUNNING claim (another replica) is a no-op.
	_, err = db.Exec(`UPDATE coaching_report_runs SET status = 'RUNNING', started_at = '2026-12-20 09:45:00' WHERE id = ?`, run1.ID)
	require.NoError(t, err)
	run2, created2, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	assert.False(t, created2)
	assert.Equal(t, coaching.RunRunning, run2.Status)

	// A stale RUNNING claim (crashed worker) is reopened and finished.
	_, err = db.Exec(`UPDATE coaching_report_runs SET status = 'RUNNING', started_at = '2026-12-19 09:00:00' WHERE id = ?`, run1.ID)
	require.NoError(t, err)
	run3, created3, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	assert.True(t, created3)
	assert.Equal(t, run1.ID, run3.ID)
	assert.Equal(t, coaching.RunCompleted, run3.Status)
}

func TestGenerateWeekly_SnapshotIsFrozen(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	run, _, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)

	before, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A1"})
	require.NoError(t, err)
	require.Len(t, before, 1)
	frozen := before[0]

	// New events and a completed module after the snapshot was written.
	_, err = db.Exec(`INSERT INTO video_safety_events
		(id, tenant_id, vehicle_id, driver_id, category, event_type, severity, event_time)
		VALUES ('vse-A9', 'tenant-A', 'veh-A', 'drv-A1', 'DMS', 'DROWSINESS', 'CRITICAL', '2026-12-18 10:00:00')`)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE coaching_assignments SET status = 'COMPLETED', completed_at = '2026-12-18 12:00:00' WHERE id = 'asg-A2'`)
	require.NoError(t, err)

	_, _, err = svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)

	after, err := svc.GetReport(ctx, "tenant-A", frozen.ID)
	require.NoError(t, err)
	assert.Equal(t, frozen.ContentHash, after.ContentHash, "content hash must be immutable")
	assert.Equal(t, 3, after.Snapshot.EventsTotal, "late event must not enter the frozen snapshot")
	assert.Equal(t, 1, after.Snapshot.ModulesCompleted, "late completion must not enter the frozen snapshot")
	assert.Equal(t, 50.0, after.Snapshot.CompletionPct)
}

func TestModuleStats_CompletionMath(t *testing.T) {
	cases := []struct {
		in   coaching.ModuleStats
		want float64
	}{
		{coaching.ModuleStats{Assigned: 2, Completed: 1}, 50},
		{coaching.ModuleStats{Assigned: 3, Completed: 1}, 33.3},
		{coaching.ModuleStats{Assigned: 3, Completed: 3}, 100},
		{coaching.ModuleStats{}, 0},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, tc.in.CompletionPct(), "%+v", tc.in)
	}
}

func TestDeliveryStateMachine(t *testing.T) {
	cases := []struct {
		name    string
		current coaching.DeliveryStatus
		event   coaching.DeliveryEvent
		want    coaching.DeliveryStatus
		wantErr bool
	}{
		{"enqueue", coaching.DeliveryStatus(coaching.DeliveryPending), coaching.DeliveryEnqueued, coaching.DeliveryStatus(coaching.DeliveryPending), false},
		{"delivered", coaching.DeliveryStatus(coaching.DeliveryPending), coaching.DeliveryDelivered, coaching.DeliveryStatus(coaching.DeliverySent), false},
		{"failed", coaching.DeliveryStatus(coaching.DeliveryPending), coaching.DeliveryFailure, coaching.DeliveryStatus(coaching.DeliveryFailed), false},
		{"skipped", coaching.DeliveryStatus(coaching.DeliveryPending), coaching.DeliverySkip, coaching.DeliveryStatus(coaching.DeliverySkipped), false},
		{"retry", coaching.DeliveryStatus(coaching.DeliveryFailed), coaching.DeliveryRetry, coaching.DeliveryStatus(coaching.DeliveryPending), false},
		{"retry keeps failure", coaching.DeliveryStatus(coaching.DeliveryFailed), coaching.DeliveryFailure, coaching.DeliveryStatus(coaching.DeliveryFailed), false},
		{"sent is terminal", coaching.DeliveryStatus(coaching.DeliverySent), coaching.DeliveryRetry, "", true},
		{"skipped is terminal", coaching.DeliveryStatus(coaching.DeliverySkipped), coaching.DeliveryRetry, "", true},
		{"pending cannot retry", coaching.DeliveryStatus(coaching.DeliveryPending), coaching.DeliveryRetry, "", true},
		{"failed cannot deliver", coaching.DeliveryStatus(coaching.DeliveryFailed), coaching.DeliveryDelivered, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := coaching.ApplyDeliveryEvent(tc.current, tc.event)
			if tc.wantErr {
				require.ErrorIs(t, err, coaching.ErrInvalidTransition)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestDelivery_ReconcileAndRetry(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	run, _, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	reports, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A1"})
	require.NoError(t, err)
	require.Len(t, reports, 1)
	rep := reports[0].Report
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelEmail), rep.DeliveryChannel)
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliveryPending), rep.DeliveryStatus, "email waits for the comm_outbox worker")

	// The worker sent it.
	_, err = db.Exec(`UPDATE comm_outbox SET status = 'sent', sent_at = '2026-12-20 11:00:00' WHERE id = ?`, coaching.OutboxID(rep.ID))
	require.NoError(t, err)
	changed, err := svc.ReconcileDelivery(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 1, changed)

	sent, err := svc.GetReport(ctx, "tenant-A", rep.ID)
	require.NoError(t, err)
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliverySent), sent.DeliveryStatus)
	assert.NotNil(t, sent.DeliveredAt)

	_, err = svc.RetryDelivery(ctx, "tenant-A", rep.ID)
	require.ErrorIs(t, err, coaching.ErrInvalidTransition, "a sent report is terminal")

	inApp, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A2"})
	require.NoError(t, err)
	require.Len(t, inApp, 1)
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelInApp), inApp[0].DeliveryChannel, "no email falls back to in-app")
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliverySent), inApp[0].DeliveryStatus)

	// Next week: a dead outbox row becomes a FAILED report and can be retried.
	nextWeek := testWeek().AddDate(0, 0, 7)
	nextRun, _, err := svc.GenerateWeekly(ctx, "tenant-A", nextWeek, "MANUAL")
	require.NoError(t, err)
	failed, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: nextRun.WeekStart, DriverID: "drv-A1"})
	require.NoError(t, err)
	require.Len(t, failed, 1)
	failedRep := failed[0].Report
	_, err = db.Exec(`UPDATE comm_outbox SET status = 'dead', attempts = 5, last_error = 'smtp bounce' WHERE id = ?`, coaching.OutboxID(failedRep.ID))
	require.NoError(t, err)

	changed, err = svc.ReconcileDelivery(ctx, "tenant-A")
	require.NoError(t, err)
	assert.Equal(t, 1, changed)
	reconciled, err := svc.GetReport(ctx, "tenant-A", failedRep.ID)
	require.NoError(t, err)
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliveryFailed), reconciled.DeliveryStatus)

	retried, err := svc.RetryDelivery(ctx, "tenant-A", failedRep.ID)
	require.NoError(t, err)
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliveryPending), retried.DeliveryStatus)
	var status string
	var attempts int
	require.NoError(t, db.QueryRow(`SELECT status, attempts FROM comm_outbox WHERE id = ?`, coaching.OutboxID(failedRep.ID)).Scan(&status, &attempts))
	assert.Equal(t, "pending", status)
	assert.Equal(t, 0, attempts)

	_, err = svc.RetryDelivery(ctx, "tenant-A", failedRep.ID)
	require.ErrorIs(t, err, coaching.ErrInvalidTransition, "pending cannot be retried twice")
}

func TestWeekBoundaries_TimezoneAware(t *testing.T) {
	ist := coaching.LoadLocation("Asia/Kolkata")
	// Sunday 21:30 UTC is Monday 03:00 IST: the IST week starts Monday.
	at := time.Date(2026, 12, 20, 21, 30, 0, 0, time.UTC)
	start, end := coaching.WeekBounds(at, ist)
	assert.Equal(t, time.Date(2026, 12, 21, 0, 0, 0, 0, ist).UTC(), start.UTC())
	assert.Equal(t, time.Date(2026, 12, 28, 0, 0, 0, 0, ist).UTC(), end.UTC())
	assert.Equal(t, 7*24*time.Hour, end.Sub(start))

	prevStart, prevEnd := coaching.PreviousWeek(at, ist)
	assert.Equal(t, start.AddDate(0, 0, -7).UTC(), prevStart.UTC())
	assert.Equal(t, start.UTC(), prevEnd.UTC())

	ny := coaching.LoadLocation("America/New_York")
	nyStart, _ := coaching.WeekBounds(at, ny)
	assert.NotEqual(t, start.UTC(), nyStart.UTC(), "company timezone must move the week boundary")
}

func TestWeekStartForTenant_UsesCompanyTimezone(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	at := time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC) // Monday 03:00 UTC
	startIST, _, tzIST, err := svc.WeekStartForTenant(ctx, "tenant-A", at)
	require.NoError(t, err)
	assert.Equal(t, "Asia/Kolkata", tzIST)
	assert.Equal(t, time.Date(2026, 12, 14, 0, 0, 0, 0, coaching.LoadLocation("Asia/Kolkata")).UTC(), startIST)

	_, err = db.Exec(`UPDATE tenant_company_profiles SET timezone = 'America/New_York' WHERE tenant_id = 'tenant-A'`)
	require.NoError(t, err)
	startNY, _, tzNY, err := svc.WeekStartForTenant(ctx, "tenant-A", at)
	require.NoError(t, err)
	assert.Equal(t, "America/New_York", tzNY)
	assert.NotEqual(t, startIST, startNY, "profile timezone must drive the boundary")

	// Tenant without a profile row falls back to the IST default.
	_, err = db.Exec(`DELETE FROM tenant_company_profiles WHERE tenant_id = 'tenant-B'`)
	require.NoError(t, err)
	_, _, tzDefault, err := svc.WeekStartForTenant(ctx, "tenant-B", at)
	require.NoError(t, err)
	assert.Equal(t, coaching.DefaultTimezone, tzDefault)
}

func TestReports_TenantIsolation(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	runA, _, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	runB, _, err := svc.GenerateWeekly(ctx, "tenant-B", testWeek(), "MANUAL")
	require.NoError(t, err)

	reportsA, totalA, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: runA.WeekStart})
	require.NoError(t, err)
	assert.Equal(t, 2, totalA)
	reportsB, totalB, err := svc.ListReports(ctx, "tenant-B", coaching.ReportFilter{WeekStart: runB.WeekStart})
	require.NoError(t, err)
	assert.Equal(t, 1, totalB)
	require.Len(t, reportsB, 1)

	_, err = svc.GetReport(ctx, "tenant-B", reportsA[0].ID)
	require.ErrorIs(t, err, coaching.ErrNotFound)
	_, err = svc.RetryDelivery(ctx, "tenant-B", reportsA[0].ID)
	require.ErrorIs(t, err, coaching.ErrNotFound)

	runsB, runTotalB, err := svc.ListRuns(ctx, "tenant-B", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, runTotalB)
	require.Len(t, runsB, 1)
	assert.Equal(t, "tenant-B", runsB[0].TenantID)
}

func TestWeeklyReportJob_RunOnceIsIdempotent(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	job := coaching.NewWeeklyReportJob(db, nil)

	n, err := job.RunOnce(context.Background())
	require.NoError(t, err)
	var activeTenants int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM tenants WHERE status = 'active'`).Scan(&activeTenants))
	assert.Equal(t, activeTenants, n, "job fans out over every active tenant")

	svc := newCoachingService(t, db)
	runsA, totalA, err := svc.ListRuns(context.Background(), "tenant-A", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, totalA)
	require.Len(t, runsA, 1)

	// A second tick the same week must not create another run.
	_, err = job.RunOnce(context.Background())
	require.NoError(t, err)
	_, totalA, err = svc.ListRuns(context.Background(), "tenant-A", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, totalA)
}

func TestSafetyScore_EventPenalties(t *testing.T) {
	stats := coaching.EventStats{
		VideoEvents:     2,
		BehaviourEvents: 1,
		VideoBySeverity: map[string]int{"HIGH": 1, "CRITICAL": 1},
		BehaviourWeight: 6,
	}
	score, tier := stats.SafetyScore()
	assert.Equal(t, 78.0, score)
	assert.Equal(t, "MODERATE_RISK", tier)

	clean := coaching.EventStats{}
	score, tier = clean.SafetyScore()
	assert.Equal(t, 100.0, score)
	assert.Equal(t, "LOW_RISK", tier)

	heavy := coaching.EventStats{VideoBySeverity: map[string]int{"CRITICAL": 20}}
	score, tier = heavy.SafetyScore()
	assert.Equal(t, 0.0, score)
	assert.Equal(t, "CRITICAL_RISK", tier)
}

func TestRetryDelivery_RequiresFrozenReport(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	run, _, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	reports, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A1"})
	require.NoError(t, err)
	require.Len(t, reports, 1)
	hashBefore := reports[0].ContentHash

	_, err = db.Exec(`UPDATE comm_outbox SET status = 'dead', attempts = 5 WHERE id = ?`, coaching.OutboxID(reports[0].ID))
	require.NoError(t, err)
	_, err = svc.ReconcileDelivery(ctx, "tenant-A")
	require.NoError(t, err)
	_, err = svc.RetryDelivery(ctx, "tenant-A", reports[0].ID)
	require.NoError(t, err)

	after, err := svc.GetReport(ctx, "tenant-A", reports[0].ID)
	require.NoError(t, err)
	assert.Equal(t, hashBefore, after.ContentHash, "retry must not regenerate content")
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliveryPending), after.DeliveryStatus)
}

func TestResolveDelivery_ChannelPolicy(t *testing.T) {
	withEmail := coaching.DriverRef{Email: "d@example.com", Phone: "+9198", CoachingOptIn: true}
	noEmail := coaching.DriverRef{Phone: "+9198"}
	noOptIn := coaching.DriverRef{Email: "d@example.com", Phone: "+9198"}

	ch, to, skip := coaching.ResolveDelivery("EMAIL", withEmail)
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelEmail), ch)
	assert.Equal(t, "d@example.com", to)
	assert.Empty(t, skip)

	ch, _, skip = coaching.ResolveDelivery("EMAIL", noEmail)
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelInApp), ch, "email without address falls back to in-app")
	assert.Empty(t, skip)

	ch, to, skip = coaching.ResolveDelivery("WHATSAPP", withEmail)
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelWhatsApp), ch)
	assert.Equal(t, "+9198", to)
	assert.Empty(t, skip)

	ch, _, skip = coaching.ResolveDelivery("WHATSAPP", noOptIn)
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelWhatsApp), ch)
	assert.Contains(t, skip, "opted in", "whatsapp needs explicit consent")

	ch, to, skip = coaching.ResolveDelivery("SMS", withEmail)
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelSMS), ch)
	assert.Equal(t, "+9198", to)
	assert.Empty(t, skip)

	ch, _, skip = coaching.ResolveDelivery("SMS", coaching.DriverRef{})
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelSMS), ch)
	assert.Contains(t, skip, "no phone")
}

func TestGenerateWeekly_WhatsAppRequiresOptIn(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	_, err := db.Exec(`UPDATE company_config SET value = 'WHATSAPP' WHERE tenant_id = 'tenant-A' AND key = 'coaching.report_channel'`)
	require.NoError(t, err)
	svc := newCoachingService(t, db)
	ctx := context.Background()

	run, _, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)

	optedIn, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A1"})
	require.NoError(t, err)
	require.Len(t, optedIn, 1)
	assert.Equal(t, coaching.DeliveryChannel(coaching.ChannelWhatsApp), optedIn[0].DeliveryChannel)
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliveryPending), optedIn[0].DeliveryStatus)

	noConsent, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A2"})
	require.NoError(t, err)
	require.Len(t, noConsent, 1)
	assert.Equal(t, coaching.DeliveryStatus(coaching.DeliverySkipped), noConsent[0].DeliveryStatus)
	assert.Contains(t, noConsent[0].DeliveryError, "opted in")
}

func TestGenerateFromDate_InvalidDate(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	svc := newCoachingService(t, db)

	_, _, err := svc.GenerateFromDate(context.Background(), "tenant-A", "14-12-2026", "MANUAL")
	require.ErrorIs(t, err, coaching.ErrInvalidInput)
	_, err = svc.GetReport(context.Background(), "tenant-A", "missing")
	require.True(t, errors.Is(err, coaching.ErrNotFound))
}

// Retry re-checks WhatsApp consent: an opt-out after the first attempt must
// block the requeue instead of bypassing ResolveDelivery.
func TestRetryDeliveryRechecksWhatsAppConsent(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	ctx := context.Background()
	_, err := db.Exec(`UPDATE company_config SET value = 'WHATSAPP'
		WHERE tenant_id = 'tenant-A' AND key = 'coaching.report_channel'`)
	require.NoError(t, err)

	svc := newCoachingService(t, db)
	run, _, err := svc.GenerateWeekly(ctx, "tenant-A", testWeek(), "MANUAL")
	require.NoError(t, err)
	reports, _, err := svc.ListReports(ctx, "tenant-A", coaching.ReportFilter{WeekStart: run.WeekStart, DriverID: "drv-A1"})
	require.NoError(t, err)
	require.Len(t, reports, 1)
	rep := reports[0].Report

	_, err = db.Exec(`UPDATE comm_outbox SET status = 'dead', attempts = 5 WHERE id = ?`, coaching.OutboxID(rep.ID))
	require.NoError(t, err)
	_, err = svc.ReconcileDelivery(ctx, "tenant-A")
	require.NoError(t, err)

	// Driver withdraws coaching consent before the operator retries.
	_, err = db.Exec(`UPDATE drivers SET coaching_opt_in = 0 WHERE id = 'drv-A1'`)
	require.NoError(t, err)

	_, err = svc.RetryDelivery(ctx, "tenant-A", rep.ID)
	require.Error(t, err, "retry must not requeue WhatsApp without consent")
	assert.Contains(t, err.Error(), "opted in")
}

// EventStats is tenant-scoped even when the driver id belongs to another tenant.
func TestEventStatsTenantScoped(t *testing.T) {
	db := newCoachingTestDB(t)
	seedCoachingOrg(t, db)
	ctx := context.Background()
	occurred := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	_, err := db.Exec(`INSERT INTO driver_behaviour_events (id, driver_id, event_type, severity, weight, occurred_at)
		VALUES ('dbe-b1', 'drv-B1', 'harsh_braking', 'high', 2, ?)`, occurred.Format(time.RFC3339))
	require.NoError(t, err)

	repo := coaching.NewReportRepository(db)
	stats, err := repo.EventStats(ctx, "tenant-A", "drv-B1", occurred.Add(-time.Hour), occurred.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, stats.BehaviourBySeverity, "tenant A must not see tenant B's behaviour events")
}
