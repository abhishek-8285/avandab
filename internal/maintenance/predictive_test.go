package maintenance

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	alertpipeline "transport-app/internal/alerts/pipeline"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/maintenance/domain"
)

// seedRiskVehicle creates one tenant-owned vehicle plus enough signals to land
// in the high/critical band: 3 critical DTCs (2 code families), 2 overdue
// schedules + due flag, a 120-day-old service and 20 harsh-driving events.
func seedRiskVehicle(t *testing.T, db *sql.DB, tenantID, vehicleID, reg string) {
	t.Helper()
	_, err := db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES (?, ?, ?)`, tenantID, tenantID, tenantID)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, registration_number, vehicle_number, vehicle_type, capacity, insurance_expiry, fitness_expiry, permit_expiry, tenant_id, maintenance_due)
		VALUES (?, ?, ?, 'truck', 15, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), ?, date('now'))`,
		vehicleID, reg, reg, tenantID)
	require.NoError(t, err)

	now := time.Now().UTC()
	for i, code := range []string{"P0101", "P0202", "U0100"} {
		_, err = db.Exec(`INSERT INTO dtc_events (id, vehicle_id, dtc_code, severity, occurred_at)
			VALUES (?, ?, ?, 'critical', ?)`, fmt.Sprintf("dtc-%s-%d", vehicleID, i), vehicleID, code, now.Add(-time.Hour))
		require.NoError(t, err)
	}
	for i := 0; i < 2; i++ {
		_, err = db.Exec(`INSERT INTO maintenance_schedules (id, vehicle_id, service_type, due_at, active)
			VALUES (?, ?, 'oil_change', ?, 1)`, fmt.Sprintf("sched-%s-%d", vehicleID, i), vehicleID, now.AddDate(0, 0, -2))
		require.NoError(t, err)
	}
	_, err = db.Exec(`INSERT INTO maintenance_records (id, vehicle_id, service_type, performed_at, tenant_id)
		VALUES (?, ?, 'general', ?, ?)`, "rec-"+vehicleID, vehicleID, now.AddDate(0, 0, -120), tenantID)
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO drivers (id, tenant_id, email, driver_id, first_name, last_name, phone)
		VALUES (?, ?, ?, ?, 'Test', 'Driver', '9999999999')`,
		"drv-"+vehicleID, tenantID, vehicleID+"@x.in", "D-"+vehicleID)
	require.NoError(t, err)
	for i := 0; i < 20; i++ {
		_, err = db.Exec(`INSERT INTO driver_behaviour_events (id, driver_id, vehicle_id, event_type, severity, occurred_at)
			VALUES (?, ?, ?, 'harsh_braking', 'medium', ?)`,
			fmt.Sprintf("beh-%s-%d", vehicleID, i), "drv-"+vehicleID, vehicleID, now.Add(-time.Duration(i)*time.Hour))
		require.NoError(t, err)
	}
}

func TestPredictiveRiskScore_RecomputerPersistsDedupesDraftsOnce(t *testing.T) {
	db := newMaintTestDB(t)
	seedRiskVehicle(t, db, "tenant-A", "veh-risk", "MH01RISK")

	engine := alertpipeline.NewEngine(alertsqlite.NewAlertRepository(db), nil, nil)
	rc := NewRecomputer(db, engine, nil, 0)

	first, err := rc.RecomputeVehicle(context.Background(), "tenant-A", "veh-risk")
	require.NoError(t, err)
	require.NotNil(t, first)
	assert.Contains(t, []string{domain.RiskBandHigh, domain.RiskBandCritical}, first.Band)
	assert.Len(t, first.Factors, 8)
	assert.Equal(t, "tenant-A", first.TenantID)

	// Second sweep: same row, same alert (occurrences++), same draft card.
	_, err = rc.RecomputeVehicle(context.Background(), "tenant-A", "veh-risk")
	require.NoError(t, err)

	var scoreRows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM vehicle_risk_scores WHERE tenant_id='tenant-A' AND vehicle_id='veh-risk'`).Scan(&scoreRows))
	assert.Equal(t, 1, scoreRows, "one score row per vehicle (upsert)")

	var factorJSON string
	require.NoError(t, db.QueryRow(`SELECT factors FROM vehicle_risk_scores WHERE vehicle_id='veh-risk'`).Scan(&factorJSON))
	assert.Contains(t, factorJSON, `"weight"`)
	assert.Contains(t, factorJSON, `"contribution"`)

	var alertCount, occurrences int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(occurrences),0) FROM alerts
		WHERE alert_type='predictive_maintenance_risk' AND entity_id='veh-risk'`).Scan(&alertCount, &occurrences))
	assert.Equal(t, 1, alertCount, "dedupe keeps one open alert per vehicle")
	assert.Equal(t, 2, occurrences, "repeat sweep increments the same alert")

	var woCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM work_orders
		WHERE tenant_id='tenant-A' AND vehicle_id='veh-risk' AND title LIKE 'Predictive risk%'`).Scan(&woCount))
	assert.Equal(t, 1, woCount, "draft work order created exactly once")

	// The draft never approves spend: open, unassigned, no vendor, no actual cost.
	var status, assignee, vendor string
	var estimate, actual sql.NullFloat64
	require.NoError(t, db.QueryRow(`SELECT status, assignee, vendor, cost_estimate, cost_actual FROM work_orders
		WHERE vehicle_id='veh-risk' AND title LIKE 'Predictive risk%'`).Scan(&status, &assignee, &vendor, &estimate, &actual))
	assert.Equal(t, domain.WorkOrderOpen, status)
	assert.Empty(t, assignee)
	assert.Empty(t, vendor)
	assert.False(t, actual.Valid, "no spend is approved automatically")
}

func TestPredictiveRiskScore_TenantIsolationGlobalSweep(t *testing.T) {
	db := newMaintTestDB(t)
	seedRiskVehicle(t, db, "tenant-A", "veh-a", "MH01AAA")
	seedRiskVehicle(t, db, "tenant-B", "veh-b", "MH01BBB")

	rc := NewRecomputer(db, nil, nil, 0)

	// A vehicle outside the caller's tenant is indistinguishable from missing.
	foreign, err := rc.RecomputeVehicle(context.Background(), "tenant-A", "veh-b")
	require.NoError(t, err)
	assert.Nil(t, foreign, "cross-tenant recompute must not score or leak")

	// Leader-elected sweep covers every tenant, attributing from the DB.
	rc.RecomputeAll(context.Background())

	scoresA, err := rc.repo.ListRiskScores(context.Background(), "tenant-A", "", 0)
	require.NoError(t, err)
	require.Len(t, scoresA, 1)
	assert.Equal(t, "veh-a", scoresA[0].VehicleID)

	scoresB, err := rc.repo.ListRiskScores(context.Background(), "tenant-B", "", 0)
	require.NoError(t, err)
	require.Len(t, scoresB, 1)
	assert.Equal(t, "veh-b", scoresB[0].VehicleID)

	// No cross-tenant reads or draft cards.
	got, err := rc.repo.GetRiskScore(context.Background(), "tenant-A", "veh-b")
	require.NoError(t, err)
	assert.Nil(t, got)
	var crossCards int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM work_orders WHERE tenant_id='tenant-A' AND vehicle_id='veh-b'`).Scan(&crossCards))
	assert.Zero(t, crossCards)
}
