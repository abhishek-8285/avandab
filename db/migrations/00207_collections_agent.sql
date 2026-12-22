-- +goose Up
-- 00207 - Collections agent.
-- Dunning runs over overdue invoices, per-invoice cases, outbound/inbound
-- messages (provider dedupe) and one terminal outcome per case.
-- Money is INTEGER minor units (paise), matching money_ledger.amount_minor.

CREATE TABLE IF NOT EXISTS collection_runs (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    run_type       TEXT NOT NULL DEFAULT 'sweep' CHECK (run_type IN ('sweep','manual','retry')),
    status         TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running','completed','failed','cancelled')),
    started_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    finished_at    DATETIME,
    scanned_count  INTEGER NOT NULL DEFAULT 0 CHECK (scanned_count >= 0),
    opened_count   INTEGER NOT NULL DEFAULT 0 CHECK (opened_count >= 0),
    messaged_count INTEGER NOT NULL DEFAULT 0 CHECK (messaged_count >= 0),
    error_count    INTEGER NOT NULL DEFAULT 0 CHECK (error_count >= 0),
    stats_json     TEXT NOT NULL DEFAULT '{}',
    triggered_by   TEXT NOT NULL DEFAULT '',
    last_error     TEXT,
    created_at     DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_collection_runs_tenant_status
    ON collection_runs (tenant_id, status, started_at DESC);

CREATE TABLE IF NOT EXISTS collection_cases (
    id                TEXT PRIMARY KEY,
    tenant_id         TEXT NOT NULL,
    invoice_id        TEXT NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    customer_id       TEXT REFERENCES customers(id) ON DELETE SET NULL,
    run_id            TEXT REFERENCES collection_runs(id) ON DELETE SET NULL,
    status            TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','contacting','promised','escalated','resolved','closed','written_off')),
    priority          TEXT NOT NULL DEFAULT 'normal' CHECK (priority IN ('low','normal','high','urgent')),
    outstanding_minor INTEGER NOT NULL DEFAULT 0 CHECK (outstanding_minor >= 0),
    promised_minor    INTEGER CHECK (promised_minor IS NULL OR promised_minor >= 0),
    promise_due_at    DATETIME,
    assigned_to       TEXT NOT NULL DEFAULT '',
    next_action_at    DATETIME,
    opened_at         DATETIME NOT NULL DEFAULT (datetime('now')),
    closed_at         DATETIME,
    created_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at        DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- One active case per invoice; terminal statuses free the invoice again.
CREATE UNIQUE INDEX IF NOT EXISTS idx_collection_cases_active_invoice
    ON collection_cases (invoice_id)
    WHERE status IN ('open','contacting','promised','escalated');
CREATE INDEX IF NOT EXISTS idx_collection_cases_tenant_status
    ON collection_cases (tenant_id, status, next_action_at);
CREATE INDEX IF NOT EXISTS idx_collection_cases_tenant_customer
    ON collection_cases (tenant_id, customer_id);

CREATE TABLE IF NOT EXISTS collection_messages (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL,
    case_id             TEXT NOT NULL REFERENCES collection_cases(id) ON DELETE CASCADE,
    direction           TEXT NOT NULL CHECK (direction IN ('outbound','inbound')),
    channel             TEXT NOT NULL CHECK (channel IN ('email','sms','whatsapp','call','in_app')),
    provider            TEXT NOT NULL DEFAULT '',
    provider_message_id TEXT,
    status              TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','sent','delivered','failed','received')),
    subject             TEXT NOT NULL DEFAULT '',
    body                TEXT NOT NULL DEFAULT '',
    sent_at             DATETIME,
    created_at          DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- Webhook retries replay the same provider message id; store it once.
CREATE UNIQUE INDEX IF NOT EXISTS idx_collection_messages_provider_dedupe
    ON collection_messages (provider, provider_message_id)
    WHERE provider_message_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_collection_messages_case_time
    ON collection_messages (case_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_collection_messages_tenant_status
    ON collection_messages (tenant_id, status);

CREATE TABLE IF NOT EXISTS collection_outcomes (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    case_id      TEXT NOT NULL REFERENCES collection_cases(id) ON DELETE CASCADE,
    outcome      TEXT NOT NULL CHECK (outcome IN ('paid','partial_payment','promise_to_pay','disputed','unreachable','escalated','written_off','closed')),
    amount_minor INTEGER NOT NULL DEFAULT 0 CHECK (amount_minor >= 0),
    notes        TEXT NOT NULL DEFAULT '',
    recorded_by  TEXT NOT NULL DEFAULT '',
    recorded_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    created_at   DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- paid / written_off / closed end the case: at most one of them per case.
CREATE UNIQUE INDEX IF NOT EXISTS idx_collection_outcomes_terminal_case
    ON collection_outcomes (case_id)
    WHERE outcome IN ('paid','written_off','closed');
CREATE INDEX IF NOT EXISTS idx_collection_outcomes_tenant_outcome
    ON collection_outcomes (tenant_id, outcome, recorded_at DESC);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_runs_tenant_fk_insert
BEFORE INSERT ON collection_runs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_runs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_runs_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_runs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_runs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_cases_tenant_fk_insert
BEFORE INSERT ON collection_cases
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_cases.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_cases_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_cases
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_cases.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_messages_tenant_fk_insert
BEFORE INSERT ON collection_messages
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_messages.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_messages_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_messages
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_messages.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_outcomes_tenant_fk_insert
BEFORE INSERT ON collection_outcomes
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_outcomes.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_collection_outcomes_tenant_fk_update
BEFORE UPDATE OF tenant_id ON collection_outcomes
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for collection_outcomes.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS collection_outcomes;
DROP TABLE IF EXISTS collection_messages;
DROP TABLE IF EXISTS collection_cases;
DROP TABLE IF EXISTS collection_runs;
