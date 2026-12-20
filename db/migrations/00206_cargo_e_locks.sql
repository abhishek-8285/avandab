-- +goose Up
-- 00206 - Cargo e-locks.
-- Lock inventory bound to a vehicle (or freight container reference), the
-- tamper/unlock event ledger with GPS and PIN-verified flag, and geofence
-- rules that decide whether an unlock is allowed, denied or PIN-gated.

CREATE TABLE IF NOT EXISTS cargo_lock_devices (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    serial_number    TEXT NOT NULL,
    lock_type        TEXT NOT NULL DEFAULT 'ELOCK' CHECK (lock_type IN ('ELOCK','SEAL','PADLOCK','DOOR_SENSOR')),
    vehicle_id       TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    container_ref    TEXT NOT NULL DEFAULT '',
    pin_hash         TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'UNKNOWN' CHECK (status IN ('ONLINE','OFFLINE','LOCKED','UNLOCKED','TAMPERED','UNKNOWN')),
    battery_pct      INTEGER CHECK (battery_pct IS NULL OR battery_pct BETWEEN 0 AND 100),
    firmware_version TEXT NOT NULL DEFAULT '',
    last_seen_at     DATETIME,
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, serial_number)
);

CREATE TABLE IF NOT EXISTS cargo_lock_events (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL,
    lock_id     TEXT NOT NULL REFERENCES cargo_lock_devices(id) ON DELETE CASCADE,
    vehicle_id  TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    event_type  TEXT NOT NULL CHECK (event_type IN ('LOCKED','UNLOCKED','UNLOCK_DENIED','PIN_FAILED','TAMPER_DETECTED','DOOR_OPENED','DOOR_CLOSED','BATTERY_LOW','GEOFENCE_BREACH')),
    source      TEXT NOT NULL DEFAULT 'DEVICE' CHECK (source IN ('DEVICE','DRIVER_APP','DISPATCH','AUTOMATION','GEOFENCE')),
    pin_verified INTEGER NOT NULL DEFAULT 0 CHECK (pin_verified IN (0,1)),
    latitude    REAL,
    longitude   REAL,
    geofence_id TEXT REFERENCES geofences(id) ON DELETE SET NULL,
    details     TEXT NOT NULL DEFAULT '{}',
    occurred_at DATETIME NOT NULL,
    created_at  DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE IF NOT EXISTS cargo_lock_unlock_rules (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    lock_id      TEXT NOT NULL REFERENCES cargo_lock_devices(id) ON DELETE CASCADE,
    geofence_id  TEXT NOT NULL REFERENCES geofences(id) ON DELETE CASCADE,
    action       TEXT NOT NULL DEFAULT 'REQUIRE_PIN' CHECK (action IN ('ALLOW','DENY','REQUIRE_PIN')),
    require_pin  INTEGER NOT NULL DEFAULT 1 CHECK (require_pin IN (0,1)),
    max_speed_kmh REAL CHECK (max_speed_kmh IS NULL OR max_speed_kmh >= 0),
    enabled      INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
    created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (lock_id, geofence_id)
);

CREATE INDEX IF NOT EXISTS idx_cargo_lock_devices_tenant_status
    ON cargo_lock_devices (tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_cargo_lock_devices_vehicle
    ON cargo_lock_devices (vehicle_id);
CREATE INDEX IF NOT EXISTS idx_cargo_lock_events_lock_time
    ON cargo_lock_events (lock_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_cargo_lock_events_vehicle_time
    ON cargo_lock_events (vehicle_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_cargo_lock_rules_lock
    ON cargo_lock_unlock_rules (lock_id, enabled);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_cargo_lock_devices_tenant_fk_insert
BEFORE INSERT ON cargo_lock_devices
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for cargo_lock_devices.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_cargo_lock_devices_tenant_fk_update
BEFORE UPDATE OF tenant_id ON cargo_lock_devices
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for cargo_lock_devices.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_cargo_lock_events_tenant_fk_insert
BEFORE INSERT ON cargo_lock_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for cargo_lock_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_cargo_lock_events_tenant_fk_update
BEFORE UPDATE OF tenant_id ON cargo_lock_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for cargo_lock_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_cargo_lock_unlock_rules_tenant_fk_insert
BEFORE INSERT ON cargo_lock_unlock_rules
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for cargo_lock_unlock_rules.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_cargo_lock_unlock_rules_tenant_fk_update
BEFORE UPDATE OF tenant_id ON cargo_lock_unlock_rules
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for cargo_lock_unlock_rules.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_cargo_lock_unlock_rules_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_cargo_lock_unlock_rules_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_cargo_lock_events_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_cargo_lock_events_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_cargo_lock_devices_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_cargo_lock_devices_tenant_fk_insert;

DROP INDEX IF EXISTS idx_cargo_lock_rules_lock;
DROP INDEX IF EXISTS idx_cargo_lock_events_vehicle_time;
DROP INDEX IF EXISTS idx_cargo_lock_events_lock_time;
DROP INDEX IF EXISTS idx_cargo_lock_devices_vehicle;
DROP INDEX IF EXISTS idx_cargo_lock_devices_tenant_status;

DROP TABLE IF EXISTS cargo_lock_unlock_rules;
DROP TABLE IF EXISTS cargo_lock_events;
DROP TABLE IF EXISTS cargo_lock_devices;
