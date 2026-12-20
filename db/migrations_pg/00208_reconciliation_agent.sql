-- +goose Up
-- PG port of 00208_reconciliation_agent.sql
-- Reconciliation items (source-ref unique) and match proposals.

CREATE TABLE IF NOT EXISTS reconciliation_items (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
    source        TEXT NOT NULL CHECK (source IN ('bank_statement','razorpay','tally','sap','manual','other')),
    source_ref    TEXT NOT NULL,
    direction     TEXT NOT NULL DEFAULT 'in' CHECK (direction IN ('in','out')),
    amount_minor  INTEGER NOT NULL CHECK (amount_minor >= 0),
    currency      TEXT NOT NULL DEFAULT 'INR',
    occurred_at   TIMESTAMPTZ NOT NULL,
    status        TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','proposed','matched','ignored','resolved')),
    raw_json      TEXT NOT NULL DEFAULT '{}',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_reconciliation_items_source_ref
    ON reconciliation_items (tenant_id, source, source_ref);
CREATE INDEX IF NOT EXISTS idx_reconciliation_items_tenant_status
    ON reconciliation_items (tenant_id, status, occurred_at DESC);

CREATE TABLE IF NOT EXISTS reconciliation_proposals (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
    item_id       TEXT NOT NULL REFERENCES reconciliation_items(id) ON DELETE CASCADE,
    confidence    REAL NOT NULL DEFAULT 0 CHECK (confidence BETWEEN 0 AND 1),
    match_type    TEXT NOT NULL CHECK (match_type IN ('exact','fuzzy','rule','manual')),
    status        TEXT NOT NULL DEFAULT 'proposed' CHECK (status IN ('proposed','accepted','rejected','superseded')),
    target_table  TEXT NOT NULL DEFAULT '',
    target_id     TEXT NOT NULL DEFAULT '',
    score_details TEXT NOT NULL DEFAULT '{}',
    decided_by    TEXT NOT NULL DEFAULT '',
    decided_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_reconciliation_proposals_accepted_item
    ON reconciliation_proposals (item_id)
    WHERE status = 'accepted';
CREATE INDEX IF NOT EXISTS idx_reconciliation_proposals_tenant_status
    ON reconciliation_proposals (tenant_id, status, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS reconciliation_proposals;
DROP TABLE IF EXISTS reconciliation_items;
