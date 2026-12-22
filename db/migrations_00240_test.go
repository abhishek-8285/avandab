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

// TestMigration00240OrderIntake proves 00240 applies and rolls back, that the
// idempotency/external-reference/content dedupe indexes hold, that rejected
// rows release the content hash for a retry, and that the tenant FK trigger
// fails closed.
func TestMigration00240OrderIntake(t *testing.T) {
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
		('t-238', 'Intake', 't-238'), ('t-238b', 'Intake B', 't-238b')`)
	require.NoError(t, err)

	insert := func(id, tenant, channel, ref, idem, hash, status string) error {
		_, err := database.Exec(`INSERT INTO order_intake_staging
			(id, tenant_id, channel, external_reference, idempotency_key, content_hash, status)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, tenant, channel, ref, idem, hash, status)
		return err
	}

	require.NoError(t, insert("o1", "t-238", "api", "PO-1", "k1", "h1", "validated"))
	require.Error(t, insert("o2", "t-238", "api", "PO-1", "k2", "h2", "validated"),
		"same channel+external reference is a duplicate")
	require.NoError(t, insert("o3", "t-238", "email", "PO-1", "k3", "h3", "validated"),
		"the reference namespace is per channel")
	require.Error(t, insert("o4", "t-238", "csv", "", "k4", "h1", "validated"),
		"same content hash is a duplicate while active")
	require.NoError(t, insert("o5", "t-238b", "api", "PO-1", "k1", "h1", "validated"),
		"another tenant has its own namespace")
	require.Error(t, insert("o6", "t-238", "api", "PO-2", "k1", "h6", "validated"),
		"idempotency key is unique per tenant")

	// Rejecting frees the content hash for a corrected retry (new idem key).
	_, err = database.Exec(`UPDATE order_intake_staging SET status = 'rejected' WHERE id = 'o1'`)
	require.NoError(t, err)
	require.NoError(t, insert("o7", "t-238", "api", "PO-1", "k7", "h1", "validated"))

	// Tenant FK trigger fails closed on an unknown tenant.
	_, err = database.Exec(`INSERT INTO order_intake_staging
		(id, tenant_id, channel, idempotency_key, content_hash)
		VALUES ('o8', 'does-not-exist', 'api', 'k8', 'h8')`)
	require.Error(t, err, "tenant trigger must reject an unknown tenant")

	// Status CHECK is authoritative.
	_, err = database.Exec(`INSERT INTO order_intake_staging
		(id, tenant_id, channel, idempotency_key, content_hash, status)
		VALUES ('o9', 't-238', 'api', 'k9', 'h9', 'bogus')`)
	require.Error(t, err, "unknown status must be rejected")

	// Down removes the table, Up re-creates it.
	_, err = provider.DownTo(ctx, 237)
	require.NoError(t, err)
	var n int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='order_intake_staging'`).Scan(&n))
	require.Equal(t, 0, n, "down must drop the staging table")
	_, err = provider.Up(ctx)
	require.NoError(t, err)
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='order_intake_staging'`).Scan(&n))
	require.Equal(t, 1, n)
}
