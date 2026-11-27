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

// 00193 backfills the accounting sync queue that 00191 stranded with
// tenant_id=” (audit 2026-11-18 H3). Rows resolvable through their entity
// must get that entity's tenant; unresolvable rows stay ” for the consumer's
// loud report rather than being silently dropped.
func TestMigration00193BackfillAccountingSyncTenant(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	database, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(1)")
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)
	_, err = provider.UpTo(ctx, 192)
	require.NoError(t, err)

	_, err = database.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'A', 'tenant-a'), ('tenant-b', 'B', 'tenant-b')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO customers (id, name, phone, tenant_id)
		VALUES ('cust-a', 'C', '+919000000000', 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO routes (id, source, destination, distance, estimated_hours, standard_fare, tenant_id)
		VALUES ('r-a', 'Mumbai', 'Pune', 150, 4, 5000, 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO bookings (id, booking_number, customer_id, pickup_date, route_id, vehicle_type, price, tenant_id)
		VALUES ('bk-a', 'BK-A', 'cust-a', datetime('now'), 'r-a', 'truck', 100, 'tenant-a')`)
	require.NoError(t, err)
	_, err = database.Exec(`INSERT INTO invoices (id, invoice_number, booking_id, customer_id, subtotal, total, tenant_id)
		VALUES ('inv-a', 'INV-A', 'bk-a', 'cust-a', 100, 100, 'tenant-a')`)
	require.NoError(t, err)

	// Pre-00191 shape: queued rows with the default empty tenant.
	_, err = database.Exec(`INSERT INTO accounting_sync_log
		(id, idempotency_key, direction, entity_type, entity_id, adapter, payload_json, status, tenant_id)
		VALUES ('acc-inv', 'k-inv', 'out', 'invoice', 'inv-a', 'mock', '{}', 'pending', ''),
		       ('acc-orphan', 'k-orphan', 'out', 'journal', 'missing-entity', 'mock', '{}', 'failed', '')`)
	require.NoError(t, err)

	_, err = provider.Up(ctx)
	require.NoError(t, err)

	var invTenant, orphanTenant string
	require.NoError(t, database.QueryRow(`SELECT tenant_id FROM accounting_sync_log WHERE id = 'acc-inv'`).Scan(&invTenant))
	require.Equal(t, "tenant-a", invTenant, "queue row must inherit the tenant of the invoice it references")
	require.NoError(t, database.QueryRow(`SELECT tenant_id FROM accounting_sync_log WHERE id = 'acc-orphan'`).Scan(&orphanTenant))
	require.Equal(t, "", orphanTenant, "unresolvable rows stay empty for the consumer's loud report")

	// Down is an intentional no-op data migration; goose must still accept it.
	_, err = provider.DownTo(ctx, 192)
	require.NoError(t, err)
	_, err = provider.Up(ctx)
	require.NoError(t, err)
}
