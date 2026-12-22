package sql

// In-memory SQLite tests for the settlement SQL repositories. The DDL mirrors
// the columns of the real migrations (00209 batches, 00111 payouts/ledger,
// 00093 advances, 00082 expenses) that these repositories read/write, the same
// way the settlement application tests build their fixture. No migration edits.

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/settlement/domain"
)

const settlementSQLSchema = `
CREATE TABLE tenants (id TEXT PRIMARY KEY, name TEXT);
INSERT INTO tenants (id, name) VALUES ('tenant-1', 'Tenant 1'), ('tenant-2', 'Tenant 2');

CREATE TABLE drivers (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	first_name TEXT NOT NULL,
	last_name TEXT,
	phone TEXT,
	email TEXT,
	bank_details TEXT
);
INSERT INTO drivers (id, tenant_id, first_name, last_name, bank_details) VALUES
	('drv-1', 'tenant-1', 'Sunil', 'Sharma', '{"account":"1122334455"}'),
	('drv-nobank', 'tenant-1', 'Amit', 'Verma', NULL),
	('drv-2', 'tenant-2', 'Other', 'Driver', NULL);

CREATE TABLE trips (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	driver_id TEXT,
	booking_id TEXT
);
CREATE TABLE bookings (id TEXT PRIMARY KEY, tenant_id TEXT, price REAL);

CREATE TABLE driver_settlements (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	trip_id TEXT NOT NULL,
	driver_id TEXT NOT NULL,
	gross_fare REAL NOT NULL,
	deductions REAL NOT NULL,
	net_payout REAL NOT NULL,
	status TEXT NOT NULL DEFAULT 'calculated',
	commission_rate REAL,
	commission_amount REAL,
	toll_adjustment REAL,
	advance_deductions REAL,
	tds_rate REAL,
	tds_amount REAL,
	created_at DATETIME DEFAULT (datetime('now')),
	updated_at DATETIME DEFAULT (datetime('now'))
);

CREATE TABLE driver_ledger_entries (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	driver_id TEXT NOT NULL,
	trip_id TEXT,
	entry_type TEXT NOT NULL,
	amount REAL NOT NULL,
	currency TEXT NOT NULL DEFAULT 'INR',
	reference_type TEXT NOT NULL,
	reference_id TEXT NOT NULL,
	balance_after REAL NOT NULL,
	description TEXT,
	created_at DATETIME DEFAULT (datetime('now'))
);

CREATE TABLE driver_payout_accounts (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	driver_id TEXT NOT NULL,
	account_holder_name TEXT NOT NULL DEFAULT '',
	account_number_encrypted TEXT NOT NULL DEFAULT '',
	account_number_masked TEXT NOT NULL DEFAULT '',
	ifsc_code TEXT NOT NULL DEFAULT '',
	bank_name TEXT NOT NULL DEFAULT '',
	is_primary INTEGER NOT NULL DEFAULT 1,
	verification_status TEXT NOT NULL DEFAULT 'unverified',
	verification_reference TEXT,
	verified_at DATETIME,
	rejected_reason TEXT,
	created_at DATETIME DEFAULT (datetime('now'))
);

CREATE TABLE payout_instructions (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	driver_id TEXT NOT NULL,
	payout_account_id TEXT,
	amount REAL NOT NULL,
	currency TEXT NOT NULL DEFAULT 'INR',
	idempotency_key TEXT NOT NULL,
	provider_payout_id TEXT,
	status TEXT NOT NULL DEFAULT 'initiated',
	failure_reason TEXT,
	utr TEXT,
	initiated_at DATETIME NOT NULL DEFAULT (datetime('now')),
	completed_at DATETIME,
	created_at DATETIME NOT NULL DEFAULT (datetime('now')),
	updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
	settlement_batch_id TEXT
);

CREATE TABLE provider_events (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	provider TEXT NOT NULL,
	provider_event_id TEXT NOT NULL,
	event_type TEXT NOT NULL,
	payload TEXT NOT NULL,
	processed_at DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE settlement_batches (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	batch_number TEXT NOT NULL,
	provider TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','submitted','processing','paid','partially_paid','failed','cancelled')),
	currency TEXT NOT NULL DEFAULT 'INR',
	total_minor INTEGER NOT NULL DEFAULT 0,
	line_count INTEGER NOT NULL DEFAULT 0 CHECK (line_count >= 0),
	created_by TEXT NOT NULL DEFAULT '',
	submitted_at DATETIME,
	settled_at DATETIME,
	created_at DATETIME NOT NULL DEFAULT (datetime('now')),
	updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
	UNIQUE (tenant_id, batch_number)
);

CREATE TABLE settlement_batch_lines (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	batch_id TEXT NOT NULL REFERENCES settlement_batches(id) ON DELETE CASCADE,
	payout_instruction_id TEXT,
	source_type TEXT NOT NULL DEFAULT 'payout_instruction' CHECK (source_type IN ('payout_instruction','invoice','expense','adjustment','other')),
	source_ref TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	amount_minor INTEGER NOT NULL,
	currency TEXT NOT NULL DEFAULT 'INR',
	payout_mode TEXT NOT NULL DEFAULT 'IMPS',
	payout_vpa TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT (datetime('now')),
	UNIQUE (batch_id, source_ref)
);

CREATE TABLE driver_expenses (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL DEFAULT '1',
	driver_id TEXT,
	trip_id TEXT,
	category TEXT NOT NULL DEFAULT 'advance',
	expense_type TEXT NOT NULL DEFAULT 'advance',
	amount REAL NOT NULL,
	status TEXT NOT NULL DEFAULT 'pending',
	created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE driver_advance_requests (
	id TEXT PRIMARY KEY,
	tenant_id TEXT NOT NULL,
	driver_id TEXT NOT NULL,
	trip_id TEXT,
	amount REAL NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	requested_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	decided_by TEXT,
	decided_at DATETIME,
	settlement_id TEXT
);

CREATE TABLE settlement_lines (id TEXT PRIMARY KEY, trip_id TEXT, amount REAL);
`

func setupSettlementSQLDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s_%d?mode=memory&cache=shared&_pragma=journal_mode(WAL)&_pragma=busy_timeout=5000",
		t.Name(), time.Now().UnixNano())
	db, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	// One connection: a pooled second connection would not see an uncommitted
	// write transaction and the CAS tests would flake.
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(settlementSQLSchema)
	require.NoError(t, err)
	return db
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.Exec(query, args...)
	require.NoError(t, err)
}

func newTestBatch(id, tenantID, number string, status domain.BatchStatus, at time.Time) *domain.SettlementBatch {
	return &domain.SettlementBatch{
		ID: id, TenantID: tenantID, BatchNumber: number, Provider: "razorpayx",
		Status: status, Currency: "INR", TotalMinor: 0, LineCount: 0,
		CreatedBy: "admin-1", CreatedAt: at, UpdatedAt: at,
	}
}
