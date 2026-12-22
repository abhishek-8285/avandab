-- +goose Up
-- 00196 - Low-fuel threshold alerts.
-- One latched state row per vehicle (hysteresis + debounce, so sloshing never
-- storms the inbox) and an immutable transition ledger. The alerts inbox stays
-- the canonical ack/resolve store; rule config lives in alert_rules/rule_overrides.

CREATE TABLE IF NOT EXISTS low_fuel_alert_states (
    vehicle_id         TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id          TEXT NOT NULL,
    state              TEXT NOT NULL DEFAULT 'normal' CHECK (state IN ('normal','warning')),
    smoothed_level_pct REAL CHECK (smoothed_level_pct IS NULL OR smoothed_level_pct BETWEEN 0 AND 100),
    last_level_pct     REAL CHECK (last_level_pct IS NULL OR last_level_pct BETWEEN 0 AND 100),
    last_level_raw     REAL,
    level_unit         TEXT CHECK (level_unit IN ('percent','litres')),
    consecutive_below  INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_below >= 0),
    consecutive_above  INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_above >= 0),
    below_since        DATETIME,
    active_alert_id    TEXT UNIQUE REFERENCES alerts(id) ON DELETE SET NULL,
    last_evaluated_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at         DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS low_fuel_alert_events (
    id                   TEXT PRIMARY KEY,
    tenant_id            TEXT NOT NULL,
    vehicle_id           TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    alert_id             TEXT REFERENCES alerts(id) ON DELETE SET NULL,
    driver_id            TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    trip_id              TEXT REFERENCES trips(id) ON DELETE SET NULL,
    event_type           TEXT NOT NULL CHECK (event_type IN ('raised','cleared','suppressed','sensor_fault','threshold_changed')),
    fuel_level_pct       REAL CHECK (fuel_level_pct IS NULL OR fuel_level_pct BETWEEN 0 AND 100),
    smoothed_level_pct   REAL CHECK (smoothed_level_pct IS NULL OR smoothed_level_pct BETWEEN 0 AND 100),
    threshold_pct        REAL NOT NULL CHECK (threshold_pct BETWEEN 0 AND 100),
    rearm_pct            REAL CHECK (rearm_pct IS NULL OR rearm_pct BETWEEN 0 AND 100),
    tank_capacity_litres REAL CHECK (tank_capacity_litres IS NULL OR tank_capacity_litres > 0),
    estimated_litres     REAL CHECK (estimated_litres IS NULL OR estimated_litres >= 0),
    source               TEXT NOT NULL DEFAULT 'telemetry' CHECK (source IN ('telemetry','manual','backfill')),
    latitude             REAL,
    longitude            REAL,
    details              TEXT NOT NULL DEFAULT '{}',
    occurred_at          DATETIME NOT NULL,
    created_at           DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_low_fuel_state_active
    ON low_fuel_alert_states (tenant_id, state) WHERE state = 'warning';
CREATE INDEX IF NOT EXISTS idx_low_fuel_state_sweep
    ON low_fuel_alert_states (state, last_evaluated_at);
CREATE INDEX IF NOT EXISTS idx_low_fuel_events_tenant_time
    ON low_fuel_alert_events (tenant_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_low_fuel_events_vehicle_time
    ON low_fuel_alert_events (vehicle_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_low_fuel_events_alert
    ON low_fuel_alert_events (alert_id);

ALTER TABLE alert_rules ADD COLUMN rearm_threshold REAL;
ALTER TABLE alert_rules ADD COLUMN debounce_samples INTEGER NOT NULL DEFAULT 3;
ALTER TABLE rule_overrides ADD COLUMN tenant_id TEXT;
ALTER TABLE rule_overrides ADD COLUMN entity_type TEXT NOT NULL DEFAULT 'vehicle';
ALTER TABLE rule_overrides ADD COLUMN rearm_threshold REAL;
ALTER TABLE rule_overrides ADD COLUMN debounce_samples INTEGER;
ALTER TABLE rule_overrides ADD COLUMN recipients TEXT;
CREATE INDEX IF NOT EXISTS idx_rule_overrides_scope
    ON rule_overrides (rule_id, tenant_id, entity_type, entity_id);

-- Rule seed: warn at 20%, re-arm only after 25%, 3 debounce samples, 30 min
-- cooldown, 5 min storm window. Recipients/overrides come from rule_overrides.
INSERT OR IGNORE INTO alert_rules (
  id, source, alert_type, name, severity, threshold, threshold_unit,
  cooldown_seconds, storm_window_seconds, storm_batch_min,
  channel_routing, escalation_schedule, rearm_threshold, debounce_samples
) VALUES (
  'rule_low_fuel','fuel','low_fuel','Low Fuel Level','warning',20.0,'percent',
  1800,300,3,
  '{"in_app":true}',
  '[{"after_seconds":300,"target_role":"dispatcher","channel":"in_app"},{"after_seconds":900,"target_role":"admin","channel":"in_app"}]',
  25.0,3
);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_low_fuel_alert_states_tenant_fk_insert
BEFORE INSERT ON low_fuel_alert_states
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for low_fuel_alert_states.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_low_fuel_alert_states_tenant_fk_update
BEFORE UPDATE OF tenant_id ON low_fuel_alert_states
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for low_fuel_alert_states.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_low_fuel_alert_events_tenant_fk_insert
BEFORE INSERT ON low_fuel_alert_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for low_fuel_alert_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_low_fuel_alert_events_tenant_fk_update
BEFORE UPDATE OF tenant_id ON low_fuel_alert_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for low_fuel_alert_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DELETE FROM alert_rules WHERE id = 'rule_low_fuel';
DROP INDEX IF EXISTS idx_rule_overrides_scope;
ALTER TABLE rule_overrides DROP COLUMN recipients;
ALTER TABLE rule_overrides DROP COLUMN debounce_samples;
ALTER TABLE rule_overrides DROP COLUMN rearm_threshold;
ALTER TABLE rule_overrides DROP COLUMN entity_type;
ALTER TABLE rule_overrides DROP COLUMN tenant_id;
ALTER TABLE alert_rules DROP COLUMN debounce_samples;
ALTER TABLE alert_rules DROP COLUMN rearm_threshold;
DROP TABLE IF EXISTS low_fuel_alert_events;
DROP TABLE IF EXISTS low_fuel_alert_states;
