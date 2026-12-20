-- +goose Up
-- PG port of 00203_in_cab_voice_alerts.sql
-- In-cab voice alert templates and playback queue.

CREATE TABLE IF NOT EXISTS voice_alert_templates (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
    alert_code    TEXT NOT NULL,
    language      TEXT NOT NULL DEFAULT 'en',
    title         TEXT NOT NULL DEFAULT '',
    body_template TEXT NOT NULL,
    tts_voice     TEXT NOT NULL DEFAULT '',
    priority      TEXT NOT NULL DEFAULT 'NORMAL' CHECK (priority IN ('LOW','NORMAL','HIGH','CRITICAL')),
    enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, alert_code, language)
);

CREATE TABLE IF NOT EXISTS in_cab_voice_queue (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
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
    scheduled_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    played_at     TIMESTAMPTZ,
    acked_at      TIMESTAMPTZ,
    expires_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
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

-- +goose Down
DROP INDEX IF EXISTS idx_voice_queue_active_dedupe;
DROP INDEX IF EXISTS idx_voice_queue_driver_status;
DROP INDEX IF EXISTS idx_voice_queue_tenant_vehicle_status;
DROP INDEX IF EXISTS idx_voice_templates_tenant_code;

DROP TABLE IF EXISTS in_cab_voice_queue;
DROP TABLE IF EXISTS voice_alert_templates;
