-- +goose Up
-- 00219 - Paperless inspections.
-- Versioned templates per asset class, inspection runs that snapshot each
-- item's answer (so template edits never rewrite history), optional work-order
-- linkage for failed items, and media captured during the run.

CREATE TABLE IF NOT EXISTS inspection_templates (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    name            TEXT NOT NULL,
    asset_class     TEXT NOT NULL DEFAULT 'prime_mover' CHECK (asset_class IN ('prime_mover','trailer','equipment','bus','car','other')),
    inspection_type TEXT NOT NULL DEFAULT 'pre_trip' CHECK (inspection_type IN ('pre_trip','post_trip','periodic','safety','incident','other')),
    version         INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    active          INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0,1)),
    description     TEXT NOT NULL DEFAULT '',
    created_by      TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, name, version)
);

CREATE INDEX IF NOT EXISTS idx_inspection_templates_tenant_class
    ON inspection_templates(tenant_id, asset_class, active);

CREATE TABLE IF NOT EXISTS inspection_template_items (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    template_id     TEXT NOT NULL REFERENCES inspection_templates(id) ON DELETE CASCADE,
    seq             INTEGER NOT NULL CHECK (seq > 0),
    label           TEXT NOT NULL,
    item_type       TEXT NOT NULL DEFAULT 'pass_fail' CHECK (item_type IN ('pass_fail','yes_no','numeric','text','photo','signature')),
    mandatory       INTEGER NOT NULL DEFAULT 1 CHECK (mandatory IN (0,1)),
    photo_required  INTEGER NOT NULL DEFAULT 0 CHECK (photo_required IN (0,1)),
    fail_severity   TEXT NOT NULL DEFAULT 'medium' CHECK (fail_severity IN ('low','medium','high','critical')),
    help_text       TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (template_id, seq)
);

CREATE TABLE IF NOT EXISTS inspections (
    id                      TEXT PRIMARY KEY,
    tenant_id               TEXT NOT NULL,
    template_id             TEXT NOT NULL REFERENCES inspection_templates(id),
    vehicle_id              TEXT NOT NULL REFERENCES vehicles(id),
    driver_id               TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    trip_id                 TEXT REFERENCES trips(id) ON DELETE SET NULL,
    status                  TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','submitted','approved','rejected')),
    result                  TEXT CHECK (result IS NULL OR result IN ('pass','fail','conditional')),
    odometer_km             REAL CHECK (odometer_km IS NULL OR odometer_km >= 0),
    engine_hours            REAL CHECK (engine_hours IS NULL OR engine_hours >= 0),
    gps_lat                 REAL CHECK (gps_lat IS NULL OR gps_lat BETWEEN -90 AND 90),
    gps_lng                 REAL CHECK (gps_lng IS NULL OR gps_lng BETWEEN -180 AND 180),
    driver_signature_url    TEXT NOT NULL DEFAULT '',
    inspector_signature_url TEXT NOT NULL DEFAULT '',
    signed_at               DATETIME,
    reviewed_by             TEXT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at             DATETIME,
    review_notes            TEXT NOT NULL DEFAULT '',
    started_at              DATETIME NOT NULL DEFAULT (datetime('now')),
    submitted_at            DATETIME,
    created_at              DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at              DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_inspections_tenant_vehicle_time
    ON inspections(tenant_id, vehicle_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_inspections_tenant_status
    ON inspections(tenant_id, status, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_inspections_driver
    ON inspections(driver_id, started_at DESC) WHERE driver_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS inspection_items (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    inspection_id    TEXT NOT NULL REFERENCES inspections(id) ON DELETE CASCADE,
    template_item_id TEXT REFERENCES inspection_template_items(id) ON DELETE SET NULL,
    seq              INTEGER NOT NULL CHECK (seq > 0),
    label            TEXT NOT NULL,
    item_type        TEXT NOT NULL DEFAULT 'pass_fail' CHECK (item_type IN ('pass_fail','yes_no','numeric','text','photo','signature')),
    answer           TEXT NOT NULL DEFAULT '',
    passed           INTEGER CHECK (passed IS NULL OR passed IN (0,1)),
    severity         TEXT CHECK (severity IS NULL OR severity IN ('low','medium','high','critical')),
    notes            TEXT NOT NULL DEFAULT '',
    work_order_id    TEXT REFERENCES work_orders(id) ON DELETE SET NULL,
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (inspection_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_inspection_items_work_order
    ON inspection_items(work_order_id) WHERE work_order_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS inspection_media (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL,
    inspection_id      TEXT NOT NULL REFERENCES inspections(id) ON DELETE CASCADE,
    inspection_item_id TEXT REFERENCES inspection_items(id) ON DELETE CASCADE,
    file_url           TEXT NOT NULL,
    media_type         TEXT NOT NULL DEFAULT 'photo' CHECK (media_type IN ('photo','video','signature','document','audio')),
    captured_at        DATETIME,
    created_at         DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_inspection_media_inspection
    ON inspection_media(inspection_id, created_at DESC);

-- Tenant isolation triggers (00103 rule)
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_templates_tenant_fk_insert
BEFORE INSERT ON inspection_templates
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_templates.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_templates_tenant_fk_update
BEFORE UPDATE OF tenant_id ON inspection_templates
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_templates.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_template_items_tenant_fk_insert
BEFORE INSERT ON inspection_template_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_template_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_template_items_tenant_fk_update
BEFORE UPDATE OF tenant_id ON inspection_template_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_template_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspections_tenant_fk_insert
BEFORE INSERT ON inspections
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspections.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspections_tenant_fk_update
BEFORE UPDATE OF tenant_id ON inspections
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspections.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_items_tenant_fk_insert
BEFORE INSERT ON inspection_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_items_tenant_fk_update
BEFORE UPDATE OF tenant_id ON inspection_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_media_tenant_fk_insert
BEFORE INSERT ON inspection_media
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_media.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_inspection_media_tenant_fk_update
BEFORE UPDATE OF tenant_id ON inspection_media
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for inspection_media.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS inspection_media;
DROP TABLE IF EXISTS inspection_items;
DROP TABLE IF EXISTS inspections;
DROP TABLE IF EXISTS inspection_template_items;
DROP TABLE IF EXISTS inspection_templates;
