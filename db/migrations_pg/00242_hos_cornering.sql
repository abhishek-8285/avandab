-- PG port of 00242_hos_cornering.sql
-- +goose Up
-- HOS duty records + violations, and the harsh_cornering behaviour event type.

CREATE TABLE IF NOT EXISTS driver_duty_records (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL REFERENCES tenants(id),
    driver_id   TEXT NOT NULL REFERENCES drivers(id),
    status      TEXT NOT NULL CHECK (status IN ('off_duty','sleeper','driving','on_duty_not_driving')),
    source      TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual','app','telematics')),
    started_at  TIMESTAMPTZ NOT NULL,
    location    TEXT NOT NULL DEFAULT '',
    note        TEXT NOT NULL DEFAULT '',
    created_by  TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_duty_records_driver
    ON driver_duty_records (tenant_id, driver_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_duty_records_tenant_time
    ON driver_duty_records (tenant_id, started_at DESC);

CREATE TABLE IF NOT EXISTS hos_violations (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    driver_id    TEXT NOT NULL REFERENCES drivers(id),
    rule         TEXT NOT NULL,
    severity     TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('low','medium','high')),
    detail       TEXT NOT NULL DEFAULT '',
    window_start TIMESTAMPTZ NOT NULL,
    window_end   TIMESTAMPTZ NOT NULL,
    detected_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    status       TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','acknowledged','resolved')),
    dedupe_key   TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_hos_violations_dedupe
    ON hos_violations (tenant_id, dedupe_key);
CREATE INDEX IF NOT EXISTS idx_hos_violations_driver
    ON hos_violations (tenant_id, driver_id, detected_at DESC);
CREATE INDEX IF NOT EXISTS idx_hos_violations_status
    ON hos_violations (tenant_id, status, detected_at DESC);

ALTER TABLE driver_behaviour_events
    DROP CONSTRAINT IF EXISTS driver_behaviour_events_event_type_check;
ALTER TABLE driver_behaviour_events
    ADD CONSTRAINT driver_behaviour_events_event_type_check CHECK (event_type IN
        ('speeding','harsh_braking','harsh_accel','idling','night_driving',
         'harsh_cornering','fuel_theft_suspicion','odometer_rollback'));

-- +goose Down
DELETE FROM driver_behaviour_events WHERE event_type = 'harsh_cornering';
ALTER TABLE driver_behaviour_events
    DROP CONSTRAINT IF EXISTS driver_behaviour_events_event_type_check;
ALTER TABLE driver_behaviour_events
    ADD CONSTRAINT driver_behaviour_events_event_type_check CHECK (event_type IN
        ('speeding','harsh_braking','harsh_accel','idling','night_driving',
         'fuel_theft_suspicion','odometer_rollback'));

DROP INDEX IF EXISTS idx_hos_violations_status;
DROP INDEX IF EXISTS idx_hos_violations_driver;
DROP INDEX IF EXISTS uq_hos_violations_dedupe;
DROP TABLE IF EXISTS hos_violations;
DROP INDEX IF EXISTS idx_duty_records_tenant_time;
DROP INDEX IF EXISTS idx_duty_records_driver;
DROP TABLE IF EXISTS driver_duty_records;
