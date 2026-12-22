-- +goose Up
-- 00244: 3PL client hierarchy. A client is a customer-of-customer under a
-- tenant: it owns billing terms, contacts, white-label portal branding and
-- one or more agreements with validity windows. Bookings, invoices and
-- freight rate cards gain a nullable client_id (append-only ALTERs, no table
-- rebuild); customer_users gains client_id so a portal login can be pinned to
-- one client. No new permissions: clients reuse customers:read/write.

CREATE TABLE IF NOT EXISTS clients (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL,
    code                TEXT NOT NULL,
    name                TEXT NOT NULL,
    billing_name        TEXT NOT NULL DEFAULT '',
    billing_email       TEXT NOT NULL DEFAULT '',
    billing_address     TEXT NOT NULL DEFAULT '',
    gstin               TEXT NOT NULL DEFAULT '',
    billing_cycle       TEXT NOT NULL DEFAULT 'monthly'
                        CHECK (billing_cycle IN ('weekly','fortnightly','monthly','quarterly')),
    credit_limit        REAL NOT NULL DEFAULT 0 CHECK (credit_limit >= 0),
    contract_valid_from DATETIME,
    contract_valid_to   DATETIME,
    brand_name          TEXT NOT NULL DEFAULT '',
    brand_logo_url      TEXT NOT NULL DEFAULT '',
    brand_color         TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','inactive')),
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, code)
);

CREATE INDEX IF NOT EXISTS idx_clients_tenant_status ON clients (tenant_id, status);

CREATE TABLE IF NOT EXISTS client_contacts (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL,
    client_id  TEXT NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
    name       TEXT NOT NULL DEFAULT '',
    email      TEXT NOT NULL DEFAULT '',
    phone      TEXT NOT NULL DEFAULT '',
    role       TEXT NOT NULL DEFAULT '',
    user_id    TEXT,
    created_at DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_client_contacts_client ON client_contacts (tenant_id, client_id);

CREATE TABLE IF NOT EXISTS client_contracts (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    client_id        TEXT NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
    agreement_number TEXT NOT NULL,
    name             TEXT NOT NULL DEFAULT '',
    valid_from       DATETIME NOT NULL,
    valid_to         DATETIME,
    rate_card_id     TEXT,
    status           TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','expired','cancelled')),
    notes            TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, agreement_number)
);

CREATE INDEX IF NOT EXISTS idx_client_contracts_client_validity
    ON client_contracts (tenant_id, client_id, valid_from, valid_to);

ALTER TABLE bookings ADD COLUMN client_id TEXT;
ALTER TABLE invoices ADD COLUMN client_id TEXT;
ALTER TABLE freight_rate_cards ADD COLUMN client_id TEXT;
ALTER TABLE customer_users ADD COLUMN client_id TEXT;

CREATE INDEX IF NOT EXISTS idx_bookings_tenant_client ON bookings (tenant_id, client_id);
CREATE INDEX IF NOT EXISTS idx_invoices_tenant_client ON invoices (tenant_id, client_id);
CREATE INDEX IF NOT EXISTS idx_freight_rate_cards_tenant_client ON freight_rate_cards (tenant_id, client_id);

-- +goose Down
DROP INDEX IF EXISTS idx_freight_rate_cards_tenant_client;
DROP INDEX IF EXISTS idx_invoices_tenant_client;
DROP INDEX IF EXISTS idx_bookings_tenant_client;
ALTER TABLE customer_users DROP COLUMN client_id;
ALTER TABLE freight_rate_cards DROP COLUMN client_id;
ALTER TABLE invoices DROP COLUMN client_id;
ALTER TABLE bookings DROP COLUMN client_id;
DROP TABLE IF EXISTS client_contracts;
DROP TABLE IF EXISTS client_contacts;
DROP TABLE IF EXISTS clients;
