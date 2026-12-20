-- +goose Up
-- PG port of 00218_machinery_asset_class.sql
-- Machinery asset class: equipment site postings, engine runtime sessions and
-- hour-based maintenance counters.

CREATE TABLE IF NOT EXISTS equipment_site_assignments (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL REFERENCES tenants(id),
    machine_id  TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    facility_id TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    site_label  TEXT NOT NULL DEFAULT '',
    active_from TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    active_to   TIMESTAMPTZ,
    assigned_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    notes       TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (active_to IS NULL OR active_to >= active_from)
);

CREATE INDEX IF NOT EXISTS idx_equipment_site_assignments_tenant_machine
    ON equipment_site_assignments(tenant_id, machine_id, active_from DESC);
CREATE INDEX IF NOT EXISTS idx_equipment_site_assignments_facility
    ON equipment_site_assignments(facility_id) WHERE facility_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS engine_runtime_sessions (
    id                   TEXT PRIMARY KEY,
    tenant_id            TEXT NOT NULL REFERENCES tenants(id),
    machine_id           TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    driver_id            TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    facility_id          TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    engine_on_at         TIMESTAMPTZ NOT NULL,
    engine_off_at        TIMESTAMPTZ,
    engine_hours         DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (engine_hours >= 0),
    idle_hours           DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (idle_hours >= 0),
    fuel_consumed_litres DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (fuel_consumed_litres >= 0),
    source               TEXT NOT NULL DEFAULT 'telemetry' CHECK (source IN ('telemetry','manual','backfill')),
    created_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (engine_off_at IS NULL OR engine_off_at >= engine_on_at),
    CHECK (idle_hours <= engine_hours)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_engine_runtime_open_machine
    ON engine_runtime_sessions(machine_id) WHERE engine_off_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_engine_runtime_tenant_machine_time
    ON engine_runtime_sessions(tenant_id, machine_id, engine_on_at DESC);
CREATE INDEX IF NOT EXISTS idx_engine_runtime_driver_time
    ON engine_runtime_sessions(driver_id, engine_on_at DESC) WHERE driver_id IS NOT NULL;

ALTER TABLE vehicle_ops_profiles ADD COLUMN engine_hours DOUBLE PRECISION NOT NULL DEFAULT 0;

ALTER TABLE maintenance_plans ADD COLUMN cycle_interval_hours DOUBLE PRECISION;
ALTER TABLE maintenance_plans ADD COLUMN last_scheduled_hours DOUBLE PRECISION;
ALTER TABLE maintenance_plans ADD COLUMN next_due_hours DOUBLE PRECISION;

ALTER TABLE maintenance_schedules ADD COLUMN interval_hours DOUBLE PRECISION;
ALTER TABLE maintenance_schedules ADD COLUMN last_done_hours DOUBLE PRECISION;
ALTER TABLE maintenance_schedules ADD COLUMN due_hours DOUBLE PRECISION;

ALTER TABLE maintenance_records ADD COLUMN engine_hours DOUBLE PRECISION;
ALTER TABLE work_orders ADD COLUMN due_hours DOUBLE PRECISION;
ALTER TABLE fuel_issues ADD COLUMN engine_hours DOUBLE PRECISION;

-- +goose Down
ALTER TABLE fuel_issues DROP COLUMN engine_hours;
ALTER TABLE work_orders DROP COLUMN due_hours;
ALTER TABLE maintenance_records DROP COLUMN engine_hours;
ALTER TABLE maintenance_schedules DROP COLUMN due_hours;
ALTER TABLE maintenance_schedules DROP COLUMN last_done_hours;
ALTER TABLE maintenance_schedules DROP COLUMN interval_hours;
ALTER TABLE maintenance_plans DROP COLUMN next_due_hours;
ALTER TABLE maintenance_plans DROP COLUMN last_scheduled_hours;
ALTER TABLE maintenance_plans DROP COLUMN cycle_interval_hours;
ALTER TABLE vehicle_ops_profiles DROP COLUMN engine_hours;
DROP TABLE IF EXISTS engine_runtime_sessions;
DROP TABLE IF EXISTS equipment_site_assignments;
