package db

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// TestMigration00244PredictiveMaintenanceRisk proves 00244 applies AND rolls
// back (Prove-It #4) against the full chain, that the tenant FK trigger
// rejects foreign writes, and that the alert rule is seeded/removed with it.
func TestMigration00244PredictiveMaintenanceRisk(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	database, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "after up")

	var count int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='vehicle_risk_scores'`).Scan(&count))
	require.Equal(t, 1, count, "risk table exists after up")
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM alert_rules WHERE id='rule_predictive_maint'`).Scan(&count))
	require.Equal(t, 1, count, "predictive alert rule seeded")

	_, err = database.Exec(`INSERT INTO vehicles
		(id, registration_number, vehicle_number, vehicle_type, capacity, insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ('v-risk', 'MH01RISK', 'MH01RISK', 'truck', 10, '2030-01-01', '2030-01-01', '2030-01-01', '1')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO vehicle_risk_scores
		(id, tenant_id, vehicle_id, score, band, factors, recommended_action)
		VALUES ('r1', '1', 'v-risk', 72, 'high', '[]', 'inspect')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO vehicle_risk_scores
		(id, tenant_id, vehicle_id, score, band)
		VALUES ('r2', 'ghost-tenant', 'v-risk', 10, 'low')`)
	require.Error(t, err, "tenant FK trigger must reject an unknown tenant")

	// Roll back only 00244 and verify the table + rule disappear.
	_, err = provider.DownTo(ctx, 243)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "after down")

	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='vehicle_risk_scores'`).Scan(&count))
	require.Zero(t, count, "risk table dropped on down")
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM alert_rules WHERE id='rule_predictive_maint'`).Scan(&count))
	require.Zero(t, count, "predictive alert rule removed on down")
}
