-- +goose Up
-- PG port of 00216_sim_tracking.sql
-- SIM-based tracking: devices, radio fixes, latest fix per vehicle.
-- kind is one of: sim | gps_tracker | obd_dongle | mobile_app.

CREATE TABLE IF NOT EXISTS sim_tracking_devices (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    kind         TEXT NOT NULL DEFAULT 'sim' CHECK (kind IN ('sim','gps_tracker','obd_dongle','mobile_app')),
    imei         TEXT,
    msisdn       TEXT,
    iccid        TEXT,
    carrier      TEXT NOT NULL DEFAULT '',
    driver_id    TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    vehicle_id   TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    status       TEXT NOT NULL DEFAULT 'inventory' CHECK (status IN ('inventory','assigned','active','suspended','retired')),
    activated_at TIMESTAMPTZ,
    last_seen_at TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_sim_devices_imei
    ON sim_tracking_devices(imei) WHERE imei IS NOT NULL AND imei != '';
CREATE UNIQUE INDEX IF NOT EXISTS idx_sim_devices_tenant_msisdn
    ON sim_tracking_devices(tenant_id, msisdn) WHERE msisdn IS NOT NULL AND msisdn != '';
CREATE INDEX IF NOT EXISTS idx_sim_devices_tenant_status
    ON sim_tracking_devices(tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_sim_devices_vehicle
    ON sim_tracking_devices(vehicle_id) WHERE vehicle_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_sim_devices_driver
    ON sim_tracking_devices(driver_id) WHERE driver_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS sim_positions (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    device_id       TEXT NOT NULL REFERENCES sim_tracking_devices(id) ON DELETE CASCADE,
    vehicle_id      TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id       TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    source          TEXT NOT NULL CHECK (source IN ('cell_tower','wifi','gps_fallback','network','manual')),
    latitude        DOUBLE PRECISION NOT NULL,
    longitude       DOUBLE PRECISION NOT NULL,
    accuracy_m      DOUBLE PRECISION CHECK (accuracy_m IS NULL OR accuracy_m >= 0),
    mcc             TEXT,
    mnc             TEXT,
    lac             TEXT,
    cell_id         TEXT,
    signal_dbm      INTEGER,
    provider_msg_id TEXT,
    observed_at     TIMESTAMPTZ NOT NULL,
    received_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_sim_positions_provider_msg
    ON sim_positions(device_id, provider_msg_id) WHERE provider_msg_id IS NOT NULL AND provider_msg_id != '';
CREATE INDEX IF NOT EXISTS idx_sim_positions_tenant_time
    ON sim_positions(tenant_id, observed_at DESC);
CREATE INDEX IF NOT EXISTS idx_sim_positions_vehicle_time
    ON sim_positions(vehicle_id, observed_at DESC) WHERE vehicle_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS vehicle_sim_latest_positions (
    vehicle_id  TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id   TEXT NOT NULL REFERENCES tenants(id),
    device_id   TEXT REFERENCES sim_tracking_devices(id) ON DELETE SET NULL,
    source      TEXT NOT NULL CHECK (source IN ('cell_tower','wifi','gps_fallback','network','manual')),
    latitude    DOUBLE PRECISION NOT NULL,
    longitude   DOUBLE PRECISION NOT NULL,
    accuracy_m  DOUBLE PRECISION CHECK (accuracy_m IS NULL OR accuracy_m >= 0),
    mcc         TEXT,
    mnc         TEXT,
    lac         TEXT,
    cell_id     TEXT,
    signal_dbm  INTEGER,
    observed_at TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_vehicle_sim_latest_tenant
    ON vehicle_sim_latest_positions(tenant_id, observed_at DESC);

ALTER TABLE telemetry_devices ADD COLUMN sim_mobile_number TEXT;
ALTER TABLE telemetry_devices ADD COLUMN sim_provider TEXT;
ALTER TABLE telemetry_devices ADD COLUMN sim_expiry_date DATE;

-- +goose Down
ALTER TABLE telemetry_devices DROP COLUMN sim_expiry_date;
ALTER TABLE telemetry_devices DROP COLUMN sim_provider;
ALTER TABLE telemetry_devices DROP COLUMN sim_mobile_number;
DROP TABLE IF EXISTS vehicle_sim_latest_positions;
DROP TABLE IF EXISTS sim_positions;
DROP TABLE IF EXISTS sim_tracking_devices;
