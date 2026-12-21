-- PG port of 00232_geofence_suggestions.sql
-- +goose Up
-- Auto-geofencing suggestions: candidate zones clustered from historical
-- vehicle stops, reviewed before becoming real geofences.

CREATE TABLE IF NOT EXISTS geofence_suggestions (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants(id),
    name               TEXT NOT NULL DEFAULT '',
    kind               TEXT NOT NULL DEFAULT 'depot'
                       CHECK (kind IN ('pickup', 'drop', 'depot', 'restricted', 'no_entry')),
    shape              TEXT NOT NULL DEFAULT 'circle'
                       CHECK (shape IN ('circle', 'polygon')),
    center_lat         DOUBLE PRECISION NOT NULL,
    center_lng         DOUBLE PRECISION NOT NULL,
    radius_m           DOUBLE PRECISION NOT NULL CHECK (radius_m > 0),
    stop_count         INTEGER NOT NULL DEFAULT 0 CHECK (stop_count >= 0),
    dwell_seconds      INTEGER NOT NULL DEFAULT 0 CHECK (dwell_seconds >= 0),
    vehicle_count      INTEGER NOT NULL DEFAULT 0 CHECK (vehicle_count >= 0),
    sample_vehicle_ids TEXT NOT NULL DEFAULT '',
    first_seen         TIMESTAMPTZ,
    last_seen          TIMESTAMPTZ,
    status             TEXT NOT NULL DEFAULT 'pending'
                       CHECK (status IN ('pending', 'approved', 'rejected')),
    geofence_id        TEXT REFERENCES geofences(id) ON DELETE SET NULL,
    reviewed_by        TEXT,
    reviewed_at        TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_geofence_suggestions_tenant_status
    ON geofence_suggestions (tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_geofence_suggestions_geofence
    ON geofence_suggestions (geofence_id);

-- +goose Down
DROP TABLE IF EXISTS geofence_suggestions;
