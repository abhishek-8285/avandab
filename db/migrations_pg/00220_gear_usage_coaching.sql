-- +goose Up
-- PG port of 00220_gear_usage_coaching.sql
-- Gear-usage coaching: gearbox profiles, shift events, daily driver rollup
-- and inefficiency flags.

CREATE TABLE IF NOT EXISTS vehicle_gear_profiles (
    vehicle_id      TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    gear_count      INTEGER NOT NULL DEFAULT 6 CHECK (gear_count BETWEEN 1 AND 24),
    top_gear        INTEGER CHECK (top_gear IS NULL OR top_gear BETWEEN 1 AND 24),
    optimal_rpm_min DOUBLE PRECISION CHECK (optimal_rpm_min IS NULL OR optimal_rpm_min >= 0),
    optimal_rpm_max DOUBLE PRECISION CHECK (optimal_rpm_max IS NULL OR optimal_rpm_max >= 0),
    over_rev_rpm    DOUBLE PRECISION CHECK (over_rev_rpm IS NULL OR over_rev_rpm >= 0),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (optimal_rpm_min IS NULL OR optimal_rpm_max IS NULL OR optimal_rpm_max >= optimal_rpm_min)
);

CREATE INDEX IF NOT EXISTS idx_vehicle_gear_profiles_tenant
    ON vehicle_gear_profiles(tenant_id);

CREATE TABLE IF NOT EXISTS gear_shift_events (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    vehicle_id      TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    driver_id       TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    trip_id         TEXT REFERENCES trips(id) ON DELETE SET NULL,
    from_gear       INTEGER NOT NULL CHECK (from_gear >= 0),
    to_gear         INTEGER NOT NULL CHECK (to_gear >= 0),
    rpm             DOUBLE PRECISION CHECK (rpm IS NULL OR rpm >= 0),
    speed_kmh       DOUBLE PRECISION CHECK (speed_kmh IS NULL OR speed_kmh >= 0),
    engine_load_pct DOUBLE PRECISION CHECK (engine_load_pct IS NULL OR engine_load_pct BETWEEN 0 AND 100),
    source          TEXT NOT NULL DEFAULT 'telemetry' CHECK (source IN ('telemetry','obd','manual','video')),
    provider_msg_id TEXT,
    occurred_at     TIMESTAMPTZ NOT NULL,
    received_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_gear_shift_events_provider_msg
    ON gear_shift_events(vehicle_id, provider_msg_id) WHERE provider_msg_id IS NOT NULL AND provider_msg_id != '';
CREATE INDEX IF NOT EXISTS idx_gear_shift_events_tenant_driver_time
    ON gear_shift_events(tenant_id, driver_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_gear_shift_events_vehicle_time
    ON gear_shift_events(vehicle_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_gear_shift_events_trip
    ON gear_shift_events(trip_id, occurred_at DESC) WHERE trip_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS driver_gear_usage_daily (
    id                    TEXT PRIMARY KEY,
    tenant_id             TEXT NOT NULL REFERENCES tenants(id),
    driver_id             TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    usage_date            DATE NOT NULL,
    trips_count           INTEGER NOT NULL DEFAULT 0 CHECK (trips_count >= 0),
    distance_km           DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (distance_km >= 0),
    shift_count           INTEGER NOT NULL DEFAULT 0 CHECK (shift_count >= 0),
    upshift_count         INTEGER NOT NULL DEFAULT 0 CHECK (upshift_count >= 0),
    downshift_count       INTEGER NOT NULL DEFAULT 0 CHECK (downshift_count >= 0),
    gear_hunting_count    INTEGER NOT NULL DEFAULT 0 CHECK (gear_hunting_count >= 0),
    over_rev_seconds      DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (over_rev_seconds >= 0),
    idle_in_gear_seconds  DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (idle_in_gear_seconds >= 0),
    optimal_band_pct      DOUBLE PRECISION CHECK (optimal_band_pct IS NULL OR optimal_band_pct BETWEEN 0 AND 100),
    inefficiency_score    DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (inefficiency_score >= 0),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, driver_id, usage_date)
);

CREATE INDEX IF NOT EXISTS idx_driver_gear_usage_daily_tenant_date
    ON driver_gear_usage_daily(tenant_id, usage_date DESC);

CREATE TABLE IF NOT EXISTS gear_inefficiency_flags (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    vehicle_id      TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    driver_id       TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    trip_id         TEXT REFERENCES trips(id) ON DELETE SET NULL,
    flag_type       TEXT NOT NULL CHECK (flag_type IN ('over_rev','lugging','gear_hunting','wrong_gear','excessive_downshift','idle_in_gear')),
    severity        TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('low','medium','high','critical')),
    predicted_gear  INTEGER CHECK (predicted_gear IS NULL OR predicted_gear >= 0),
    actual_gear     INTEGER CHECK (actual_gear IS NULL OR actual_gear >= 0),
    confidence      DOUBLE PRECISION NOT NULL DEFAULT 1.0 CHECK (confidence BETWEEN 0 AND 1),
    coaching_status TEXT NOT NULL DEFAULT 'open' CHECK (coaching_status IN ('open','acknowledged','coached','dismissed')),
    coached_by      TEXT REFERENCES users(id) ON DELETE SET NULL,
    coached_at      TIMESTAMPTZ,
    notes           TEXT NOT NULL DEFAULT '',
    detected_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_gear_inefficiency_flags_tenant_driver
    ON gear_inefficiency_flags(tenant_id, driver_id, coaching_status, detected_at DESC);
CREATE INDEX IF NOT EXISTS idx_gear_inefficiency_flags_vehicle
    ON gear_inefficiency_flags(vehicle_id, detected_at DESC);

-- +goose Down
DROP TABLE IF EXISTS gear_inefficiency_flags;
DROP TABLE IF EXISTS driver_gear_usage_daily;
DROP TABLE IF EXISTS gear_shift_events;
DROP TABLE IF EXISTS vehicle_gear_profiles;
