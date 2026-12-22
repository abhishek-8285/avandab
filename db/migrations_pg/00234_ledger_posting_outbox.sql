-- PG port of 00234_ledger_posting_outbox.sql
-- +goose Up
-- Durable ledger posting outbox: failed double-entry postings are retried by a
-- worker instead of being lost. Posting is idempotent per source (00228).
CREATE TABLE IF NOT EXISTS ledger_posting_outbox (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    source_table    TEXT NOT NULL,
    source_id       TEXT NOT NULL,
    payload         TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'processing', 'done', 'failed')),
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    claimed_at      TIMESTAMPTZ,
    last_error      TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- One live posting per source document; done/failed release it for a retry.
CREATE UNIQUE INDEX IF NOT EXISTS uq_ledger_posting_outbox_live
    ON ledger_posting_outbox (tenant_id, source_table, source_id)
    WHERE status IN ('pending', 'processing');

-- Queue scan: due pending rows ordered by next_attempt_at.
CREATE INDEX IF NOT EXISTS idx_ledger_posting_outbox_due
    ON ledger_posting_outbox (status, next_attempt_at);

-- Stale-claim reap: processing rows whose worker died mid-post.
CREATE INDEX IF NOT EXISTS idx_ledger_posting_outbox_claim
    ON ledger_posting_outbox (status, claimed_at);

-- +goose Down
DROP TABLE IF EXISTS ledger_posting_outbox;
