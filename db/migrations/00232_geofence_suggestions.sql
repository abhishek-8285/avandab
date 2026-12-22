-- +goose Up
-- 00232: Auto-geofencing suggestions. Candidate zones clustered from historical
-- vehicle stops are stored for review; approving one creates a real geofence.
-- Tenant-scoped (00103 convention: trigger-based FK, not ALTER TABLE FK).

CREATE TABLE IF NOT EXISTS geofence_suggestions (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL,
    name               TEXT NOT NULL DEFAULT '',
    kind               TEXT NOT NULL DEFAULT 'depot'
                       CHECK (kind IN ('pickup', 'drop', 'depot', 'restricted', 'no_entry')),
    shape              TEXT NOT NULL DEFAULT 'circle'
                       CHECK (shape IN ('circle', 'polygon')),
    center_lat         REAL NOT NULL,
    center_lng         REAL NOT NULL,
    radius_m           REAL NOT NULL CHECK (radius_m > 0),
    stop_count         INTEGER NOT NULL DEFAULT 0 CHECK (stop_count >= 0),
    dwell_seconds      INTEGER NOT NULL DEFAULT 0 CHECK (dwell_seconds >= 0),
    vehicle_count      INTEGER NOT NULL DEFAULT 0 CHECK (vehicle_count >= 0),
    sample_vehicle_ids TEXT NOT NULL DEFAULT '',
    first_seen         DATETIME,
    last_seen          DATETIME,
    status             TEXT NOT NULL DEFAULT 'pending'
                       CHECK (status IN ('pending', 'approved', 'rejected')),
    geofence_id        TEXT REFERENCES geofences(id) ON DELETE SET NULL,
    reviewed_by        TEXT,
    reviewed_at        DATETIME,
    created_at         DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at         DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_geofence_suggestions_tenant_status
    ON geofence_suggestions (tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_geofence_suggestions_geofence
    ON geofence_suggestions (geofence_id);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_geofence_suggestions_tenant_fk_insert
BEFORE INSERT ON geofence_suggestions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for geofence_suggestions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_geofence_suggestions_tenant_fk_update
BEFORE UPDATE OF tenant_id ON geofence_suggestions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for geofence_suggestions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS geofence_suggestions;
