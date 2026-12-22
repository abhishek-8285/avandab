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

// TestMigration00235CoachingAutoTrigger proves the trigger-event provenance
// column: one assignment per (tenant, event, module), NULL stays free for
// manual work, and the migration rolls back.
func TestMigration00235CoachingAutoTrigger(t *testing.T) {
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
		('t-235', 'Trigger', 't-235'), ('t-236', 'Other', 't-236')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, license_number, license_expiry, status)
		VALUES ('d-235', 't-235', 'D-235', 'A', 'B', '+910000000000', 'DL-235', date('now','+1 year'), 'available')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO coaching_modules (id, tenant_id, code, title, content_json, status)
		VALUES ('m-235', 't-235', 'C-235', 'M', '[]', 'PUBLISHED'),
		       ('m-236', 't-235', 'C-236', 'M2', '[]', 'PUBLISHED')`)
	require.NoError(t, err)

	insert := func(id, tenant, module, trigger any) error {
		_, err := database.Exec(`INSERT INTO coaching_assignments
			(id, tenant_id, driver_id, module_id, trigger_event_id) VALUES (?, ?, 'd-235', ?, ?)`,
			id, tenant, module, trigger)
		return err
	}

	require.NoError(t, insert("a1", "t-235", "m-235", "evt-1"))
	require.Error(t, insert("a2", "t-235", "m-235", "evt-1"),
		"the same event cannot open the same module twice")
	require.NoError(t, insert("a3", "t-235", "m-236", "evt-1"),
		"a different module is a different coaching action")
	require.NoError(t, insert("a4", "t-236", "m-235", "evt-1"),
		"tenant is part of the idempotency key")
	require.NoError(t, insert("a5", "t-235", "m-235", nil))
	require.NoError(t, insert("a6", "t-235", "m-235", nil),
		"manual assignments (NULL trigger) are not constrained")

	var trigger sql.NullString
	require.NoError(t, database.QueryRow(`SELECT trigger_event_id FROM coaching_assignments WHERE id = 'a1'`).Scan(&trigger))
	require.Equal(t, "evt-1", trigger.String)

	_, err = provider.DownTo(ctx, 234)
	require.NoError(t, err)
}
