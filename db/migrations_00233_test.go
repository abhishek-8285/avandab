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

// TestMigration00233LiveRowUniqueIndexes proves each partial unique index
// rejects a second live row, ignores terminal rows, and keeps its declared
// scope; then proves the migration rolls back.
func TestMigration00233LiveRowUniqueIndexes(t *testing.T) {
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

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('t-233', 'Live', 't-233'), ('t-234', 'Other', 't-234')`)
	require.NoError(t, err)

	// load_plans: one live plan per trip, terminal states release it.
	plan := func(id, tenant, trip, status string) error {
		_, err := database.Exec(`INSERT INTO load_plans (id, tenant_id, plan_number, status, trip_id)
			VALUES (?, ?, ?, ?, ?)`, id, tenant, "LP-"+id, status, trip)
		return err
	}
	require.NoError(t, plan("p1", "t-233", "trip-233", "DRAFT"))
	require.Error(t, plan("p2", "t-233", "trip-233", "PLANNED"), "second live plan for the trip")
	require.NoError(t, plan("p3", "t-233", "trip-233", "COMPLETED"), "completed is not live")
	require.NoError(t, plan("p4", "t-233", "trip-233", "CANCELLED"), "cancelled is not live")
	_, err = database.Exec(`UPDATE load_plans SET status = 'COMPLETED' WHERE id = 'p1'`)
	require.NoError(t, err)
	require.NoError(t, plan("p5", "t-233", "trip-233", "IN_TRANSIT"), "terminal state releases the trip")
	require.NoError(t, plan("p6", "t-233", "", "DRAFT"), "plans without a trip are unconstrained")

	// call_jobs: one live dispatch_ai call per tenant+offer.
	call := func(id, tenant, purpose, offer, status string) error {
		_, err := database.Exec(`INSERT INTO call_jobs
			(id, tenant_id, purpose, dispatch_offer_id, recipient_type, status)
			VALUES (?, ?, ?, ?, 'driver', ?)`, id, tenant, purpose, offer, status)
		return err
	}
	require.NoError(t, call("c1", "t-233", "dispatch_ai", "off-233", "queued"))
	require.Error(t, call("c2", "t-233", "dispatch_ai", "off-233", "dialing"), "second live dispatch call")
	require.NoError(t, call("c3", "t-233", "dispatch_ai", "off-233", "completed"), "terminal releases it")
	require.NoError(t, call("c4", "t-233", "alert_ivr", "off-233", "queued"), "alert_ivr is outside the predicate")
	require.NoError(t, call("c5", "t-234", "dispatch_ai", "off-233", "queued"), "other tenant is a different offer owner")

	// voice_escalation_log: one live attempt per alert level.
	attempt := func(id, tenant, alert string, level int, status string) error {
		_, err := database.Exec(`INSERT INTO voice_escalation_log
			(id, tenant_id, alert_id, level, action, status)
			VALUES (?, ?, ?, ?, 'VOICE', ?)`, id, tenant, alert, level, status)
		return err
	}
	require.NoError(t, attempt("v1", "t-233", "al-233", 1, "SENT"))
	require.Error(t, attempt("v2", "t-233", "al-233", 1, "PENDING"), "second live attempt for the level")
	require.NoError(t, attempt("v3", "t-233", "al-233", 1, "FAILED"), "failed releases it for a retry")
	require.NoError(t, attempt("v4", "t-233", "al-233", 1, "ACKED"), "acked is terminal")
	require.NoError(t, attempt("v5", "t-233", "al-233", 2, "SENT"), "another level is independent")

	// sim_tracking_devices: SIM serial unique per tenant, NULLs exempt.
	device := func(id, tenant string, iccid any) error {
		_, err := database.Exec(`INSERT INTO sim_tracking_devices (id, tenant_id, iccid)
			VALUES (?, ?, ?)`, id, tenant, iccid)
		return err
	}
	require.NoError(t, device("d1", "t-233", "899100233"))
	require.Error(t, device("d2", "t-233", "899100233"), "same SIM serial in one tenant")
	require.NoError(t, device("d3", "t-234", "899100233"), "tenant scoped")
	require.NoError(t, device("d4", "t-233", nil))
	require.NoError(t, device("d5", "t-233", nil), "NULL serials are distinct")

	_, err = provider.DownTo(ctx, 232)
	require.NoError(t, err)
}
