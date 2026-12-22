-- +goose Up
-- PG port of 00209_settlement_batches.sql
-- Settlement batches + signed lines; payout_instructions gains a batch link.

CREATE TABLE IF NOT EXISTS settlement_batches (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
    batch_number  TEXT NOT NULL,
    provider      TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','submitted','processing','paid','partially_paid','failed','cancelled')),
    currency      TEXT NOT NULL DEFAULT 'INR',
    total_minor   INTEGER NOT NULL DEFAULT 0,
    line_count    INTEGER NOT NULL DEFAULT 0 CHECK (line_count >= 0),
    created_by    TEXT NOT NULL DEFAULT '',
    submitted_at  TIMESTAMPTZ,
    settled_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, batch_number)
);

CREATE INDEX IF NOT EXISTS idx_settlement_batches_tenant_status
    ON settlement_batches (tenant_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS settlement_batch_lines (
    id                     TEXT PRIMARY KEY,
    tenant_id              TEXT NOT NULL REFERENCES tenants(id),
    batch_id               TEXT NOT NULL REFERENCES settlement_batches(id) ON DELETE CASCADE,
    payout_instruction_id  TEXT REFERENCES payout_instructions(id) ON DELETE SET NULL,
    source_type            TEXT NOT NULL DEFAULT 'payout_instruction' CHECK (source_type IN ('payout_instruction','invoice','expense','adjustment','other')),
    source_ref             TEXT NOT NULL,
    description            TEXT NOT NULL DEFAULT '',
    amount_minor           INTEGER NOT NULL,
    currency               TEXT NOT NULL DEFAULT 'INR',
    created_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (batch_id, source_ref)
);

CREATE INDEX IF NOT EXISTS idx_settlement_batch_lines_tenant_batch
    ON settlement_batch_lines (tenant_id, batch_id);

ALTER TABLE payout_instructions
    ADD COLUMN settlement_batch_id TEXT REFERENCES settlement_batches(id) ON DELETE SET NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_payout_instructions_batch_driver
    ON payout_instructions (settlement_batch_id, driver_id)
    WHERE settlement_batch_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_payout_instructions_batch_driver;
ALTER TABLE payout_instructions DROP COLUMN settlement_batch_id;
DROP TABLE IF EXISTS settlement_batch_lines;
DROP TABLE IF EXISTS settlement_batches;
