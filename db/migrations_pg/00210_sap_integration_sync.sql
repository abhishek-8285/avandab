-- +goose Up
-- PG port of 00210_sap_integration_sync.sql
-- Incremental sync cursors, accounting retry bookkeeping, mapping metadata.

CREATE TABLE IF NOT EXISTS integration_sync_states (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL REFERENCES tenants(id),
    adapter        TEXT NOT NULL,
    entity         TEXT NOT NULL,
    direction      TEXT NOT NULL CHECK (direction IN ('in','out')),
    cursor         TEXT,
    status         TEXT NOT NULL DEFAULT 'idle' CHECK (status IN ('idle','running','error','paused')),
    last_synced_at TIMESTAMPTZ,
    last_error     TEXT,
    error_count    INTEGER NOT NULL DEFAULT 0 CHECK (error_count >= 0),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, adapter, entity, direction)
);

CREATE INDEX IF NOT EXISTS idx_integration_sync_states_tenant_status
    ON integration_sync_states (tenant_id, adapter, status);

ALTER TABLE accounting_sync_log ADD COLUMN next_attempt_at TIMESTAMPTZ;
ALTER TABLE accounting_sync_log ADD COLUMN last_attempt_at TIMESTAMPTZ;
ALTER TABLE accounting_sync_log ADD COLUMN error_code TEXT;

ALTER TABLE accounting_mapping ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE accounting_mapping ADD COLUMN external_type TEXT;
ALTER TABLE accounting_mapping ADD COLUMN synced_at TIMESTAMPTZ;
ALTER TABLE accounting_mapping ADD COLUMN status TEXT NOT NULL DEFAULT 'synced';
CREATE INDEX IF NOT EXISTS idx_accounting_mapping_tenant_external
    ON accounting_mapping (tenant_id, external_type);

DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_insert ON accounting_mapping;
CREATE TRIGGER trg_accounting_mapping_tenant_fk_insert BEFORE INSERT ON accounting_mapping
FOR EACH ROW WHEN (NEW.tenant_id IS NOT NULL AND NEW.tenant_id <> '') EXECUTE FUNCTION tenant_fk_guard_fn();
DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_update ON accounting_mapping;
CREATE TRIGGER trg_accounting_mapping_tenant_fk_update BEFORE UPDATE OF tenant_id ON accounting_mapping
FOR EACH ROW WHEN (NEW.tenant_id IS NOT NULL AND NEW.tenant_id <> '') EXECUTE FUNCTION tenant_fk_guard_fn();

-- +goose Down
DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_update ON accounting_mapping;
DROP TRIGGER IF EXISTS trg_accounting_mapping_tenant_fk_insert ON accounting_mapping;
DROP INDEX IF EXISTS idx_accounting_mapping_tenant_external;
ALTER TABLE accounting_mapping DROP COLUMN status;
ALTER TABLE accounting_mapping DROP COLUMN synced_at;
ALTER TABLE accounting_mapping DROP COLUMN external_type;
ALTER TABLE accounting_mapping DROP COLUMN tenant_id;
ALTER TABLE accounting_sync_log DROP COLUMN error_code;
ALTER TABLE accounting_sync_log DROP COLUMN last_attempt_at;
ALTER TABLE accounting_sync_log DROP COLUMN next_attempt_at;
DROP TABLE IF EXISTS integration_sync_states;
