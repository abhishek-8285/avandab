-- +goose Up
-- PG port of 00199_coaching_module_assets.sql
-- Coaching module media metadata (bytes live in object storage).

CREATE TABLE IF NOT EXISTS coaching_module_assets (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    module_id        TEXT NOT NULL REFERENCES coaching_modules(id) ON DELETE CASCADE,
    asset_type       TEXT NOT NULL CHECK (asset_type IN ('VIDEO','POLICY_DOCUMENT','IMAGE','SUBTITLE')),
    storage_key      TEXT NOT NULL,
    mime_type        TEXT NOT NULL DEFAULT '',
    size_bytes       INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    duration_seconds INTEGER NOT NULL DEFAULT 0 CHECK (duration_seconds >= 0),
    checksum         TEXT NOT NULL DEFAULT '',
    locale           TEXT NOT NULL DEFAULT 'en',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (module_id, storage_key)
);

CREATE INDEX IF NOT EXISTS idx_coaching_assets_module
    ON coaching_module_assets (tenant_id, module_id, asset_type);
CREATE INDEX IF NOT EXISTS idx_coaching_assets_locale
    ON coaching_module_assets (tenant_id, locale);

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_assets_locale;
DROP INDEX IF EXISTS idx_coaching_assets_module;
DROP TABLE IF EXISTS coaching_module_assets;
