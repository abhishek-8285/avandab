-- PG port of 00245_3pl_client_hierarchy.sql
-- +goose Up
-- 00245: 3PL client hierarchy (clients, contacts, agreements, nullable
-- client_id links). Tenant FKs are real REFERENCES here; SQLite uses the
-- 00103 trigger convention. No new permissions: customers:read/write.

CREATE TABLE IF NOT EXISTS clients (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    code                TEXT NOT NULL,
    name                TEXT NOT NULL,
    billing_name        TEXT NOT NULL DEFAULT '',
    billing_email       TEXT NOT NULL DEFAULT '',
    billing_address     TEXT NOT NULL DEFAULT '',
    gstin               TEXT NOT NULL DEFAULT '',
    billing_cycle       TEXT NOT NULL DEFAULT 'monthly'
                        CHECK (billing_cycle IN ('weekly','fortnightly','monthly','quarterly')),
    credit_limit        DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (credit_limit >= 0),
    contract_valid_from TIMESTAMPTZ,
    contract_valid_to   TIMESTAMPTZ,
    brand_name          TEXT NOT NULL DEFAULT '',
    brand_logo_url      TEXT NOT NULL DEFAULT '',
    brand_color         TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','inactive')),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, code)
);

CREATE INDEX IF NOT EXISTS idx_clients_tenant_status ON clients (tenant_id, status);

CREATE TABLE IF NOT EXISTS client_contacts (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL REFERENCES tenants(id),
    client_id  TEXT NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
    name       TEXT NOT NULL DEFAULT '',
    email      TEXT NOT NULL DEFAULT '',
    phone      TEXT NOT NULL DEFAULT '',
    role       TEXT NOT NULL DEFAULT '',
    user_id    TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_client_contacts_client ON client_contacts (tenant_id, client_id);

CREATE TABLE IF NOT EXISTS client_contracts (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    client_id        TEXT NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
    agreement_number TEXT NOT NULL,
    name             TEXT NOT NULL DEFAULT '',
    valid_from       TIMESTAMPTZ NOT NULL,
    valid_to         TIMESTAMPTZ,
    rate_card_id     TEXT,
    status           TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','expired','cancelled')),
    notes            TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, agreement_number)
);

CREATE INDEX IF NOT EXISTS idx_client_contracts_client_validity
    ON client_contracts (tenant_id, client_id, valid_from, valid_to);

ALTER TABLE bookings ADD COLUMN IF NOT EXISTS client_id TEXT;
ALTER TABLE invoices ADD COLUMN IF NOT EXISTS client_id TEXT;
ALTER TABLE freight_rate_cards ADD COLUMN IF NOT EXISTS client_id TEXT;
ALTER TABLE customer_users ADD COLUMN IF NOT EXISTS client_id TEXT;

CREATE INDEX IF NOT EXISTS idx_bookings_tenant_client ON bookings (tenant_id, client_id);
CREATE INDEX IF NOT EXISTS idx_invoices_tenant_client ON invoices (tenant_id, client_id);
CREATE INDEX IF NOT EXISTS idx_freight_rate_cards_tenant_client ON freight_rate_cards (tenant_id, client_id);

-- +goose Down
DROP INDEX IF EXISTS idx_freight_rate_cards_tenant_client;
DROP INDEX IF EXISTS idx_invoices_tenant_client;
DROP INDEX IF EXISTS idx_bookings_tenant_client;
ALTER TABLE customer_users DROP COLUMN IF EXISTS client_id;
ALTER TABLE freight_rate_cards DROP COLUMN IF EXISTS client_id;
ALTER TABLE invoices DROP COLUMN IF EXISTS client_id;
ALTER TABLE bookings DROP COLUMN IF EXISTS client_id;
DROP TABLE IF EXISTS client_contracts;
DROP TABLE IF EXISTS client_contacts;
DROP TABLE IF EXISTS clients;
