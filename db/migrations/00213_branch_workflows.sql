-- +goose Up
-- 00213 - Branch workflows with maker-checker approvals.
-- A definition is versioned per document type; facility_id NULL is the
-- tenant-wide default and a set facility_id overrides it for that branch.
-- Steps are ordered; instances track one document through them; decisions
-- are the immutable per-approver votes (one per user per step per instance).

CREATE TABLE IF NOT EXISTS workflow_definitions (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    name           TEXT NOT NULL DEFAULT '',
    document_type  TEXT NOT NULL
                   CHECK (document_type IN ('BOOKING','TRIP','INVOICE','PAYMENT','EXPENSE','STO','LOAD_PLAN','PURCHASE_ORDER','VENDOR','OTHER')),
    facility_id    TEXT REFERENCES facilities(id) ON DELETE CASCADE,
    version        INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
    is_active      INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0,1)),
    description    TEXT NOT NULL DEFAULT '',
    created_by     TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at     DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- One row per scope+version, and only one active version per scope.
CREATE UNIQUE INDEX IF NOT EXISTS idx_workflow_def_version
    ON workflow_definitions(tenant_id, document_type, COALESCE(facility_id, ''), version);
CREATE UNIQUE INDEX IF NOT EXISTS idx_workflow_def_active
    ON workflow_definitions(tenant_id, document_type, COALESCE(facility_id, ''))
    WHERE is_active = 1;
CREATE INDEX IF NOT EXISTS idx_workflow_def_tenant_type
    ON workflow_definitions(tenant_id, document_type, is_active);

CREATE TABLE IF NOT EXISTS workflow_steps (
    id                     TEXT PRIMARY KEY,
    tenant_id              TEXT NOT NULL,
    workflow_definition_id TEXT NOT NULL REFERENCES workflow_definitions(id) ON DELETE CASCADE,
    step_order             INTEGER NOT NULL CHECK (step_order >= 1),
    name                   TEXT NOT NULL DEFAULT '',
    approver_role          TEXT,
    approver_user_id       TEXT REFERENCES users(id) ON DELETE SET NULL,
    required_approvals     INTEGER NOT NULL DEFAULT 1 CHECK (required_approvals >= 1),
    is_maker_step          INTEGER NOT NULL DEFAULT 0 CHECK (is_maker_step IN (0,1)),
    sla_hours              INTEGER CHECK (sla_hours IS NULL OR sla_hours > 0),
    created_at             DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (workflow_definition_id, step_order),
    CHECK (approver_role IS NOT NULL OR approver_user_id IS NOT NULL)
);

CREATE INDEX IF NOT EXISTS idx_workflow_steps_tenant
    ON workflow_steps(tenant_id, workflow_definition_id);

CREATE TABLE IF NOT EXISTS workflow_instances (
    id                     TEXT PRIMARY KEY,
    tenant_id              TEXT NOT NULL,
    workflow_definition_id TEXT NOT NULL REFERENCES workflow_definitions(id),
    document_type          TEXT NOT NULL,
    document_id            TEXT NOT NULL,
    facility_id            TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    status                 TEXT NOT NULL DEFAULT 'PENDING'
                           CHECK (status IN ('PENDING','IN_PROGRESS','APPROVED','REJECTED','CANCELLED')),
    current_step_id        TEXT REFERENCES workflow_steps(id) ON DELETE SET NULL,
    maker_user_id          TEXT REFERENCES users(id) ON DELETE SET NULL,
    started_at             DATETIME NOT NULL DEFAULT (datetime('now')),
    completed_at           DATETIME,
    created_at             DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at             DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_workflow_instances_document
    ON workflow_instances(tenant_id, document_type, document_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_workflow_instances_status
    ON workflow_instances(tenant_id, status, created_at DESC);
-- A document can only be in flight once.
CREATE UNIQUE INDEX IF NOT EXISTS idx_workflow_instances_open
    ON workflow_instances(tenant_id, document_type, document_id)
    WHERE status IN ('PENDING','IN_PROGRESS');

CREATE TABLE IF NOT EXISTS workflow_decisions (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    instance_id     TEXT NOT NULL REFERENCES workflow_instances(id) ON DELETE CASCADE,
    step_id         TEXT NOT NULL REFERENCES workflow_steps(id) ON DELETE CASCADE,
    decision        TEXT NOT NULL CHECK (decision IN ('APPROVE','REJECT','RETURN')),
    decider_user_id TEXT NOT NULL REFERENCES users(id),
    comments        TEXT NOT NULL DEFAULT '',
    decided_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (instance_id, step_id, decider_user_id)
);

CREATE INDEX IF NOT EXISTS idx_workflow_decisions_instance
    ON workflow_decisions(instance_id, decided_at DESC);
CREATE INDEX IF NOT EXISTS idx_workflow_decisions_tenant
    ON workflow_decisions(tenant_id, decided_at DESC);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_definitions_tenant_fk_insert
BEFORE INSERT ON workflow_definitions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_definitions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_definitions_tenant_fk_update
BEFORE UPDATE OF tenant_id ON workflow_definitions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_definitions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_steps_tenant_fk_insert
BEFORE INSERT ON workflow_steps
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_steps.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_steps_tenant_fk_update
BEFORE UPDATE OF tenant_id ON workflow_steps
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_steps.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_instances_tenant_fk_insert
BEFORE INSERT ON workflow_instances
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_instances.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_instances_tenant_fk_update
BEFORE UPDATE OF tenant_id ON workflow_instances
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_instances.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_decisions_tenant_fk_insert
BEFORE INSERT ON workflow_decisions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_decisions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_workflow_decisions_tenant_fk_update
BEFORE UPDATE OF tenant_id ON workflow_decisions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for workflow_decisions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_workflow_decisions_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_workflow_decisions_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_workflow_instances_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_workflow_instances_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_workflow_steps_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_workflow_steps_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_workflow_definitions_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_workflow_definitions_tenant_fk_insert;

DROP INDEX IF EXISTS idx_workflow_decisions_tenant;
DROP INDEX IF EXISTS idx_workflow_decisions_instance;
DROP INDEX IF EXISTS idx_workflow_instances_open;
DROP INDEX IF EXISTS idx_workflow_instances_status;
DROP INDEX IF EXISTS idx_workflow_instances_document;
DROP INDEX IF EXISTS idx_workflow_steps_tenant;
DROP INDEX IF EXISTS idx_workflow_def_tenant_type;
DROP INDEX IF EXISTS idx_workflow_def_active;
DROP INDEX IF EXISTS idx_workflow_def_version;

DROP TABLE IF EXISTS workflow_decisions;
DROP TABLE IF EXISTS workflow_instances;
DROP TABLE IF EXISTS workflow_steps;
DROP TABLE IF EXISTS workflow_definitions;
