-- PG port of 00237_tpms_pressure_ingest_alert_ivr.sql
-- +goose Up
-- TPMS per-wheel readings, latest projection, pressure specs, one live alert
-- IVR call per number, and the TPMS/cargo-lock alert rule seeds.

CREATE TABLE IF NOT EXISTS tpms_readings (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
    sensor_id     TEXT NOT NULL,
    tyre_id       TEXT REFERENCES tyres(id) ON DELETE SET NULL,
    vehicle_id    TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    axle_position TEXT NOT NULL DEFAULT '',
    pressure_kpa  DOUBLE PRECISION NOT NULL,
    temp_c        DOUBLE PRECISION NOT NULL,
    battery_pct   INTEGER CHECK (battery_pct IS NULL OR battery_pct BETWEEN 0 AND 100),
    observed_at   TIMESTAMPTZ NOT NULL,
    received_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_tpms_readings_sensor_time
    ON tpms_readings (tenant_id, sensor_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_tpms_readings_tyre
    ON tpms_readings (tenant_id, tyre_id, observed_at DESC);
CREATE INDEX IF NOT EXISTS idx_tpms_readings_vehicle
    ON tpms_readings (tenant_id, vehicle_id, observed_at DESC);

CREATE TABLE IF NOT EXISTS tpms_latest_readings (
    tenant_id   TEXT NOT NULL REFERENCES tenants(id),
    sensor_id   TEXT NOT NULL,
    reading_id  TEXT NOT NULL REFERENCES tpms_readings(id) ON DELETE CASCADE,
    observed_at TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (tenant_id, sensor_id)
);

CREATE TABLE IF NOT EXISTS tyre_pressure_specs (
    tyre_id               TEXT PRIMARY KEY REFERENCES tyres(id) ON DELETE CASCADE,
    tenant_id             TEXT NOT NULL REFERENCES tenants(id),
    sensor_id             TEXT,
    recommended_kpa       DOUBLE PRECISION NOT NULL DEFAULT 690,
    min_kpa               DOUBLE PRECISION,
    max_temp_c            DOUBLE PRECISION NOT NULL DEFAULT 80,
    offline_after_seconds INTEGER NOT NULL DEFAULT 86400 CHECK (offline_after_seconds > 0),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_tyre_pressure_specs_sensor
    ON tyre_pressure_specs (tenant_id, sensor_id)
    WHERE sensor_id IS NOT NULL AND sensor_id != '';
CREATE INDEX IF NOT EXISTS idx_tyre_pressure_specs_tenant
    ON tyre_pressure_specs (tenant_id);

CREATE UNIQUE INDEX IF NOT EXISTS uq_call_jobs_alert_phone_live
    ON call_jobs (tenant_id, alert_id, recipient_phone)
    WHERE purpose = 'alert_ivr' AND alert_id IS NOT NULL AND recipient_phone != ''
      AND status IN ('queued','dialing','in_progress');

INSERT INTO alert_rules (id, source, alert_type, name, severity,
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
  '[{"after_seconds":60,"target_role":"dispatcher","channel":"in_app"},{"after_seconds":300,"target_role":"admin","channel":"in_app"}]')
ON CONFLICT (id) DO NOTHING;

-- +goose Down
DELETE FROM alert_rules WHERE id IN (
  'rule_tpms_low_pressure', 'rule_tpms_rapid_leak', 'rule_tpms_high_temp',
  'rule_tpms_sensor_offline', 'rule_cargo_lock_tamper');
DROP INDEX IF EXISTS uq_call_jobs_alert_phone_live;
DROP TABLE IF EXISTS tyre_pressure_specs;
DROP TABLE IF EXISTS tpms_latest_readings;
DROP TABLE IF EXISTS tpms_readings;
