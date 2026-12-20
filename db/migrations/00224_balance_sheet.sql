-- +goose Up
-- 00224: Real-time balance sheet - chart of accounts, periods, vouchers and
-- period balances, plus voucher/account links on money_ledger. The ledger stays
-- append-only; voucher_id/account_id are app-enforced FKs on SQLite (PG has
-- real REFERENCES) because ALTER TABLE ADD COLUMN cannot add FKs here.

CREATE TABLE IF NOT EXISTS account_heads (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    code           TEXT NOT NULL,
    name           TEXT NOT NULL,
    account_type   TEXT NOT NULL CHECK (account_type IN ('asset', 'liability', 'equity', 'income', 'expense')),
    normal_balance TEXT NOT NULL CHECK (normal_balance IN ('debit', 'credit')),
    parent_id      TEXT REFERENCES account_heads(id) ON DELETE SET NULL,
    is_postable    INTEGER NOT NULL DEFAULT 1 CHECK (is_postable IN (0, 1)),
    is_system      INTEGER NOT NULL DEFAULT 0 CHECK (is_system IN (0, 1)),
    is_active      INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, code)
);

CREATE INDEX IF NOT EXISTS idx_account_heads_parent
    ON account_heads (parent_id);
CREATE INDEX IF NOT EXISTS idx_account_heads_tenant_type
    ON account_heads (tenant_id, account_type, is_active);

CREATE TABLE IF NOT EXISTS accounting_periods (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL,
    period_key TEXT NOT NULL,
    start_date DATE NOT NULL,
    end_date   DATE NOT NULL,
    status     TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
    closed_at  DATETIME,
    closed_by  TEXT,
    created_at DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, period_key),
    CHECK (end_date >= start_date)
);

CREATE INDEX IF NOT EXISTS idx_accounting_periods_tenant_status
    ON accounting_periods (tenant_id, status, start_date DESC);

CREATE TABLE IF NOT EXISTS journal_vouchers (
    id                      TEXT PRIMARY KEY,
    tenant_id               TEXT NOT NULL,
    voucher_no              TEXT NOT NULL,
    voucher_type            TEXT NOT NULL DEFAULT 'journal'
                            CHECK (voucher_type IN ('journal', 'receipt', 'payment', 'contra', 'sales', 'purchase', 'reversal')),
    source_table            TEXT,
    source_id               TEXT,
    entry_date              DATE NOT NULL,
    period_id               TEXT REFERENCES accounting_periods(id) ON DELETE SET NULL,
    status                  TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'posted', 'reversed', 'void')),
    reversal_of_voucher_id  TEXT REFERENCES journal_vouchers(id) ON DELETE SET NULL,
    posted_at               DATETIME,
    posted_by               TEXT,
    created_at              DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at              DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, voucher_no)
);

CREATE INDEX IF NOT EXISTS idx_journal_vouchers_period
    ON journal_vouchers (tenant_id, period_id, status);
CREATE INDEX IF NOT EXISTS idx_journal_vouchers_source
    ON journal_vouchers (source_table, source_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_journal_vouchers_reversal
    ON journal_vouchers (reversal_of_voucher_id) WHERE reversal_of_voucher_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS account_balances (
    tenant_id     TEXT NOT NULL,
    account_id    TEXT NOT NULL REFERENCES account_heads(id) ON DELETE CASCADE,
    period_id     TEXT NOT NULL REFERENCES accounting_periods(id) ON DELETE CASCADE,
    opening_minor INTEGER NOT NULL DEFAULT 0,
    debit_minor   INTEGER NOT NULL DEFAULT 0 CHECK (debit_minor >= 0),
    credit_minor  INTEGER NOT NULL DEFAULT 0 CHECK (credit_minor >= 0),
    closing_minor INTEGER NOT NULL DEFAULT 0,
    updated_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (tenant_id, account_id, period_id),
    CHECK (closing_minor = opening_minor + debit_minor - credit_minor)
);

CREATE INDEX IF NOT EXISTS idx_account_balances_period
    ON account_balances (period_id, account_id);

-- Ledger line links. NULL means the legacy line predates vouchers.
ALTER TABLE money_ledger ADD COLUMN voucher_id TEXT;
ALTER TABLE money_ledger ADD COLUMN account_id TEXT;
ALTER TABLE money_ledger ADD COLUMN line_no INTEGER;
ALTER TABLE money_ledger ADD COLUMN cost_center_type TEXT;
ALTER TABLE money_ledger ADD COLUMN cost_center_id TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS uq_money_ledger_voucher_line
    ON money_ledger (voucher_id, line_no) WHERE voucher_id IS NOT NULL;

ALTER TABLE accounting_mapping ADD COLUMN tenant_id TEXT;
ALTER TABLE accounting_mapping ADD COLUMN external_type TEXT;
ALTER TABLE accounting_mapping ADD COLUMN synced_at DATETIME;
ALTER TABLE accounting_mapping ADD COLUMN status TEXT;
CREATE INDEX IF NOT EXISTS idx_accounting_mapping_tenant
    ON accounting_mapping (tenant_id, status);

ALTER TABLE accounting_gl_rule ADD COLUMN tenant_id TEXT;
ALTER TABLE accounting_gl_rule ADD COLUMN debit_account_id TEXT;
ALTER TABLE accounting_gl_rule ADD COLUMN credit_account_id TEXT;
CREATE INDEX IF NOT EXISTS idx_accounting_gl_rule_tenant
    ON accounting_gl_rule (tenant_id, event_type);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_account_heads_tenant_fk_insert
BEFORE INSERT ON account_heads
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for account_heads.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_account_heads_tenant_fk_update
BEFORE UPDATE OF tenant_id ON account_heads
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for account_heads.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_accounting_periods_tenant_fk_insert
BEFORE INSERT ON accounting_periods
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for accounting_periods.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_accounting_periods_tenant_fk_update
BEFORE UPDATE OF tenant_id ON accounting_periods
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for accounting_periods.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_journal_vouchers_tenant_fk_insert
BEFORE INSERT ON journal_vouchers
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for journal_vouchers.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_journal_vouchers_tenant_fk_update
BEFORE UPDATE OF tenant_id ON journal_vouchers
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for journal_vouchers.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_account_balances_tenant_fk_insert
BEFORE INSERT ON account_balances
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for account_balances.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_account_balances_tenant_fk_update
BEFORE UPDATE OF tenant_id ON account_balances
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for account_balances.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_accounting_mapping_tenant_fk_insert
BEFORE INSERT ON accounting_mapping
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for accounting_mapping.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_accounting_mapping_tenant_fk_update
BEFORE UPDATE OF tenant_id ON accounting_mapping
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for accounting_mapping.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_accounting_gl_rule_tenant_fk_insert
BEFORE INSERT ON accounting_gl_rule
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for accounting_gl_rule.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_accounting_gl_rule_tenant_fk_update
BEFORE UPDATE OF tenant_id ON accounting_gl_rule
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for accounting_gl_rule.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_accounting_gl_rule_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_accounting_gl_rule_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_insert;
DROP INDEX IF EXISTS idx_accounting_gl_rule_tenant;
ALTER TABLE accounting_gl_rule DROP COLUMN credit_account_id;
ALTER TABLE accounting_gl_rule DROP COLUMN debit_account_id;
ALTER TABLE accounting_gl_rule DROP COLUMN tenant_id;
DROP INDEX IF EXISTS idx_accounting_mapping_tenant;
ALTER TABLE accounting_mapping DROP COLUMN status;
ALTER TABLE accounting_mapping DROP COLUMN synced_at;
ALTER TABLE accounting_mapping DROP COLUMN external_type;
ALTER TABLE accounting_mapping DROP COLUMN tenant_id;
DROP INDEX IF EXISTS uq_money_ledger_voucher_line;
ALTER TABLE money_ledger DROP COLUMN cost_center_id;
ALTER TABLE money_ledger DROP COLUMN cost_center_type;
ALTER TABLE money_ledger DROP COLUMN line_no;
ALTER TABLE money_ledger DROP COLUMN account_id;
ALTER TABLE money_ledger DROP COLUMN voucher_id;
DROP TABLE IF EXISTS account_balances;
DROP TABLE IF EXISTS journal_vouchers;
DROP TABLE IF EXISTS accounting_periods;
DROP TABLE IF EXISTS account_heads;
