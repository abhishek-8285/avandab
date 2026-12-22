-- +goose Up
-- 00210 - SAP integration sync.
-- Per tenant/adapter/entity/direction cursor + status for incremental pulls
-- and pushes, retry bookkeeping on the accounting sync queue, and tenant
-- ownership plus external metadata on accounting mappings.

CREATE TABLE IF NOT EXISTS integration_sync_states (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    adapter        TEXT NOT NULL,
    entity         TEXT NOT NULL,
    direction      TEXT NOT NULL CHECK (direction IN ('in','out')),
    cursor         TEXT,
    status         TEXT NOT NULL DEFAULT 'idle' CHECK (status IN ('idle','running','error','paused')),
    last_synced_at DATETIME,
    last_error     TEXT,
    error_count    INTEGER NOT NULL DEFAULT 0 CHECK (error_count >= 0),
    created_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, adapter, entity, direction)
);

CREATE INDEX IF NOT EXISTS idx_integration_sync_states_tenant_status
    ON integration_sync_states (tenant_id, adapter, status);

-- Retry scheduling for failed sync rows (error_code is the provider's code).
ALTER TABLE accounting_sync_log ADD COLUMN next_attempt_at DATETIME;
ALTER TABLE accounting_sync_log ADD COLUMN last_attempt_at DATETIME;
ALTER TABLE accounting_sync_log ADD COLUMN error_code TEXT;

-- Tenant ownership + external identity for mapped accounting entities.
-- status is app-level: 'synced', 'pending' or 'failed' (no CHECK: SQLite
-- cannot add a table constraint via ALTER).
ALTER TABLE accounting_mapping ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE accounting_mapping ADD COLUMN external_type TEXT;
ALTER TABLE accounting_mapping ADD COLUMN synced_at DATETIME;
ALTER TABLE accounting_mapping ADD COLUMN status TEXT NOT NULL DEFAULT 'synced';
CREATE INDEX IF NOT EXISTS idx_accounting_mapping_tenant_external
    ON accounting_mapping (tenant_id, external_type);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_integration_sync_states_tenant_fk_insert
BEFORE INSERT ON integration_sync_states
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for integration_sync_states.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_integration_sync_states_tenant_fk_update
BEFORE UPDATE OF tenant_id ON integration_sync_states
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for integration_sync_states.tenant_id') END;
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

-- +goose Down
DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_insert;
DROP INDEX IF EXISTS idx_accounting_mapping_tenant_external;
ALTER TABLE accounting_mapping DROP COLUMN status;
ALTER TABLE accounting_mapping DROP COLUMN synced_at;
ALTER TABLE accounting_mapping DROP COLUMN external_type;
ALTER TABLE accounting_mapping DROP COLUMN tenant_id;
ALTER TABLE accounting_sync_log DROP COLUMN error_code;
ALTER TABLE accounting_sync_log DROP COLUMN last_attempt_at;
ALTER TABLE accounting_sync_log DROP COLUMN next_attempt_at;
DROP TABLE IF EXISTS integration_sync_states;
