-- +goose Up
-- 00205 - Voice escalation ladder.
-- Ordered per alert-type/severity steps (who to reach, after how long, through
-- which channel) plus an append-only log of each step actually taken, linked
-- back to the in-cab queue row when the step spoke in the cab.

CREATE TABLE IF NOT EXISTS voice_escalation_levels (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL,
    alert_type    TEXT NOT NULL,
    severity      TEXT NOT NULL DEFAULT 'warning' CHECK (severity IN ('info','warning','critical')),
    level         INTEGER NOT NULL CHECK (level > 0),
    after_seconds INTEGER NOT NULL CHECK (after_seconds >= 0),
    action        TEXT NOT NULL DEFAULT 'VOICE' CHECK (action IN ('VOICE','NOTIFY','CALL','SMS','ESCALATE')),
    template_id   TEXT REFERENCES voice_alert_templates(id) ON DELETE SET NULL,
    target_role   TEXT NOT NULL DEFAULT 'dispatcher',
    enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, alert_type, severity, level)
);

CREATE TABLE IF NOT EXISTS voice_escalation_log (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    alert_id       TEXT REFERENCES alerts(id) ON DELETE SET NULL,
    level_id       TEXT REFERENCES voice_escalation_levels(id) ON DELETE SET NULL,
    level          INTEGER NOT NULL CHECK (level > 0),
    driver_id      TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    vehicle_id     TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    language       TEXT NOT NULL DEFAULT 'en',
    action         TEXT NOT NULL DEFAULT 'VOICE' CHECK (action IN ('VOICE','NOTIFY','CALL','SMS','ESCALATE')),
    status         TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','SENT','PLAYED','ACKED','FAILED','SKIPPED')),
    voice_queue_id TEXT REFERENCES in_cab_voice_queue(id) ON DELETE SET NULL,
    details        TEXT NOT NULL DEFAULT '{}',
    triggered_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    created_at     DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_voice_escalation_levels_lookup
    ON voice_escalation_levels (tenant_id, alert_type, severity, enabled);
CREATE INDEX IF NOT EXISTS idx_voice_escalation_log_alert
    ON voice_escalation_log (alert_id, triggered_at);
CREATE INDEX IF NOT EXISTS idx_voice_escalation_log_vehicle
    ON voice_escalation_log (vehicle_id, triggered_at DESC);
CREATE INDEX IF NOT EXISTS idx_voice_escalation_log_queue
    ON voice_escalation_log (voice_queue_id);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_voice_escalation_levels_tenant_fk_insert
BEFORE INSERT ON voice_escalation_levels
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for voice_escalation_levels.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_voice_escalation_levels_tenant_fk_update
BEFORE UPDATE OF tenant_id ON voice_escalation_levels
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for voice_escalation_levels.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_voice_escalation_log_tenant_fk_insert
BEFORE INSERT ON voice_escalation_log
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for voice_escalation_log.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_voice_escalation_log_tenant_fk_update
BEFORE UPDATE OF tenant_id ON voice_escalation_log
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for voice_escalation_log.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_voice_escalation_log_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_voice_escalation_log_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_voice_escalation_levels_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_voice_escalation_levels_tenant_fk_insert;

DROP INDEX IF EXISTS idx_voice_escalation_log_queue;
DROP INDEX IF EXISTS idx_voice_escalation_log_vehicle;
DROP INDEX IF EXISTS idx_voice_escalation_log_alert;
DROP INDEX IF EXISTS idx_voice_escalation_levels_lookup;

DROP TABLE IF EXISTS voice_escalation_log;
DROP TABLE IF EXISTS voice_escalation_levels;
