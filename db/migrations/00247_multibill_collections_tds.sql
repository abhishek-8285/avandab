-- +goose Up
-- 00247: multi-bill collections with TDS.
-- One payment link covers N unpaid invoices of a customer. A payment is
-- allocated across the bills FIFO or manually; the customer-entered TDS
-- deduction is netted out of the tendered amount and parked in a TDS
-- receivable ledger. Money is INTEGER minor units (paise), matching
-- collection_outcomes and money_ledger.
CREATE TABLE IF NOT EXISTS collection_payment_links (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL,
    customer_id        TEXT NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
    link_code          TEXT NOT NULL,
    status             TEXT NOT NULL DEFAULT 'open'
                       CHECK (status IN ('open','partially_paid','paid','disputed','cancelled','expired')),
    allocation_mode    TEXT NOT NULL DEFAULT 'fifo' CHECK (allocation_mode IN ('fifo','manual')),
    total_minor        INTEGER NOT NULL DEFAULT 0 CHECK (total_minor >= 0),
    paid_minor         INTEGER NOT NULL DEFAULT 0 CHECK (paid_minor >= 0),
    tds_minor          INTEGER NOT NULL DEFAULT 0 CHECK (tds_minor >= 0),
    open_balance_minor INTEGER NOT NULL DEFAULT 0 CHECK (open_balance_minor >= 0),
    dispute_reason     TEXT NOT NULL DEFAULT '',
    rejection_reason   TEXT NOT NULL DEFAULT '',
    expires_at         DATETIME,
    created_by         TEXT NOT NULL DEFAULT '',
    created_at         DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at         DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_collection_payment_links_code
    ON collection_payment_links (tenant_id, link_code);
CREATE INDEX IF NOT EXISTS idx_collection_payment_links_customer
    ON collection_payment_links (tenant_id, customer_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS collection_payment_link_bills (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    link_id          TEXT NOT NULL REFERENCES collection_payment_links(id) ON DELETE CASCADE,
    invoice_id       TEXT NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    amount_due_minor INTEGER NOT NULL CHECK (amount_due_minor >= 0),
    allocated_minor  INTEGER NOT NULL DEFAULT 0 CHECK (allocated_minor >= 0),
    position         INTEGER NOT NULL DEFAULT 0,
    UNIQUE (link_id, invoice_id)
);

CREATE INDEX IF NOT EXISTS idx_collection_link_bills_invoice
    ON collection_payment_link_bills (tenant_id, invoice_id);
CREATE INDEX IF NOT EXISTS idx_collection_link_bills_link
    ON collection_payment_link_bills (link_id, position);

CREATE TABLE IF NOT EXISTS collection_payment_link_allocations (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    link_id      TEXT NOT NULL REFERENCES collection_payment_links(id) ON DELETE CASCADE,
    bill_id      TEXT NOT NULL REFERENCES collection_payment_link_bills(id) ON DELETE CASCADE,
    invoice_id   TEXT NOT NULL,
    amount_minor INTEGER NOT NULL CHECK (amount_minor > 0),
    tds_minor    INTEGER NOT NULL DEFAULT 0 CHECK (tds_minor >= 0),
    cash_minor   INTEGER NOT NULL DEFAULT 0 CHECK (cash_minor >= 0),
    mode         TEXT NOT NULL DEFAULT 'fifo' CHECK (mode IN ('fifo','manual')),
    reference    TEXT NOT NULL DEFAULT '',
    recorded_by  TEXT NOT NULL DEFAULT '',
    created_at   DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_collection_link_allocations_link
    ON collection_payment_link_allocations (tenant_id, link_id, created_at);

CREATE TABLE IF NOT EXISTS collection_tds_receivables (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    customer_id  TEXT NOT NULL,
    link_id      TEXT REFERENCES collection_payment_links(id) ON DELETE SET NULL,
    invoice_id   TEXT REFERENCES invoices(id) ON DELETE SET NULL,
    section      TEXT NOT NULL DEFAULT '194C',
    amount_minor INTEGER NOT NULL CHECK (amount_minor > 0),
    status       TEXT NOT NULL DEFAULT 'receivable'
                 CHECK (status IN ('receivable','realized','written_off')),
    note         TEXT NOT NULL DEFAULT '',
    created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    realized_at  DATETIME
);

CREATE INDEX IF NOT EXISTS idx_collection_tds_customer
    ON collection_tds_receivables (tenant_id, customer_id, status, created_at DESC);

-- Tenant FK enforcement per the 00103 convention (SQLite cannot add a real FK
-- to an existing table; triggers are the house rule).
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_payment_links_tenant_fk_insert
BEFORE INSERT ON collection_payment_links
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_payment_links.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_payment_links_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_payment_links
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_payment_links.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_link_bills_tenant_fk_insert
BEFORE INSERT ON collection_payment_link_bills
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_payment_link_bills.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_link_bills_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_payment_link_bills
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_payment_link_bills.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_link_allocations_tenant_fk_insert
BEFORE INSERT ON collection_payment_link_allocations
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_payment_link_allocations.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_link_allocations_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_payment_link_allocations
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_payment_link_allocations.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_tds_receivables_tenant_fk_insert
BEFORE INSERT ON collection_tds_receivables
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_tds_receivables.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_tds_receivables_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_tds_receivables
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'collection_tds_receivables.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_collection_tds_receivables_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_collection_tds_receivables_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_collection_link_allocations_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_collection_link_allocations_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_collection_link_bills_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_collection_link_bills_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_collection_payment_links_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_collection_payment_links_tenant_fk_insert;
DROP TABLE IF EXISTS collection_tds_receivables;
DROP TABLE IF EXISTS collection_payment_link_allocations;
DROP TABLE IF EXISTS collection_payment_link_bills;
DROP TABLE IF EXISTS collection_payment_links;
