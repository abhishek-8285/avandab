-- +goose Up
-- 00234: durable ledger posting outbox. A business write commits first; if the
-- double-entry voucher then fails (transient DB/lock error, closed period), the
-- posting is retried by a worker instead of being lost to a warn log.
-- journal_vouchers is idempotent per source document (00228), so replay is safe.
CREATE TABLE IF NOT EXISTS ledger_posting_outbox (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    source_table    TEXT NOT NULL,
    source_id       TEXT NOT NULL,
    payload         TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'processing', 'done', 'failed')),
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at DATETIME NOT NULL DEFAULT (datetime('now')),
    claimed_at      DATETIME,
    last_error      TEXT,
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at      DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- One live posting per source document. done/failed rows release the source so
-- a later enqueue can retry it after a manual repair.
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
