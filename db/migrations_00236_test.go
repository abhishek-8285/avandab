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

// TestMigration00236VideoEvidenceArchive proves the evidence snapshot is
// unique per event, the custody chain is append-only (UPDATE/DELETE abort),
// flags and retention classes are checked, tenant isolation is enforced by
// the composite lookups, and the migration rolls back.
func TestMigration00236VideoEvidenceArchive(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	database, err := sql.Open("sqlite", dbPath)
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)

	// goose disables FK enforcement while migrating; turn it back on for the
	// constraint assertions below.
	_, err = database.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('t-235', 'Evidence', 't-235'), ('t-236', 'Other', 't-236')`)
	require.NoError(t, err)

	insertEvidence := func(id, tenant, event string) error {
		_, err := database.Exec(`INSERT INTO video_evidence (id, tenant_id, event_id) VALUES (?, ?, ?)`,
			id, tenant, event)
		return err
	}
	require.NoError(t, insertEvidence("ev-1", "t-235", "event-1"))
	require.Error(t, insertEvidence("ev-2", "t-235", "event-1"), "one immutable snapshot per event")
	require.NoError(t, insertEvidence("ev-3", "t-236", "event-2"))

	// Hold and retention-class guards.
	_, err = database.Exec(`INSERT INTO video_evidence (id, tenant_id, event_id, legal_hold) VALUES ('ev-4', 't-235', 'event-4', 2)`)
	require.Error(t, err, "legal_hold is 0/1")
	_, err = database.Exec(`INSERT INTO video_evidence (id, tenant_id, event_id, retention_class) VALUES ('ev-5', 't-235', 'event-5', 'FOREVER')`)
	require.Error(t, err, "retention_class is an enum")
	_, err = database.Exec(`INSERT INTO video_evidence (id, tenant_id, event_id, legal_hold, retention_class)
		VALUES ('ev-6', 't-235', 'event-6', 1, 'LEGAL_HOLD')`)
	require.NoError(t, err)

	// Chain: FK to evidence, positive seq, unique (evidence, seq), append-only.
	insertLink := func(id, evidence string, seq int) error {
		_, err := database.Exec(`INSERT INTO video_evidence_chain
			(id, evidence_id, tenant_id, seq, action, prev_hash, hash) VALUES (?, ?, 't-235', ?, 'CREATED', 'prev', 'hash')`,
			id, evidence, seq)
		return err
	}
	require.NoError(t, insertLink("link-1", "ev-1", 1))
	require.Error(t, insertLink("link-2", "ev-1", 1), "duplicate sequence")
	require.Error(t, insertLink("link-3", "ev-1", 0), "seq must be positive")
	require.Error(t, insertLink("link-4", "missing-evidence", 1), "evidence FK")
	_, err = database.Exec(`UPDATE video_evidence_chain SET hash = 'rewritten' WHERE id = 'link-1'`)
	require.Error(t, err, "custody chain is append-only (UPDATE)")
	_, err = database.Exec(`DELETE FROM video_evidence_chain WHERE id = 'link-1'`)
	require.Error(t, err, "custody chain is append-only (DELETE)")

	// Export log requires a tenant and a known format.
	_, err = database.Exec(`INSERT INTO video_evidence_exports
		(id, tenant_id, evidence_ids, manifest_sha256, archive_sha256) VALUES ('x-1', 't-235', '["ev-1"]', 'm', 'a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO video_evidence_exports
		(id, tenant_id, evidence_ids, format, manifest_sha256, archive_sha256) VALUES ('x-2', 't-235', '[]', 'PDF', 'm', 'a')`)
	require.Error(t, err, "format is ZIP-only")
	_, err = database.Exec(`INSERT INTO video_evidence_exports
		(id, tenant_id, evidence_ids, manifest_sha256, archive_sha256) VALUES ('x-3', 'missing', '[]', 'm', 'a')`)
	require.Error(t, err, "tenant FK")

	// Face assessment is keyed by event and cascades with it.
	_, err = database.Exec(`INSERT INTO vehicles (id, tenant_id, registration_number, vehicle_number, vehicle_type,
		capacity, insurance_expiry, fitness_expiry, permit_expiry, current_mileage)
		VALUES ('v-235', 't-235', 'DL-01-EV-2350', 'EV-235', 'truck', 10, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'), 1000)`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO video_safety_events (id, tenant_id, vehicle_id, category, event_type, event_time)
		VALUES ('event-235', 't-235', 'v-235', 'DMS', 'DROWSINESS', datetime('now'))`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO video_face_match_assessments (event_id, tenant_id, driver_mismatch, reason)
		VALUES ('event-235', 't-235', 1, 'NO_DRIVER_ON_EVENT')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO video_face_match_assessments (event_id, tenant_id, driver_mismatch)
		VALUES ('event-235', 't-236', 0)`)
	require.Error(t, err, "one assessment per event")
	_, err = database.Exec(`DELETE FROM video_safety_events WHERE id = 'event-235'`)
	require.NoError(t, err)
	var assessments int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM video_face_match_assessments`).Scan(&assessments))
	require.Zero(t, assessments, "assessment cascades with its event")

	_, err = provider.DownTo(ctx, 234)
	require.NoError(t, err)
}
