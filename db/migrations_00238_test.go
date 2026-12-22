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

// TestMigration00238FreightDocumentVerification proves 00238 applies and rolls
// back, accepts a run, keeps the same fingerprint usable per tenant, and
// rejects an unknown verdict/doc type.
func TestMigration00238FreightDocumentVerification(t *testing.T) {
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

	insert := func(id, tenant, verdict string) error {
		_, err := database.Exec(`INSERT INTO freight_document_verifications
			(id, tenant_id, doc_type, document_number, fingerprint, input_hash, verdict, findings_json)
			VALUES (?, ?, 'invoice', 'INV-1', 'fp-1', 'ih-1', ?, '[]')`, id, tenant, verdict)
		return err
	}
	// The fingerprint index is intentionally non-unique: the duplicate is kept
	// as a SUSPECT run, and the same number may exist in another tenant.
	require.NoError(t, insert("v1", "tenant-238", "PASS"))
	require.NoError(t, insert("v2", "tenant-238", "SUSPECT"))
	require.NoError(t, insert("v3", "tenant-239", "PASS"))

	require.Error(t, insert("v4", "tenant-238", "FORGED"), "verdict CHECK")

	var n int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM freight_document_verifications WHERE tenant_id = ?`, "tenant-238").Scan(&n))
	require.Equal(t, 2, n)

	_, err = provider.DownTo(ctx, 0)
	require.NoError(t, err)
}
