-- +goose Up
-- PG port of 00197_coaching_modules.sql
-- Coaching module library with localized variants and risk-event mapping.

CREATE TABLE IF NOT EXISTS coaching_modules (
    id                        TEXT PRIMARY KEY,
    tenant_id                 TEXT NOT NULL REFERENCES tenants(id),
    code                      TEXT NOT NULL,
    title                     TEXT NOT NULL,
    description               TEXT NOT NULL DEFAULT '',
    category                  TEXT NOT NULL DEFAULT 'SAFETY' CHECK (category IN ('SAFETY','COMPLIANCE','FUEL','CUSTOMER','OTHER')),
    source                    TEXT NOT NULL DEFAULT 'LIBRARY' CHECK (source IN ('LIBRARY','CUSTOM')),
    default_locale            TEXT NOT NULL DEFAULT 'en',
    duration_seconds          INTEGER NOT NULL DEFAULT 0 CHECK (duration_seconds >= 0),
    content_json              TEXT NOT NULL DEFAULT '[]',
    quiz_pass_percent         INTEGER NOT NULL DEFAULT 80 CHECK (quiz_pass_percent BETWEEN 0 AND 100),
    acknowledgement_required  INTEGER NOT NULL DEFAULT 0 CHECK (acknowledgement_required IN (0,1)),
    status                    TEXT NOT NULL DEFAULT 'DRAFT' CHECK (status IN ('DRAFT','PUBLISHED','ARCHIVED')),
    created_by                TEXT NOT NULL DEFAULT '',
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, code)
);

CREATE TABLE IF NOT EXISTS coaching_module_localizations (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    module_id    TEXT NOT NULL REFERENCES coaching_modules(id) ON DELETE CASCADE,
    locale       TEXT NOT NULL,
    title        TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    content_json TEXT NOT NULL DEFAULT '[]',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (module_id, locale)
);

CREATE TABLE IF NOT EXISTS coaching_module_risk_events (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    module_id    TEXT NOT NULL REFERENCES coaching_modules(id) ON DELETE CASCADE,
    event_source TEXT NOT NULL CHECK (event_source IN ('VIDEO','BEHAVIOUR')),
    event_type   TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (module_id, event_source, event_type)
);

CREATE INDEX IF NOT EXISTS idx_coaching_modules_tenant_status
    ON coaching_modules (tenant_id, status, category);
CREATE INDEX IF NOT EXISTS idx_coaching_localizations_tenant_locale
    ON coaching_module_localizations (tenant_id, locale);
CREATE INDEX IF NOT EXISTS idx_coaching_risk_events_lookup
    ON coaching_module_risk_events (tenant_id, event_source, event_type);

ALTER TABLE drivers ADD COLUMN preferred_language TEXT NOT NULL DEFAULT 'en';

-- +goose Down
ALTER TABLE drivers DROP COLUMN preferred_language;
DROP TABLE IF EXISTS coaching_module_risk_events;
DROP TABLE IF EXISTS coaching_module_localizations;
DROP TABLE IF EXISTS coaching_modules;
