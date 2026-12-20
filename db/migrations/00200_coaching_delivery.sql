-- +goose Up
-- 00200 - Coaching delivery.
-- Assignments freeze the module content at delivery time; invitations carry
-- only a hashed bearer token (never the raw token) plus the provider message
-- id for delivery reconciliation.
-- Known limitation: comm_outbox.channel only allows email/whatsapp, so SMS
-- invitations are delivered by the invitation worker directly until a later
-- migration widens that CHECK.

CREATE TABLE IF NOT EXISTS coaching_assignments (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    driver_id      TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    module_id      TEXT NOT NULL REFERENCES coaching_modules(id) ON DELETE RESTRICT,
    source         TEXT NOT NULL DEFAULT 'MANUAL' CHECK (source IN ('MANUAL','RISK_EVENT','WEEKLY_REPORT','AUTO')),
    content_json   TEXT NOT NULL DEFAULT '{}',
    content_hash   TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'ASSIGNED' CHECK (status IN ('ASSIGNED','IN_PROGRESS','COMPLETED','ACKNOWLEDGED','EXPIRED','CANCELLED')),
    quiz_score     INTEGER CHECK (quiz_score IS NULL OR quiz_score BETWEEN 0 AND 100),
    due_at         DATETIME,
    acknowledged_at DATETIME,
    completed_at   DATETIME,
    created_by     TEXT NOT NULL DEFAULT '',
    created_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at     DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE IF NOT EXISTS coaching_invitations (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL,
    assignment_id       TEXT NOT NULL REFERENCES coaching_assignments(id) ON DELETE CASCADE,
    driver_id           TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    token_hash          TEXT NOT NULL UNIQUE,
    channel             TEXT NOT NULL CHECK (channel IN ('WHATSAPP','SMS')),
    expires_at          DATETIME NOT NULL,
    delivery_status     TEXT NOT NULL DEFAULT 'PENDING' CHECK (delivery_status IN ('PENDING','SENT','FAILED','EXPIRED','REVOKED')),
    provider_message_id TEXT NOT NULL DEFAULT '',
    sent_at             DATETIME,
    consumed_at         DATETIME,
    last_error          TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_coaching_assignments_driver
    ON coaching_assignments (tenant_id, driver_id, status);
CREATE INDEX IF NOT EXISTS idx_coaching_assignments_module
    ON coaching_assignments (tenant_id, module_id, status);
CREATE INDEX IF NOT EXISTS idx_coaching_assignments_due
    ON coaching_assignments (status, due_at);
CREATE INDEX IF NOT EXISTS idx_coaching_invitations_assignment
    ON coaching_invitations (assignment_id);
CREATE INDEX IF NOT EXISTS idx_coaching_invitations_driver
    ON coaching_invitations (tenant_id, driver_id);
CREATE INDEX IF NOT EXISTS idx_coaching_invitations_expiry
    ON coaching_invitations (delivery_status, expires_at);

ALTER TABLE drivers ADD COLUMN coaching_opt_in INTEGER NOT NULL DEFAULT 0 CHECK (coaching_opt_in IN (0,1));
ALTER TABLE drivers ADD COLUMN coaching_opt_in_at DATETIME;

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_assignments_tenant_fk_insert
BEFORE INSERT ON coaching_assignments
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_assignments.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_assignments_tenant_fk_update
BEFORE UPDATE OF tenant_id ON coaching_assignments
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_assignments.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_invitations_tenant_fk_insert
BEFORE INSERT ON coaching_invitations
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_invitations.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_invitations_tenant_fk_update
BEFORE UPDATE OF tenant_id ON coaching_invitations
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_invitations.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE drivers DROP COLUMN coaching_opt_in_at;
ALTER TABLE drivers DROP COLUMN coaching_opt_in;
DROP INDEX IF EXISTS idx_coaching_invitations_expiry;
DROP INDEX IF EXISTS idx_coaching_invitations_driver;
DROP INDEX IF EXISTS idx_coaching_invitations_assignment;
DROP INDEX IF EXISTS idx_coaching_assignments_due;
DROP INDEX IF EXISTS idx_coaching_assignments_module;
DROP INDEX IF EXISTS idx_coaching_assignments_driver;
DROP TABLE IF EXISTS coaching_invitations;
DROP TABLE IF EXISTS coaching_assignments;
