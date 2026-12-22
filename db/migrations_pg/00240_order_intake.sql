-- PG port of 00240_order_intake.sql
-- +goose Up
-- 00240: multi-source order intake staging inbox (API JSON, CSV, email
-- webhook). The row keeps raw payload, mapping, normalized envelope, typed
-- errors and the converted booking id; bookings are created by the booking
-- service, never by a raw insert here.
CREATE TABLE IF NOT EXISTS order_intake_staging (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants(id),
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
    received_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    validated_at       TIMESTAMPTZ,
    converted_at       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intake_idempotency
    ON order_intake_staging (tenant_id, idempotency_key);

CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intake_external_ref
    ON order_intake_staging (tenant_id, channel, external_reference)
    WHERE external_reference <> '' AND status <> 'rejected';

CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intake_content
    ON order_intake_staging (tenant_id, content_hash)
    WHERE status IN ('received', 'validated', 'converted');

CREATE INDEX IF NOT EXISTS idx_order_intake_inbox
    ON order_intake_staging (tenant_id, status, created_at DESC);

INSERT INTO permissions (name, description) VALUES
    ('order_intake:read', 'View the order intake inbox'),
    ('order_intake:create', 'Ingest API, CSV and email orders'),
    ('order_intake:convert', 'Convert a validated intake order into a booking'),
    ('order_intake:reject', 'Reject a staged intake order')
ON CONFLICT (name) DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT r.role_id, p.id
FROM (SELECT 1 AS role_id UNION ALL SELECT 6) r
JOIN permissions p ON p.name LIKE 'order_intake:%'
ON CONFLICT DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT 2, p.id FROM permissions p
WHERE p.name IN ('order_intake:read', 'order_intake:create', 'order_intake:convert')
ON CONFLICT DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id)
SELECT 4, p.id FROM permissions p WHERE p.name = 'order_intake:read'
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM role_permissions
WHERE permission_id IN (SELECT id FROM permissions WHERE name LIKE 'order_intake:%');
DELETE FROM permissions WHERE name LIKE 'order_intake:%';
DROP INDEX IF EXISTS idx_order_intake_inbox;
DROP INDEX IF EXISTS uq_order_intake_content;
DROP INDEX IF EXISTS uq_order_intake_external_ref;
DROP INDEX IF EXISTS uq_order_intake_idempotency;
DROP TABLE IF EXISTS order_intake_staging;
