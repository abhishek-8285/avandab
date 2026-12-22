package lowfuel

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	alertpipeline "transport-app/internal/alerts/pipeline"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/shared"
)

type testClock struct{ t time.Time }

func (c *testClock) Now() time.Time          { return c.t }
func (c *testClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

func migrationsDir(t *testing.T) string {
	t.Helper()
	for _, cand := range []string{"../../db/migrations", "db/migrations", "../db/migrations"} {
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
	}
	t.Fatal("migrations directory not found")
	return ""
}

func newTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_lowfuel_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, migrationsDir(t)))
	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('tenant-a','Tenant A','tenant-a'), ('tenant-b','Tenant B','tenant-b')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, vehicle_number, registration_number, vehicle_type, capacity, tank_capacity_litres, fuel_sensor_fitted)
		VALUES ('veh-a1','tenant-a','A1','A1','truck',1000,100,1),
		       ('veh-a2','tenant-a','A2','A2','truck',1000,50,1),
		       ('veh-b1','tenant-b','B1','B1','truck',1000,100,1)`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newTestService(t *testing.T, db *sql.DB, clock *testClock, window int) *Service {
	t.Helper()
	engine := alertpipeline.NewEngine(alertsqlite.NewAlertRepository(db), nil, nil)
	engine.SetClock(clock)
	return NewService(db, engine, Options{Now: clock.Now, MedianWindow: window})
}

func sample(clock *testClock, tenant, vehicle string, level float64) Sample {
	return Sample{TenantID: tenant, VehicleID: vehicle, Level: level, Unit: UnitPercent, OccurredAt: clock.Now()}
}

func evalN(t *testing.T, svc *Service, clock *testClock, s Sample, n int) Result {
	t.Helper()
	var res Result
	for i := 0; i < n; i++ {
		var err error
		res, err = svc.Evaluate(context.Background(), s)
		require.NoError(t, err)
	}
	return res
}

func openAlerts(t *testing.T, db *sql.DB, tenant string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM alerts WHERE tenant_id = ? AND alert_type = 'low_fuel'
		AND status IN ('open','acknowledged','escalated')`, tenant).Scan(&n))
	return n
}

func totalAlerts(t *testing.T, db *sql.DB, tenant string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM alerts WHERE tenant_id = ? AND alert_type = 'low_fuel'`, tenant).Scan(&n))
	return n
}

func getState(t *testing.T, svc *Service, tenant, vehicle string) *State {
	t.Helper()
	st, err := svc.repo.GetState(context.Background(), tenant, vehicle)
	require.NoError(t, err)
	return st
}

func TestEvaluate_Debounce(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)

	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 19), 2)
	assert.Equal(t, 0, openAlerts(t, db, "tenant-a"), "two samples are below the 3-sample debounce")
	assert.Equal(t, StateNormal, getState(t, svc, "tenant-a", "veh-a1").State)

	res := evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 19), 1)
	assert.Equal(t, EventRaised, res.Action)
	assert.Equal(t, 1, openAlerts(t, db, "tenant-a"))
	assert.Equal(t, StateWarning, getState(t, svc, "tenant-a", "veh-a1").State)
}

func TestEvaluate_RearmRequiredBeforeClear(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)

	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 19), 3)
	require.Equal(t, StateWarning, getState(t, svc, "tenant-a", "veh-a1").State)

	// Above the 20% threshold but below the 25% rearm: stays latched.
	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 22), 10)
	assert.Equal(t, StateWarning, getState(t, svc, "tenant-a", "veh-a1").State)
	assert.Equal(t, 1, openAlerts(t, db, "tenant-a"))

	// Exactly at rearm is not enough (clear is strictly above).
	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 25), 5)
	assert.Equal(t, StateWarning, getState(t, svc, "tenant-a", "veh-a1").State)

	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 26), 2)
	assert.Equal(t, StateWarning, getState(t, svc, "tenant-a", "veh-a1").State, "clear also debounces")
	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 26), 1)
	assert.Equal(t, StateNormal, getState(t, svc, "tenant-a", "veh-a1").State)
	assert.Equal(t, 0, openAlerts(t, db, "tenant-a"))
}

func TestEvaluate_RaiseClearRaise(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)

	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 19), 3)
	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 26), 3)
	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 19), 3)

	assert.Equal(t, 1, openAlerts(t, db, "tenant-a"))
	assert.Equal(t, 2, totalAlerts(t, db, "tenant-a"), "a new episode opens a new alert after the first resolved")
}

func TestEvaluate_NoStormOnSlosh(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 5)

	slosh := []float64{18, 31, 17, 30, 19, 32, 16, 29, 18, 31, 17, 30, 19, 32, 16, 29, 18, 31, 17, 30}
	for _, level := range slosh {
		_, err := svc.Evaluate(context.Background(), sample(clock, "tenant-a", "veh-a1", level))
		require.NoError(t, err)
		clock.Advance(30 * time.Second)
	}
	assert.LessOrEqual(t, totalAlerts(t, db, "tenant-a"), 1, "slosh may raise at most one alert, never a storm")

	var raised int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM low_fuel_alert_events
		WHERE tenant_id = 'tenant-a' AND event_type = 'raised'`).Scan(&raised))
	assert.LessOrEqual(t, raised, 1)
}

func TestEvaluate_MedianSmoothing(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 5)

	for _, level := range []float64{10, 50, 10, 50, 10} {
		_, err := svc.Evaluate(context.Background(), sample(clock, "tenant-a", "veh-a1", level))
		require.NoError(t, err)
	}
	st := getState(t, svc, "tenant-a", "veh-a1")
	require.NotNil(t, st.SmoothedLevelPct)
	assert.InDelta(t, 10, *st.SmoothedLevelPct, 0.001, "median ignores the two spikes, unlike a mean")
}

func TestEvaluate_UnitNormalization(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)

	// veh-a1 has a 100 L tank: 19 L = 19% -> raises.
	s := sample(clock, "tenant-a", "veh-a1", 19)
	s.Unit = UnitLitres
	evalN(t, svc, clock, s, 3)
	assert.Equal(t, 1, openAlerts(t, db, "tenant-a"))

	// veh-a2 has a 50 L tank: 19 L = 38% -> never raises.
	s = sample(clock, "tenant-a", "veh-a2", 19)
	s.Unit = UnitLitres
	evalN(t, svc, clock, s, 5)
	assert.Equal(t, StateNormal, getState(t, svc, "tenant-a", "veh-a2").State)

	// Impossible litre reading -> sensor fault, latch untouched.
	s = sample(clock, "tenant-a", "veh-a2", 500)
	s.Unit = UnitLitres
	res := evalN(t, svc, clock, s, 1)
	assert.Equal(t, EventSensorFault, res.Action)
	var faults int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM low_fuel_alert_events
		WHERE tenant_id = 'tenant-a' AND vehicle_id = 'veh-a2' AND event_type = 'sensor_fault'`).Scan(&faults))
	assert.Equal(t, 1, faults)
}

func TestEvaluate_SensorFaultThrottledAndPercentRange(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)

	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 150), 5)
	var faults int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM low_fuel_alert_events
		WHERE tenant_id = 'tenant-a' AND vehicle_id = 'veh-a1' AND event_type = 'sensor_fault'`).Scan(&faults))
	assert.Equal(t, 1, faults, "a dead sensor logs once per throttle window, not once per frame")
}

func TestEvaluate_TenantIsolation(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)
	ctx := context.Background()

	// Cross-tenant vehicle: never resolved, never latched.
	_, err := svc.Evaluate(ctx, sample(clock, "tenant-b", "veh-a1", 10))
	assert.ErrorIs(t, err, ErrNotFound)

	// Context tenant wins over the sample's tenant.
	ctxB := shared.ContextWithTenantID(ctx, "tenant-b")
	_, err = svc.Evaluate(ctxB, sample(clock, "tenant-a", "veh-a1", 10))
	assert.ErrorIs(t, err, ErrNotFound)

	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 19), 3)
	require.Equal(t, 1, openAlerts(t, db, "tenant-a"))

	states, err := svc.ListStates(ctx, "tenant-b", 100)
	require.NoError(t, err)
	assert.Empty(t, states)
	events, err := svc.ListEvents(ctx, "tenant-b", "", 100)
	require.NoError(t, err)
	assert.Empty(t, events)
	_, _, err = svc.Detail(ctx, "tenant-b", "veh-a1")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestEvaluate_TenantScopedRuleOverride(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)

	_, err := db.Exec(`INSERT INTO rule_overrides
		(id, rule_id, entity_id, severity, threshold, cooldown_seconds, channels, is_active, created_at,
		 tenant_id, entity_type, rearm_threshold, debounce_samples, recipients)
		VALUES ('ov-a','rule_low_fuel',NULL,NULL,30,NULL,NULL,1,CURRENT_TIMESTAMP,
			'tenant-a','vehicle',35,3,NULL)`)
	require.NoError(t, err)

	// 22% is below tenant-a's 30% override but above tenant-b's seeded 20%.
	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 22), 3)
	assert.Equal(t, StateWarning, getState(t, svc, "tenant-a", "veh-a1").State)
	evalN(t, svc, clock, sample(clock, "tenant-b", "veh-b1", 22), 3)
	assert.Equal(t, StateNormal, getState(t, svc, "tenant-b", "veh-b1").State)
}

func TestSweepStale(t *testing.T) {
	db := newTestDB(t)
	clock := &testClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	svc := newTestService(t, db, clock, 1)
	ctx := context.Background()

	evalN(t, svc, clock, sample(clock, "tenant-a", "veh-a1", 19), 3)
	evalN(t, svc, clock, sample(clock, "tenant-b", "veh-b1", 19), 3)
	require.Equal(t, 2, openAlerts(t, db, "tenant-a")+openAlerts(t, db, "tenant-b"))

	_, err := db.Exec(`UPDATE low_fuel_alert_states SET last_evaluated_at = '2026-12-01 05:00:00'`)
	require.NoError(t, err)
	clock.Advance(3 * time.Hour)

	n, err := svc.SweepStale(ctx, "tenant-a", 2*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the sweep is tenant-scoped from the handler")
	assert.Equal(t, 0, openAlerts(t, db, "tenant-a"))
	assert.Equal(t, 1, openAlerts(t, db, "tenant-b"), "another tenant's latch is untouched")
	assert.Equal(t, StateNormal, getState(t, svc, "tenant-a", "veh-a1").State)

	var cleared int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM low_fuel_alert_events
		WHERE tenant_id = 'tenant-a' AND event_type = 'cleared' AND details LIKE '%stale_state%'`).Scan(&cleared))
	assert.Equal(t, 1, cleared)
}

func TestNormalizeLevel(t *testing.T) {
	pct, err := NormalizeLevel(18, UnitPercent, 0)
	require.NoError(t, err)
	assert.Equal(t, 18.0, pct)

	pct, err = NormalizeLevel(18, UnitLitres, 90)
	require.NoError(t, err)
	assert.InDelta(t, 20, pct, 0.001)

	_, err = NormalizeLevel(18, UnitLitres, 0)
	assert.ErrorIs(t, err, ErrSensorFault)
	_, err = NormalizeLevel(101, UnitPercent, 0)
	assert.ErrorIs(t, err, ErrSensorFault)
	_, err = NormalizeLevel(10, "gallons", 100)
	assert.ErrorIs(t, err, ErrSensorFault)
}
