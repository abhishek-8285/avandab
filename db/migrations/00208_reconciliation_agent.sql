-- +goose Up
-- 00208 - Reconciliation agent.
-- Ingested statement/ledger items keyed by source reference, and match
-- proposals with confidence; at most one accepted proposal per item.
-- Money is INTEGER minor units (paise), matching money_ledger.amount_minor.

CREATE TABLE IF NOT EXISTS reconciliation_items (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL,
    source        TEXT NOT NULL CHECK (source IN ('bank_statement','razorpay','tally','sap','manual','other')),
    source_ref    TEXT NOT NULL,
    direction     TEXT NOT NULL DEFAULT 'in' CHECK (direction IN ('in','out')),
    amount_minor  INTEGER NOT NULL CHECK (amount_minor >= 0),
    currency      TEXT NOT NULL DEFAULT 'INR',
    occurred_at   DATETIME NOT NULL,
    status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','proposed','matched','ignored','resolved')),
    raw_json      TEXT NOT NULL DEFAULT '{}',
    created_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at    DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- Re-ingesting the same statement line must update, not duplicate.
CREATE UNIQUE INDEX IF NOT EXISTS idx_reconciliation_items_source_ref
    ON reconciliation_items (tenant_id, source, source_ref);
CREATE INDEX IF NOT EXISTS idx_reconciliation_items_tenant_status
    ON reconciliation_items (tenant_id, status, occurred_at DESC);

CREATE TABLE IF NOT EXISTS reconciliation_proposals (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL,
    item_id       TEXT NOT NULL REFERENCES reconciliation_items(id) ON DELETE CASCADE,
    confidence    REAL NOT NULL DEFAULT 0 CHECK (confidence BETWEEN 0 AND 1),
    match_type    TEXT NOT NULL CHECK (match_type IN ('exact','fuzzy','rule','manual')),
    status        TEXT NOT NULL DEFAULT 'proposed' CHECK (status IN ('proposed','accepted','rejected','superseded')),
    target_table  TEXT NOT NULL DEFAULT '',
    target_id     TEXT NOT NULL DEFAULT '',
    score_details TEXT NOT NULL DEFAULT '{}',
    decided_by    TEXT NOT NULL DEFAULT '',
    decided_at    DATETIME,
    created_at    DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- An item is reconciled by exactly one accepted proposal; rejected and
-- superseded proposals stay for the audit trail.
CREATE UNIQUE INDEX IF NOT EXISTS idx_reconciliation_proposals_accepted_item
    ON reconciliation_proposals (item_id)
    WHERE status = 'accepted';
CREATE INDEX IF NOT EXISTS idx_reconciliation_proposals_tenant_status
    ON reconciliation_proposals (tenant_id, status, created_at DESC);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_reconciliation_items_tenant_fk_insert
BEFORE INSERT ON reconciliation_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for reconciliation_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_reconciliation_items_tenant_fk_update
BEFORE UPDATE OF tenant_id ON reconciliation_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for reconciliation_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_reconciliation_proposals_tenant_fk_insert
BEFORE INSERT ON reconciliation_proposals
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for reconciliation_proposals.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_reconciliation_proposals_tenant_fk_update
BEFORE UPDATE OF tenant_id ON reconciliation_proposals
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for reconciliation_proposals.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS reconciliation_proposals;
DROP TABLE IF EXISTS reconciliation_items;
