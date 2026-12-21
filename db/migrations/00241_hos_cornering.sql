-- +goose Up
-- 00241: hours-of-service duty records + violations, and the harsh_cornering
-- driver behaviour event type consumed by the scorecard.

CREATE TABLE IF NOT EXISTS driver_duty_records (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL,
    driver_id   TEXT NOT NULL,
    status      TEXT NOT NULL CHECK (status IN ('off_duty','sleeper','driving','on_duty_not_driving')),
    source      TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual','app','telematics')),
    started_at  DATETIME NOT NULL,
    location    TEXT NOT NULL DEFAULT '',
    note        TEXT NOT NULL DEFAULT '',
    created_by  TEXT NOT NULL DEFAULT '',
    created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (driver_id) REFERENCES drivers(id)
);
CREATE INDEX IF NOT EXISTS idx_duty_records_driver
    ON driver_duty_records (tenant_id, driver_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_duty_records_tenant_time
    ON driver_duty_records (tenant_id, started_at DESC);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_duty_records_tenant_fk_insert
BEFORE INSERT ON driver_duty_records
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'driver_duty_records.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_duty_records_tenant_fk_update
BEFORE UPDATE OF tenant_id ON driver_duty_records
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'driver_duty_records.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

CREATE TABLE IF NOT EXISTS hos_violations (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    driver_id    TEXT NOT NULL,
    rule         TEXT NOT NULL,
    severity     TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('low','medium','high')),
    detail       TEXT NOT NULL DEFAULT '',
    window_start DATETIME NOT NULL,
    window_end   DATETIME NOT NULL,
    detected_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    status       TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','acknowledged','resolved')),
    dedupe_key   TEXT NOT NULL,
    FOREIGN KEY (driver_id) REFERENCES drivers(id)
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_hos_violations_dedupe
    ON hos_violations (tenant_id, dedupe_key);
CREATE INDEX IF NOT EXISTS idx_hos_violations_driver
    ON hos_violations (tenant_id, driver_id, detected_at DESC);
CREATE INDEX IF NOT EXISTS idx_hos_violations_status
    ON hos_violations (tenant_id, status, detected_at DESC);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_hos_violations_tenant_fk_insert
BEFORE INSERT ON hos_violations
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'hos_violations.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_hos_violations_tenant_fk_update
BEFORE UPDATE OF tenant_id ON hos_violations
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'hos_violations.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- Widen driver_behaviour_events.event_type with 'harsh_cornering'. SQLite
-- cannot alter a CHECK, so the table is rebuilt (same pattern as 00059).
PRAGMA foreign_keys = OFF;

CREATE TABLE driver_behaviour_events_new (
    id          TEXT PRIMARY KEY,
    driver_id   TEXT NOT NULL,
    trip_id     TEXT,
    vehicle_id  TEXT,
    event_type  TEXT NOT NULL CHECK (event_type IN
                  ('speeding','harsh_braking','harsh_accel','idling','night_driving',
                   'harsh_cornering','fuel_theft_suspicion','odometer_rollback')),
    severity    TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('low','medium','high')),
    weight      REAL NOT NULL DEFAULT 1.0,
    metadata    TEXT NOT NULL DEFAULT '{}',
    occurred_at DATETIME NOT NULL,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (driver_id) REFERENCES drivers(id),
    FOREIGN KEY (trip_id) REFERENCES trips(id),
    FOREIGN KEY (vehicle_id) REFERENCES vehicles(id)
);
INSERT INTO driver_behaviour_events_new
    (id, driver_id, trip_id, vehicle_id, event_type, severity, weight, metadata, occurred_at, created_at)
    SELECT id, driver_id, trip_id, vehicle_id, event_type, severity, weight, metadata, occurred_at, created_at
    FROM driver_behaviour_events;
DROP TABLE driver_behaviour_events;
ALTER TABLE driver_behaviour_events_new RENAME TO driver_behaviour_events;
CREATE INDEX IF NOT EXISTS idx_dbe_driver_time ON driver_behaviour_events(driver_id, occurred_at);

PRAGMA foreign_keys = ON;

-- +goose Down
DELETE FROM driver_behaviour_events WHERE event_type = 'harsh_cornering';

PRAGMA foreign_keys = OFF;
CREATE TABLE driver_behaviour_events_old (
    id          TEXT PRIMARY KEY,
    driver_id   TEXT NOT NULL,
    trip_id     TEXT,
    vehicle_id  TEXT,
    event_type  TEXT NOT NULL CHECK (event_type IN
                  ('speeding','harsh_braking','harsh_accel','idling','night_driving',
                   'fuel_theft_suspicion','odometer_rollback')),
    severity    TEXT NOT NULL DEFAULT 'medium' CHECK (severity IN ('low','medium','high')),
    weight      REAL NOT NULL DEFAULT 1.0,
    metadata    TEXT NOT NULL DEFAULT '{}',
    occurred_at DATETIME NOT NULL,
    created_at  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (driver_id) REFERENCES drivers(id),
    FOREIGN KEY (trip_id) REFERENCES trips(id),
    FOREIGN KEY (vehicle_id) REFERENCES vehicles(id)
);
INSERT INTO driver_behaviour_events_old
    (id, driver_id, trip_id, vehicle_id, event_type, severity, weight, metadata, occurred_at, created_at)
    SELECT id, driver_id, trip_id, vehicle_id, event_type, severity, weight, metadata, occurred_at, created_at
    FROM driver_behaviour_events;
DROP TABLE driver_behaviour_events;
ALTER TABLE driver_behaviour_events_old RENAME TO driver_behaviour_events;
CREATE INDEX IF NOT EXISTS idx_dbe_driver_time ON driver_behaviour_events(driver_id, occurred_at);
PRAGMA foreign_keys = ON;

DROP TRIGGER IF EXISTS trg_hos_violations_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_hos_violations_tenant_fk_insert;
DROP INDEX IF EXISTS idx_hos_violations_status;
DROP INDEX IF EXISTS idx_hos_violations_driver;
DROP INDEX IF EXISTS uq_hos_violations_dedupe;
DROP TABLE IF EXISTS hos_violations;
DROP TRIGGER IF EXISTS trg_duty_records_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_duty_records_tenant_fk_insert;
DROP INDEX IF EXISTS idx_duty_records_tenant_time;
DROP INDEX IF EXISTS idx_duty_records_driver;
DROP TABLE IF EXISTS driver_duty_records;
