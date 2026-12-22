-- +goose Up
-- 00203 - In-cab voice alerts.
-- Localized TTS templates per tenant/alert code and the playback queue the
-- in-cab device drains. dedupe_key collapses repeats while an alert is still
-- pending/playing; drivers.preferred_language (00197) picks the template.

CREATE TABLE IF NOT EXISTS voice_alert_templates (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL,
    alert_code    TEXT NOT NULL,
    language      TEXT NOT NULL DEFAULT 'en',
    title         TEXT NOT NULL DEFAULT '',
    body_template TEXT NOT NULL,
    tts_voice     TEXT NOT NULL DEFAULT '',
    priority      TEXT NOT NULL DEFAULT 'NORMAL' CHECK (priority IN ('LOW','NORMAL','HIGH','CRITICAL')),
    enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, alert_code, language)
);

CREATE TABLE IF NOT EXISTS in_cab_voice_queue (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL,
    vehicle_id    TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    driver_id     TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    alert_id      TEXT REFERENCES alerts(id) ON DELETE SET NULL,
    alert_code    TEXT NOT NULL DEFAULT '',
    template_id   TEXT REFERENCES voice_alert_templates(id) ON DELETE SET NULL,
    language      TEXT NOT NULL DEFAULT 'en',
    rendered_text TEXT NOT NULL,
    priority      TEXT NOT NULL DEFAULT 'NORMAL' CHECK (priority IN ('LOW','NORMAL','HIGH','CRITICAL')),
    status        TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','PLAYING','PLAYED','ACKED','EXPIRED','FAILED')),
    dedupe_key    TEXT NOT NULL DEFAULT '',
    scheduled_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    played_at     DATETIME,
    acked_at      DATETIME,
    expires_at    DATETIME,
    created_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at    DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_voice_templates_tenant_code
    ON voice_alert_templates (tenant_id, alert_code, language);
CREATE INDEX IF NOT EXISTS idx_voice_queue_tenant_vehicle_status
    ON in_cab_voice_queue (tenant_id, vehicle_id, status, scheduled_at);
CREATE INDEX IF NOT EXISTS idx_voice_queue_driver_status
    ON in_cab_voice_queue (driver_id, status);
CREATE UNIQUE INDEX IF NOT EXISTS idx_voice_queue_active_dedupe
    ON in_cab_voice_queue (tenant_id, dedupe_key)
    WHERE dedupe_key != '' AND status IN ('PENDING','PLAYING');

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_voice_alert_templates_tenant_fk_insert
BEFORE INSERT ON voice_alert_templates
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for voice_alert_templates.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_voice_alert_templates_tenant_fk_update
BEFORE UPDATE OF tenant_id ON voice_alert_templates
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for voice_alert_templates.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_in_cab_voice_queue_tenant_fk_insert
BEFORE INSERT ON in_cab_voice_queue
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for in_cab_voice_queue.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_in_cab_voice_queue_tenant_fk_update
BEFORE UPDATE OF tenant_id ON in_cab_voice_queue
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for in_cab_voice_queue.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_in_cab_voice_queue_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_in_cab_voice_queue_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_voice_alert_templates_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_voice_alert_templates_tenant_fk_insert;

DROP INDEX IF EXISTS idx_voice_queue_active_dedupe;
DROP INDEX IF EXISTS idx_voice_queue_driver_status;
DROP INDEX IF EXISTS idx_voice_queue_tenant_vehicle_status;
DROP INDEX IF EXISTS idx_voice_templates_tenant_code;

DROP TABLE IF EXISTS in_cab_voice_queue;
DROP TABLE IF EXISTS voice_alert_templates;
