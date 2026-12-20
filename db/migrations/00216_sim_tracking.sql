-- +goose Up
-- 00216 - SIM-based tracking.
-- Devices identified by SIM/IMEI, cell-tower/wifi/fallback fixes with the raw
-- radio metadata kept for carrier-side lookup, and one latest fix per vehicle.
-- kind is one of: sim | gps_tracker | obd_dongle | mobile_app.

CREATE TABLE IF NOT EXISTS sim_tracking_devices (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    kind         TEXT NOT NULL DEFAULT 'sim' CHECK (kind IN ('sim','gps_tracker','obd_dongle','mobile_app')),
    imei         TEXT,
    msisdn       TEXT,
    iccid        TEXT,
    carrier      TEXT NOT NULL DEFAULT '',
    driver_id    TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    vehicle_id   TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    status       TEXT NOT NULL DEFAULT 'inventory' CHECK (status IN ('inventory','assigned','active','suspended','retired')),
    activated_at DATETIME,
    last_seen_at DATETIME,
    created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at   DATETIME NOT NULL DEFAULT (datetime('now'))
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
    tenant_id       TEXT NOT NULL,
    device_id       TEXT NOT NULL REFERENCES sim_tracking_devices(id) ON DELETE CASCADE,
    vehicle_id      TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id       TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    source          TEXT NOT NULL CHECK (source IN ('cell_tower','wifi','gps_fallback','network','manual')),
    latitude        REAL NOT NULL,
    longitude       REAL NOT NULL,
    accuracy_m      REAL CHECK (accuracy_m IS NULL OR accuracy_m >= 0),
    mcc             TEXT,
    mnc             TEXT,
    lac             TEXT,
    cell_id         TEXT,
    signal_dbm      INTEGER,
    provider_msg_id TEXT,
    observed_at     DATETIME NOT NULL,
    received_at     DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_sim_positions_provider_msg
    ON sim_positions(device_id, provider_msg_id) WHERE provider_msg_id IS NOT NULL AND provider_msg_id != '';
CREATE INDEX IF NOT EXISTS idx_sim_positions_tenant_time
    ON sim_positions(tenant_id, observed_at DESC);
CREATE INDEX IF NOT EXISTS idx_sim_positions_vehicle_time
    ON sim_positions(vehicle_id, observed_at DESC) WHERE vehicle_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS vehicle_sim_latest_positions (
    vehicle_id  TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id   TEXT NOT NULL,
    device_id   TEXT REFERENCES sim_tracking_devices(id) ON DELETE SET NULL,
    source      TEXT NOT NULL CHECK (source IN ('cell_tower','wifi','gps_fallback','network','manual')),
    latitude    REAL NOT NULL,
    longitude   REAL NOT NULL,
    accuracy_m  REAL CHECK (accuracy_m IS NULL OR accuracy_m >= 0),
    mcc         TEXT,
    mnc         TEXT,
    lac         TEXT,
    cell_id     TEXT,
    signal_dbm  INTEGER,
    observed_at DATETIME NOT NULL,
    updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_vehicle_sim_latest_tenant
    ON vehicle_sim_latest_positions(tenant_id, observed_at DESC);

ALTER TABLE telemetry_devices ADD COLUMN sim_mobile_number TEXT;
ALTER TABLE telemetry_devices ADD COLUMN sim_provider TEXT;
ALTER TABLE telemetry_devices ADD COLUMN sim_expiry_date DATE;

-- Tenant isolation triggers (00103 rule)
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sim_tracking_devices_tenant_fk_insert
BEFORE INSERT ON sim_tracking_devices
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for sim_tracking_devices.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sim_tracking_devices_tenant_fk_update
BEFORE UPDATE OF tenant_id ON sim_tracking_devices
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for sim_tracking_devices.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sim_positions_tenant_fk_insert
BEFORE INSERT ON sim_positions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for sim_positions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_sim_positions_tenant_fk_update
BEFORE UPDATE OF tenant_id ON sim_positions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for sim_positions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_sim_latest_positions_tenant_fk_insert
BEFORE INSERT ON vehicle_sim_latest_positions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_sim_latest_positions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_sim_latest_positions_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_sim_latest_positions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_sim_latest_positions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE telemetry_devices DROP COLUMN sim_expiry_date;
ALTER TABLE telemetry_devices DROP COLUMN sim_provider;
ALTER TABLE telemetry_devices DROP COLUMN sim_mobile_number;
DROP TABLE IF EXISTS vehicle_sim_latest_positions;
DROP TABLE IF EXISTS sim_positions;
DROP TABLE IF EXISTS sim_tracking_devices;
