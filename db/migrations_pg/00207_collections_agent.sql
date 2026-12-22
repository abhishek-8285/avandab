-- +goose Up
-- PG port of 00207_collections_agent.sql
-- Collections agent: dunning runs, per-invoice cases, messages, outcomes.

CREATE TABLE IF NOT EXISTS collection_runs (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL REFERENCES tenants(id),
    run_type       TEXT NOT NULL DEFAULT 'sweep' CHECK (run_type IN ('sweep','manual','retry')),
    status         TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running','completed','failed','cancelled')),
    started_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at    TIMESTAMPTZ,
    scanned_count  INTEGER NOT NULL DEFAULT 0 CHECK (scanned_count >= 0),
    opened_count   INTEGER NOT NULL DEFAULT 0 CHECK (opened_count >= 0),
    messaged_count INTEGER NOT NULL DEFAULT 0 CHECK (messaged_count >= 0),
    error_count    INTEGER NOT NULL DEFAULT 0 CHECK (error_count >= 0),
    stats_json     TEXT NOT NULL DEFAULT '{}',
    triggered_by   TEXT NOT NULL DEFAULT '',
    last_error     TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_collection_runs_tenant_status
    ON collection_runs (tenant_id, status, started_at DESC);

CREATE TABLE IF NOT EXISTS collection_cases (
    id                TEXT PRIMARY KEY,
    tenant_id         TEXT NOT NULL REFERENCES tenants(id),
    invoice_id        TEXT NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    customer_id       TEXT REFERENCES customers(id) ON DELETE SET NULL,
    run_id            TEXT REFERENCES collection_runs(id) ON DELETE SET NULL,
    status            TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','contacting','promised','escalated','resolved','closed','written_off')),
    priority          TEXT NOT NULL DEFAULT 'normal' CHECK (priority IN ('low','normal','high','urgent')),
    outstanding_minor INTEGER NOT NULL DEFAULT 0 CHECK (outstanding_minor >= 0),
    promised_minor    INTEGER CHECK (promised_minor IS NULL OR promised_minor >= 0),
    promise_due_at    TIMESTAMPTZ,
    assigned_to       TEXT NOT NULL DEFAULT '',
    next_action_at    TIMESTAMPTZ,
    opened_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    closed_at         TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_collection_cases_active_invoice
    ON collection_cases (invoice_id)
    WHERE status IN ('open','contacting','promised','escalated');
CREATE INDEX IF NOT EXISTS idx_collection_cases_tenant_status
    ON collection_cases (tenant_id, status, next_action_at);
CREATE INDEX IF NOT EXISTS idx_collection_cases_tenant_customer
    ON collection_cases (tenant_id, customer_id);

CREATE TABLE IF NOT EXISTS collection_messages (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    case_id             TEXT NOT NULL REFERENCES collection_cases(id) ON DELETE CASCADE,
    direction           TEXT NOT NULL CHECK (direction IN ('outbound','inbound')),
    channel             TEXT NOT NULL CHECK (channel IN ('email','sms','whatsapp','call','in_app')),
    provider            TEXT NOT NULL DEFAULT '',
    provider_message_id TEXT,
    status              TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','sent','delivered','failed','received')),
    subject             TEXT NOT NULL DEFAULT '',
    body                TEXT NOT NULL DEFAULT '',
    sent_at             TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_collection_messages_provider_dedupe
    ON collection_messages (provider, provider_message_id)
    WHERE provider_message_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_collection_messages_case_time
    ON collection_messages (case_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_collection_messages_tenant_status
    ON collection_messages (tenant_id, status);

CREATE TABLE IF NOT EXISTS collection_outcomes (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    case_id      TEXT NOT NULL REFERENCES collection_cases(id) ON DELETE CASCADE,
    outcome      TEXT NOT NULL CHECK (outcome IN ('paid','partial_payment','promise_to_pay','disputed','unreachable','escalated','written_off','closed')),
    amount_minor INTEGER NOT NULL DEFAULT 0 CHECK (amount_minor >= 0),
    notes        TEXT NOT NULL DEFAULT '',
    recorded_by  TEXT NOT NULL DEFAULT '',
    recorded_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_collection_outcomes_terminal_case
    ON collection_outcomes (case_id)
    WHERE outcome IN ('paid','written_off','closed');
CREATE INDEX IF NOT EXISTS idx_collection_outcomes_tenant_outcome
    ON collection_outcomes (tenant_id, outcome, recorded_at DESC);

-- +goose Down
DROP TABLE IF EXISTS collection_outcomes;
DROP TABLE IF EXISTS collection_messages;
DROP TABLE IF EXISTS collection_cases;
DROP TABLE IF EXISTS collection_runs;
