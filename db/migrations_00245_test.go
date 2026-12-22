package db_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

// TestMigration00245_3PLClientHierarchy proves the client hierarchy applies,
// enforces tenant-scoped identity, extends the existing tables append-only and
// rolls back cleanly.
func TestMigration00245_3PLClientHierarchy(t *testing.T) {
	name := fmt.Sprintf("test_mig_00245_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	defer db.Close()

	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.UpTo(db, "migrations", 245))

	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES ('t-3pl', '3PL Co', '3pl-co')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO clients (id, tenant_id, code, name, brand_name)
		VALUES ('cl-1', 't-3pl', 'ACME', 'Acme 3PL', 'Acme Portal')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO clients (id, tenant_id, code, name)
		VALUES ('cl-dup', 't-3pl', 'ACME', 'Duplicate')`)
	require.Error(t, err, "client code is unique per tenant")

	_, err = db.Exec(`INSERT INTO client_contracts (id, tenant_id, client_id, agreement_number, valid_from)
		VALUES ('ct-1', 't-3pl', 'cl-1', 'AGR-1', datetime('now'))`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO client_contacts (id, tenant_id, client_id, name, user_id)
		VALUES ('cc-1', 't-3pl', 'cl-1', 'Ops', 'u-1')`)
	require.NoError(t, err)

	// Append-only links on the existing aggregates.
	_, err = db.Exec(`UPDATE bookings SET client_id = 'cl-1' WHERE 0 = 1`)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE invoices SET client_id = 'cl-1' WHERE 0 = 1`)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE freight_rate_cards SET client_id = 'cl-1' WHERE 0 = 1`)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE customer_users SET client_id = 'cl-1' WHERE 0 = 1`)
	require.NoError(t, err)

	require.NoError(t, goose.DownTo(db, "migrations", 244))

	_, err = db.Exec(`SELECT COUNT(*) FROM clients`)
	require.Error(t, err, "expected clients gone after rollback")
	_, err = db.Exec(`UPDATE bookings SET client_id = 'cl-1' WHERE 0 = 1`)
	require.Error(t, err, "expected bookings.client_id gone after rollback")
}
