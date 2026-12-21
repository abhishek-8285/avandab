-- +goose Up
-- 00237: TPMS per-wheel pressure/temperature ingest (idempotent by sensor +
-- observed_at), the latest-reading projection, per-tyre pressure specs, the
-- one-live-alert-IVR-call-per-number index, and the alert rule seeds that give
-- TPMS alerts a cooldown and cargo-lock tamper an escalation schedule.
--
-- TPMS frames are decoded by internal/tyre's TPMSProvider from the documented
-- JSON shape; unknown fields or out-of-range values are rejected (fail closed).

CREATE TABLE IF NOT EXISTS tpms_readings (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL,
    sensor_id     TEXT NOT NULL,
    tyre_id       TEXT REFERENCES tyres(id) ON DELETE SET NULL,
    vehicle_id    TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    axle_position TEXT NOT NULL DEFAULT '',
    pressure_kpa  REAL NOT NULL,
    temp_c        REAL NOT NULL,
    battery_pct   INTEGER CHECK (battery_pct IS NULL OR battery_pct BETWEEN 0 AND 100),
    observed_at   DATETIME NOT NULL,
    received_at   DATETIME NOT NULL DEFAULT (datetime('now'))
);

-- Idempotency key: a replayed sensor frame collides instead of duplicating.
CREATE UNIQUE INDEX IF NOT EXISTS uq_tpms_readings_sensor_time
    ON tpms_readings (tenant_id, sensor_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_tpms_readings_tyre
    ON tpms_readings (tenant_id, tyre_id, observed_at DESC);
CREATE INDEX IF NOT EXISTS idx_tpms_readings_vehicle
    ON tpms_readings (tenant_id, vehicle_id, observed_at DESC);

-- One latest row per sensor. The upsert only replaces it with a newer
-- observed_at, so an out-of-order frame never rewinds the projection.
CREATE TABLE IF NOT EXISTS tpms_latest_readings (
    tenant_id   TEXT NOT NULL,
    sensor_id   TEXT NOT NULL,
    reading_id  TEXT NOT NULL REFERENCES tpms_readings(id) ON DELETE CASCADE,
    observed_at DATETIME NOT NULL,
    updated_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (tenant_id, sensor_id)
);

-- Per-tyre pressure envelope. Satellite table (not tyres columns) per the
-- migration index width rule. sensor_id binds a wheel sensor to the tyre.
CREATE TABLE IF NOT EXISTS tyre_pressure_specs (
    tyre_id               TEXT PRIMARY KEY REFERENCES tyres(id) ON DELETE CASCADE,
    tenant_id             TEXT NOT NULL,
    sensor_id             TEXT,
    recommended_kpa       REAL NOT NULL DEFAULT 690,
    min_kpa               REAL,
    max_temp_c            REAL NOT NULL DEFAULT 80,
    offline_after_seconds INTEGER NOT NULL DEFAULT 86400 CHECK (offline_after_seconds > 0),
    created_at            DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at            DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_tyre_pressure_specs_sensor
    ON tyre_pressure_specs (tenant_id, sensor_id)
    WHERE sensor_id IS NOT NULL AND sensor_id != '';
CREATE INDEX IF NOT EXISTS idx_tyre_pressure_specs_tenant
    ON tyre_pressure_specs (tenant_id);

-- One live alert IVR call per (alert, number). Different numbers for the same
-- alert stay independent; terminal statuses release the slot.
CREATE UNIQUE INDEX IF NOT EXISTS uq_call_jobs_alert_phone_live
    ON call_jobs (tenant_id, alert_id, recipient_phone)
    WHERE purpose = 'alert_ivr' AND alert_id IS NOT NULL AND recipient_phone != ''
      AND status IN ('queued','dialing','in_progress');

-- TPMS rules carry their own cooldown so a flapping sensor cannot storm the
-- inbox; cargo-lock tamper gets the escalation schedule the automatic IVR
-- hook reads its recipients from.
INSERT OR IGNORE INTO alert_rules (id, source, alert_type, name, severity,
    cooldown_seconds, storm_window_seconds, storm_batch_min, channel_routing, escalation_schedule) VALUES
 ('rule_tpms_low_pressure', 'telemetry', 'tpms_low_pressure', 'TPMS Low Tyre Pressure', 'warning',
  1800, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":600,"target_role":"dispatcher","channel":"in_app"}]'),
 ('rule_tpms_rapid_leak', 'telemetry', 'tpms_rapid_leak', 'TPMS Rapid Pressure Loss', 'critical',
  900, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":60,"target_role":"dispatcher","channel":"in_app"},{"after_seconds":300,"target_role":"admin","channel":"in_app"}]'),
 ('rule_tpms_high_temp', 'telemetry', 'tpms_high_temp', 'TPMS High Tyre Temperature', 'critical',
  900, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":60,"target_role":"dispatcher","channel":"in_app"},{"after_seconds":300,"target_role":"admin","channel":"in_app"}]'),
 ('rule_tpms_sensor_offline', 'telemetry', 'tpms_sensor_offline', 'TPMS Sensor Offline', 'warning',
  3600, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":900,"target_role":"dispatcher","channel":"in_app"}]'),
 ('rule_cargo_lock_tamper', 'telemetry', 'cargo_lock_tamper', 'Cargo Lock Tamper', 'critical',
  300, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":60,"target_role":"dispatcher","channel":"in_app"},{"after_seconds":300,"target_role":"admin","channel":"in_app"}]');

-- Tenant isolation triggers (Spec 00103 rule), matching 00171/00225.
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_tpms_readings_tenant_fk_insert
BEFORE INSERT ON tpms_readings
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for tpms_readings.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_tpms_readings_tenant_fk_update
BEFORE UPDATE OF tenant_id ON tpms_readings
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for tpms_readings.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_tyre_pressure_specs_tenant_fk_insert
BEFORE INSERT ON tyre_pressure_specs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for tyre_pressure_specs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_tyre_pressure_specs_tenant_fk_update
BEFORE UPDATE OF tenant_id ON tyre_pressure_specs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for tyre_pressure_specs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DELETE FROM alert_rules WHERE id IN (
  'rule_tpms_low_pressure', 'rule_tpms_rapid_leak', 'rule_tpms_high_temp',
  'rule_tpms_sensor_offline', 'rule_cargo_lock_tamper');
DROP INDEX IF EXISTS uq_call_jobs_alert_phone_live;
DROP TRIGGER IF EXISTS trg_tyre_pressure_specs_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_tyre_pressure_specs_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_tpms_readings_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_tpms_readings_tenant_fk_insert;
DROP TABLE IF EXISTS tyre_pressure_specs;
DROP TABLE IF EXISTS tpms_latest_readings;
DROP TABLE IF EXISTS tpms_readings;
