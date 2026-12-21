-- +goose Up
-- +goose NO TRANSACTION
-- 00229: comm_outbox.channel gains 'sms' so coaching invitations (and any
-- other SMS producer) go through the same durable outbox as email/WhatsApp.
-- SQLite cannot alter a CHECK: rebuild the table (00192 pattern) preserving
-- every row, column (provider from 00120) and both indexes.
-- comm_outbox has no inbound foreign keys and no tenant triggers, so the
-- rebuild only has to preserve its own rows.
PRAGMA foreign_keys=OFF;

CREATE TABLE comm_outbox_rebuild_00229 (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    channel         TEXT NOT NULL CHECK (channel IN ('email', 'whatsapp', 'sms')),
    recipient       TEXT NOT NULL,
    template        TEXT NOT NULL,
    payload_json    TEXT NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sending', 'sent', 'failed', 'dead')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at DATETIME NOT NULL DEFAULT (datetime('now')),
    last_error      TEXT,
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    sent_at         DATETIME,
    provider        TEXT
);

INSERT INTO comm_outbox_rebuild_00229 (id, tenant_id, channel, recipient, template, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at, provider)
SELECT id, tenant_id, channel, recipient, template, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at, provider FROM comm_outbox;
DROP TABLE comm_outbox;
ALTER TABLE comm_outbox_rebuild_00229 RENAME TO comm_outbox;

CREATE INDEX idx_comm_outbox_poll ON comm_outbox(status, next_attempt_at);
CREATE INDEX idx_comm_outbox_tenant ON comm_outbox(tenant_id, created_at);

PRAGMA foreign_keys=OFF;

-- +goose Down
-- +goose NO TRANSACTION
-- Restore the email/whatsapp-only CHECK. Fails while SMS rows exist, which is
-- the correct signal: drain or migrate them first, never drop them silently.
PRAGMA foreign_keys=OFF;

CREATE TABLE comm_outbox_down_00229 (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    channel         TEXT NOT NULL CHECK (channel IN ('email', 'whatsapp')),
    recipient       TEXT NOT NULL,
    template        TEXT NOT NULL,
    payload_json    TEXT NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sending', 'sent', 'failed', 'dead')),
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at DATETIME NOT NULL DEFAULT (datetime('now')),
    last_error      TEXT,
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    sent_at         DATETIME,
    provider        TEXT
);

INSERT INTO comm_outbox_down_00229 (id, tenant_id, channel, recipient, template, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at, provider)
SELECT id, tenant_id, channel, recipient, template, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at, provider FROM comm_outbox;
DROP TABLE comm_outbox;
ALTER TABLE comm_outbox_down_00229 RENAME TO comm_outbox;

CREATE INDEX idx_comm_outbox_poll ON comm_outbox(status, next_attempt_at);
CREATE INDEX idx_comm_outbox_tenant ON comm_outbox(tenant_id, created_at);

PRAGMA foreign_keys=OFF;
