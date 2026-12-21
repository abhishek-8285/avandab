-- +goose Up
-- 00240: multi-source order intake staging inbox. API JSON, CSV upload and an
-- inbound email webhook all standardize into one canonical order envelope; the
-- row keeps the raw payload, the mapping template, the normalized order, typed
-- validation errors and the booking it converted into. Bookings are still
-- created by the booking service, never by a raw insert here.
CREATE TABLE IF NOT EXISTS order_intake_staging (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL,
    channel            TEXT NOT NULL CHECK (channel IN ('api', 'csv', 'email')),
    external_reference TEXT NOT NULL DEFAULT '',
    idempotency_key    TEXT NOT NULL,
    content_hash       TEXT NOT NULL,
    raw_payload        TEXT NOT NULL DEFAULT '{}',
    mapping_json       TEXT NOT NULL DEFAULT '{}',
    normalized_json    TEXT NOT NULL DEFAULT '{}',
    status             TEXT NOT NULL DEFAULT 'received'
                       CHECK (status IN ('received', 'validated', 'rejected', 'converted')),
    errors_json        TEXT NOT NULL DEFAULT '[]',
    booking_id         TEXT NOT NULL DEFAULT '',
    reject_reason      TEXT NOT NULL DEFAULT '',
    source_meta        TEXT NOT NULL DEFAULT '{}',
    created_by         TEXT NOT NULL DEFAULT '',
    received_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    validated_at       DATETIME,
    converted_at       DATETIME,
    created_at         DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at         DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- A replayed webhook/upload resolves to the first row instead of a copy.
CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intake_idempotency
    ON order_intake_staging (tenant_id, idempotency_key);

-- Source-document dedupe; rejected rows are excluded so a corrected retry
-- with the same external reference is allowed.
CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intake_external_ref
    ON order_intake_staging (tenant_id, channel, external_reference)
    WHERE external_reference <> '' AND status <> 'rejected';

-- Content dedupe for reference-less sources (forwarded mail, re-uploads).
CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intake_content
    ON order_intake_staging (tenant_id, content_hash)
    WHERE status IN ('received', 'validated', 'converted');

CREATE INDEX IF NOT EXISTS idx_order_intake_inbox
    ON order_intake_staging (tenant_id, status, created_at DESC);

-- Tenant FK enforcement per the 00103 convention (SQLite cannot add a real FK
-- to an existing table; triggers are the house rule).
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_order_intake_tenant_fk_insert
BEFORE INSERT ON order_intake_staging
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'order_intake_staging.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_order_intake_tenant_fk_update
BEFORE UPDATE OF tenant_id ON order_intake_staging
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'order_intake_staging.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- RBAC: the intake inbox has its own resource. Admin (1) and org_admin (6)
-- get the full set, dispatcher (2) can read/ingest/convert (it already creates
-- bookings), viewer (4) reads.
INSERT OR IGNORE INTO permissions (name, description) VALUES
    ('order_intake:read', 'View the order intake inbox'),
    ('order_intake:create', 'Ingest API, CSV and email orders'),
    ('order_intake:convert', 'Convert a validated intake order into a booking'),
    ('order_intake:reject', 'Reject a staged intake order');

INSERT OR IGNORE INTO role_permissions (role_id, permission_id)
SELECT r.role_id, p.id
FROM (SELECT 1 AS role_id UNION ALL SELECT 6) r
JOIN permissions p ON p.name LIKE 'order_intake:%';

INSERT OR IGNORE INTO role_permissions (role_id, permission_id)
SELECT 2, p.id FROM permissions p
WHERE p.name IN ('order_intake:read', 'order_intake:create', 'order_intake:convert');

INSERT OR IGNORE INTO role_permissions (role_id, permission_id)
SELECT 4, p.id FROM permissions p WHERE p.name = 'order_intake:read';

-- +goose Down
DELETE FROM role_permissions
WHERE permission_id IN (SELECT id FROM permissions WHERE name LIKE 'order_intake:%');
DELETE FROM permissions WHERE name LIKE 'order_intake:%';
DROP TRIGGER IF EXISTS trg_order_intake_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_order_intake_tenant_fk_insert;
DROP INDEX IF EXISTS idx_order_intake_inbox;
DROP INDEX IF EXISTS uq_order_intake_content;
DROP INDEX IF EXISTS uq_order_intake_external_ref;
DROP INDEX IF EXISTS uq_order_intake_idempotency;
DROP TABLE IF EXISTS order_intake_staging;
