-- PG port of 00246_multibill_collections_tds.sql
-- +goose Up
-- 00246: multi-bill collections with TDS. Tenant FKs are real REFERENCES here;
-- SQLite uses the 00103 trigger convention. Money is INTEGER minor units.
CREATE TABLE IF NOT EXISTS collection_payment_links (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants(id),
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
    expires_at         TIMESTAMPTZ,
    created_by         TEXT NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_collection_payment_links_code
    ON collection_payment_links (tenant_id, link_code);
CREATE INDEX IF NOT EXISTS idx_collection_payment_links_customer
    ON collection_payment_links (tenant_id, customer_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS collection_payment_link_bills (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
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
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    link_id      TEXT NOT NULL REFERENCES collection_payment_links(id) ON DELETE CASCADE,
    bill_id      TEXT NOT NULL REFERENCES collection_payment_link_bills(id) ON DELETE CASCADE,
    invoice_id   TEXT NOT NULL,
    amount_minor INTEGER NOT NULL CHECK (amount_minor > 0),
    tds_minor    INTEGER NOT NULL DEFAULT 0 CHECK (tds_minor >= 0),
    cash_minor   INTEGER NOT NULL DEFAULT 0 CHECK (cash_minor >= 0),
    mode         TEXT NOT NULL DEFAULT 'fifo' CHECK (mode IN ('fifo','manual')),
    reference    TEXT NOT NULL DEFAULT '',
    recorded_by  TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_collection_link_allocations_link
    ON collection_payment_link_allocations (tenant_id, link_id, created_at);

CREATE TABLE IF NOT EXISTS collection_tds_receivables (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    customer_id  TEXT NOT NULL,
    link_id      TEXT REFERENCES collection_payment_links(id) ON DELETE SET NULL,
    invoice_id   TEXT REFERENCES invoices(id) ON DELETE SET NULL,
    section      TEXT NOT NULL DEFAULT '194C',
    amount_minor INTEGER NOT NULL CHECK (amount_minor > 0),
    status       TEXT NOT NULL DEFAULT 'receivable'
                 CHECK (status IN ('receivable','realized','written_off')),
    note         TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    realized_at  TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_collection_tds_customer
    ON collection_tds_receivables (tenant_id, customer_id, status, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS collection_tds_receivables;
DROP TABLE IF EXISTS collection_payment_link_allocations;
DROP TABLE IF EXISTS collection_payment_link_bills;
DROP TABLE IF EXISTS collection_payment_links;
