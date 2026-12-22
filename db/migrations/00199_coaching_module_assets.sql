-- +goose Up
-- 00199 - Coaching module assets.
-- Media attached to a coaching module (video, policy document, image,
-- subtitle). Bytes live in object storage; this row is the tenant-scoped
-- metadata (storage key, mime, size, duration, checksum).

CREATE TABLE IF NOT EXISTS coaching_module_assets (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    module_id        TEXT NOT NULL REFERENCES coaching_modules(id) ON DELETE CASCADE,
    asset_type       TEXT NOT NULL CHECK (asset_type IN ('VIDEO','POLICY_DOCUMENT','IMAGE','SUBTITLE')),
    storage_key      TEXT NOT NULL,
    mime_type        TEXT NOT NULL DEFAULT '',
    size_bytes       INTEGER NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    duration_seconds INTEGER NOT NULL DEFAULT 0 CHECK (duration_seconds >= 0),
    checksum         TEXT NOT NULL DEFAULT '',
    locale           TEXT NOT NULL DEFAULT 'en',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (module_id, storage_key)
);

CREATE INDEX IF NOT EXISTS idx_coaching_assets_module
    ON coaching_module_assets (tenant_id, module_id, asset_type);
CREATE INDEX IF NOT EXISTS idx_coaching_assets_locale
    ON coaching_module_assets (tenant_id, locale);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_module_assets_tenant_fk_insert
BEFORE INSERT ON coaching_module_assets
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_module_assets.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_module_assets_tenant_fk_update
BEFORE UPDATE OF tenant_id ON coaching_module_assets
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_module_assets.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_assets_locale;
DROP INDEX IF EXISTS idx_coaching_assets_module;
DROP TABLE IF EXISTS coaching_module_assets;
