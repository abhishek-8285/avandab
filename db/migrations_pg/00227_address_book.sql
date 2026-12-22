-- PG port of 00227_address_book.sql
-- +goose Up
-- Address book - reusable pickup/drop/contact locations per party, tags for
-- filtering, and a usage ledger. One default entry per customer and facility.

CREATE TABLE IF NOT EXISTS address_book_entries (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL REFERENCES tenants(id),
    party_type     TEXT NOT NULL CHECK (party_type IN ('customer', 'facility', 'driver', 'vendor', 'other')),
    customer_id    TEXT REFERENCES customers(id) ON DELETE CASCADE,
    facility_id    TEXT REFERENCES facilities(id) ON DELETE CASCADE,
    label          TEXT NOT NULL DEFAULT '',
    contact_name   TEXT NOT NULL DEFAULT '',
    contact_phone  TEXT NOT NULL DEFAULT '',
    contact_email  TEXT NOT NULL DEFAULT '',
    address_line1  TEXT NOT NULL DEFAULT '',
    address_line2  TEXT NOT NULL DEFAULT '',
    city           TEXT NOT NULL DEFAULT '',
    state          TEXT NOT NULL DEFAULT '',
    pincode        TEXT NOT NULL DEFAULT '',
    country        TEXT NOT NULL DEFAULT 'IN',
    latitude       DOUBLE PRECISION,
    longitude      DOUBLE PRECISION,
    is_default     INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0, 1)),
    is_active      INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    usage_count    INTEGER NOT NULL DEFAULT 0 CHECK (usage_count >= 0),
    last_used_at   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (party_type != 'customer' OR customer_id IS NOT NULL),
    CHECK (party_type != 'facility' OR facility_id IS NOT NULL)
);

CREATE INDEX IF NOT EXISTS idx_address_book_tenant_party
    ON address_book_entries (tenant_id, party_type, is_active);
CREATE INDEX IF NOT EXISTS idx_address_book_customer
    ON address_book_entries (customer_id);
CREATE INDEX IF NOT EXISTS idx_address_book_facility
    ON address_book_entries (facility_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_address_book_default_customer
    ON address_book_entries (tenant_id, customer_id)
    WHERE is_default = 1 AND customer_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_address_book_default_facility
    ON address_book_entries (tenant_id, facility_id)
    WHERE is_default = 1 AND facility_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS address_book_tags (
    entry_id   TEXT NOT NULL REFERENCES address_book_entries(id) ON DELETE CASCADE,
    tag        TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (entry_id, tag)
);

CREATE INDEX IF NOT EXISTS idx_address_book_tags_tag
    ON address_book_tags (tag);

CREATE TABLE IF NOT EXISTS address_book_usage_events (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    entry_id     TEXT NOT NULL REFERENCES address_book_entries(id) ON DELETE CASCADE,
    context_type TEXT NOT NULL DEFAULT '',
    context_id   TEXT,
    role         TEXT NOT NULL DEFAULT '',
    user_id      TEXT REFERENCES users(id) ON DELETE SET NULL,
    used_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_address_book_usage_entry
    ON address_book_usage_events (entry_id, used_at DESC);
CREATE INDEX IF NOT EXISTS idx_address_book_usage_context
    ON address_book_usage_events (context_type, context_id);

-- +goose Down
DROP TABLE IF EXISTS address_book_usage_events;
DROP TABLE IF EXISTS address_book_tags;
DROP TABLE IF EXISTS address_book_entries;
