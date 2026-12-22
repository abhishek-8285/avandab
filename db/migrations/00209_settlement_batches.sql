-- +goose Up
-- 00209 - Settlement batches.
-- A batch groups payout instructions/lines for one provider submission.
-- Line amounts are signed INTEGER minor units (paise): credits positive,
-- debits (holds, reversals, fees) negative.

CREATE TABLE IF NOT EXISTS settlement_batches (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL,
    batch_number  TEXT NOT NULL,
    provider      TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','submitted','processing','paid','partially_paid','failed','cancelled')),
    currency      TEXT NOT NULL DEFAULT 'INR',
    total_minor   INTEGER NOT NULL DEFAULT 0,
    line_count    INTEGER NOT NULL DEFAULT 0 CHECK (line_count >= 0),
    created_by    TEXT NOT NULL DEFAULT '',
    submitted_at  DATETIME,
    settled_at    DATETIME,
    created_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, batch_number)
);

CREATE INDEX IF NOT EXISTS idx_settlement_batches_tenant_status
    ON settlement_batches (tenant_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS settlement_batch_lines (
    id                     TEXT PRIMARY KEY,
    tenant_id              TEXT NOT NULL,
    batch_id               TEXT NOT NULL REFERENCES settlement_batches(id) ON DELETE CASCADE,
    payout_instruction_id  TEXT REFERENCES payout_instructions(id) ON DELETE SET NULL,
    source_type            TEXT NOT NULL DEFAULT 'payout_instruction' CHECK (source_type IN ('payout_instruction','invoice','expense','adjustment','other')),
    source_ref             TEXT NOT NULL,
    description            TEXT NOT NULL DEFAULT '',
    amount_minor           INTEGER NOT NULL,
    currency               TEXT NOT NULL DEFAULT 'INR',
    created_at             DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (batch_id, source_ref)
);

CREATE INDEX IF NOT EXISTS idx_settlement_batch_lines_tenant_batch
    ON settlement_batch_lines (tenant_id, batch_id);

-- Which batch paid a payout instruction (NULL until it is batched).
ALTER TABLE payout_instructions ADD COLUMN settlement_batch_id TEXT;

-- A driver gets at most one payout instruction per batch; unbatched rows
-- stay outside the index.
CREATE UNIQUE INDEX IF NOT EXISTS idx_payout_instructions_batch_driver
    ON payout_instructions (settlement_batch_id, driver_id)
    WHERE settlement_batch_id IS NOT NULL;

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_settlement_batches_tenant_fk_insert
BEFORE INSERT ON settlement_batches
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for settlement_batches.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_settlement_batches_tenant_fk_update
BEFORE UPDATE OF tenant_id ON settlement_batches
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for settlement_batches.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_settlement_batch_lines_tenant_fk_insert
BEFORE INSERT ON settlement_batch_lines
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for settlement_batch_lines.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_settlement_batch_lines_tenant_fk_update
BEFORE UPDATE OF tenant_id ON settlement_batch_lines
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for settlement_batch_lines.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP INDEX IF EXISTS idx_payout_instructions_batch_driver;
ALTER TABLE payout_instructions DROP COLUMN settlement_batch_id;
DROP TABLE IF EXISTS settlement_batch_lines;
DROP TABLE IF EXISTS settlement_batches;
