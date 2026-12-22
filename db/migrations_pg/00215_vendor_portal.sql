-- PG port of 00215_vendor_portal.sql
-- +goose Up
-- Vendor master with soft-delete/blacklist status, portal users bound to the
-- existing users table, verified documents with expiry, and vendor identity
-- on RFQ / load-board bids.

CREATE TABLE IF NOT EXISTS vendors (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants(id),
    vendor_code        TEXT NOT NULL,
    name               TEXT NOT NULL,
    vendor_type        TEXT NOT NULL DEFAULT 'CARRIER'
                       CHECK (vendor_type IN ('CARRIER','BROKER','SUPPLIER','WORKSHOP','OTHER')),
    status             TEXT NOT NULL DEFAULT 'ACTIVE'
                       CHECK (status IN ('ACTIVE','INACTIVE','SUSPENDED','BLACKLISTED','DELETED')),
    blacklist_reason   TEXT NOT NULL DEFAULT '',
    blacklisted_at     TIMESTAMPTZ,
    contact_person     TEXT NOT NULL DEFAULT '',
    contact_email      TEXT NOT NULL DEFAULT '',
    contact_phone      TEXT NOT NULL DEFAULT '',
    gstin              TEXT NOT NULL DEFAULT '',
    pan                TEXT NOT NULL DEFAULT '',
    address            TEXT NOT NULL DEFAULT '',
    city               TEXT NOT NULL DEFAULT '',
    state              TEXT NOT NULL DEFAULT '',
    pincode            TEXT NOT NULL DEFAULT '',
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, vendor_code)
);

CREATE INDEX IF NOT EXISTS idx_vendors_tenant_status
    ON vendors(tenant_id, status, vendor_type);
CREATE INDEX IF NOT EXISTS idx_vendors_tenant_gstin
    ON vendors(tenant_id, gstin) WHERE gstin != '';

CREATE TABLE IF NOT EXISTS vendor_users (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    vendor_id    TEXT NOT NULL REFERENCES vendors(id) ON DELETE CASCADE,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    portal_role  TEXT NOT NULL DEFAULT 'VIEWER'
                 CHECK (portal_role IN ('OWNER','ADMIN','DISPATCHER','VIEWER','DRIVER')),
    status       TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE','INACTIVE')),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (vendor_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_vendor_users_tenant_user
    ON vendor_users(tenant_id, user_id);
CREATE INDEX IF NOT EXISTS idx_vendor_users_vendor_role
    ON vendor_users(vendor_id, portal_role);

CREATE TABLE IF NOT EXISTS vendor_documents (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    vendor_id           TEXT NOT NULL REFERENCES vendors(id) ON DELETE CASCADE,
    document_type       TEXT NOT NULL
                        CHECK (document_type IN ('GST_CERTIFICATE','PAN_CARD','TRANSPORT_LICENSE','INSURANCE','AGREEMENT','BANK_PROOF','OTHER')),
    document_number     TEXT NOT NULL DEFAULT '',
    file_url            TEXT NOT NULL DEFAULT '',
    issued_at           DATE,
    expires_at          DATE,
    verification_status TEXT NOT NULL DEFAULT 'PENDING'
                        CHECK (verification_status IN ('PENDING','VERIFIED','REJECTED','EXPIRED')),
    verified_by         TEXT REFERENCES users(id) ON DELETE SET NULL,
    verified_at         TIMESTAMPTZ,
    rejection_reason    TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_vendor_documents_vendor_type
    ON vendor_documents(vendor_id, document_type);
CREATE INDEX IF NOT EXISTS idx_vendor_documents_tenant_expiry
    ON vendor_documents(tenant_id, expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_vendor_documents_tenant_verification
    ON vendor_documents(tenant_id, verification_status);

ALTER TABLE rfq_bids ADD COLUMN vendor_id TEXT;
ALTER TABLE rfq_bids ADD COLUMN vendor_user_id TEXT;
ALTER TABLE load_board_bids ADD COLUMN vendor_id TEXT;
ALTER TABLE load_board_bids ADD COLUMN vendor_user_id TEXT;

CREATE INDEX IF NOT EXISTS idx_rfq_bids_vendor
    ON rfq_bids(tenant_id, vendor_id) WHERE vendor_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_load_board_bids_vendor
    ON load_board_bids(tenant_id, vendor_id) WHERE vendor_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_load_board_bids_vendor;
DROP INDEX IF EXISTS idx_rfq_bids_vendor;
ALTER TABLE load_board_bids DROP COLUMN vendor_user_id;
ALTER TABLE load_board_bids DROP COLUMN vendor_id;
ALTER TABLE rfq_bids DROP COLUMN vendor_user_id;
ALTER TABLE rfq_bids DROP COLUMN vendor_id;

DROP INDEX IF EXISTS idx_vendor_documents_tenant_verification;
DROP INDEX IF EXISTS idx_vendor_documents_tenant_expiry;
DROP INDEX IF EXISTS idx_vendor_documents_vendor_type;
DROP INDEX IF EXISTS idx_vendor_users_vendor_role;
DROP INDEX IF EXISTS idx_vendor_users_tenant_user;
DROP INDEX IF EXISTS idx_vendors_tenant_gstin;
DROP INDEX IF EXISTS idx_vendors_tenant_status;

DROP TABLE IF EXISTS vendor_documents;
DROP TABLE IF EXISTS vendor_users;
DROP TABLE IF EXISTS vendors;
