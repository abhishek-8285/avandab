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

// TestMigration00211AIMasterImport proves the import template/job/row tables
// apply, enforce their uniques, stage validation errors and roll back cleanly.
func TestMigration00211AIMasterImport(t *testing.T) {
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

	_, err = database.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-211', 'Import', 't-211')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO import_templates (id, tenant_id, name, entity_type)
		 VALUES ('tpl-1', 't-211', 'Customers', 'customer')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO import_templates (id, tenant_id, name, entity_type)
		 VALUES ('tpl-2', 't-211', 'Customers', 'customer')`)
	require.Error(t, err, "tenant+name+version must be unique")
	_, err = database.Exec(
		`INSERT INTO import_templates (id, tenant_id, name, entity_type, version)
		 VALUES ('tpl-3', 't-211', 'Customers', 'customer', 2)`)
	require.NoError(t, err, "a new version is a new template row")

	_, err = database.Exec(
		`INSERT INTO import_jobs (id, tenant_id, template_id, entity_type)
		 VALUES ('job-1', 't-211', 'tpl-1', 'customer'), ('job-2', 't-211', 'tpl-3', 'customer')`)
	require.NoError(t, err)

	_, err = database.Exec(
		`INSERT INTO import_rows (id, tenant_id, job_id, row_number, raw_json, validation_errors)
		 VALUES ('row-1', 't-211', 'job-1', 1, '{"name":"A"}', '[]'),
		        ('row-2', 't-211', 'job-1', 2, '{"name":""}', '["name is required"]')`)
	require.NoError(t, err)
	_, err = database.Exec(
		`INSERT INTO import_rows (id, tenant_id, job_id, row_number)
		 VALUES ('row-3', 't-211', 'job-1', 1)`)
	require.Error(t, err, "job+row_number must be unique")
	_, err = database.Exec(
		`INSERT INTO import_rows (id, tenant_id, job_id, row_number)
		 VALUES ('row-4', 't-211', 'job-2', 1)`)
	require.NoError(t, err, "the same row number in another job is allowed")

	var staged string
	require.NoError(t, database.QueryRow(
		`SELECT validation_errors FROM import_rows WHERE id = 'row-2'`).Scan(&staged))
	require.JSONEq(t, `["name is required"]`, staged)

	_, err = database.Exec(
		`INSERT INTO import_jobs (id, tenant_id, entity_type) VALUES ('job-x', 'missing-tenant', 'customer')`)
	require.Error(t, err, "tenant FK trigger must reject an unknown tenant")

	_, err = provider.DownTo(ctx, 210)
	require.NoError(t, err)

	var tables int
	require.NoError(t, database.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name LIKE 'import_%'`).Scan(&tables))
	require.Zero(t, tables, "import tables must be dropped on down")

	_, err = provider.Up(ctx)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "00211 re-up")
}
