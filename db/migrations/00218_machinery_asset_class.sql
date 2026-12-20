-- +goose Up
-- 00218 - Machinery asset class.
-- Equipment site postings and engine runtime sessions, plus hour-based
-- maintenance counters that mirror the existing km-based columns. The partial
-- unique index allows only one open session per machine.

CREATE TABLE IF NOT EXISTS equipment_site_assignments (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL,
    machine_id  TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    facility_id TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    site_label  TEXT NOT NULL DEFAULT '',
    active_from DATETIME NOT NULL DEFAULT (datetime('now')),
    active_to   DATETIME,
    assigned_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    notes       TEXT NOT NULL DEFAULT '',
    created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (active_to IS NULL OR active_to >= active_from)
);

CREATE INDEX IF NOT EXISTS idx_equipment_site_assignments_tenant_machine
    ON equipment_site_assignments(tenant_id, machine_id, active_from DESC);
CREATE INDEX IF NOT EXISTS idx_equipment_site_assignments_facility
    ON equipment_site_assignments(facility_id) WHERE facility_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS engine_runtime_sessions (
    id                   TEXT PRIMARY KEY,
    tenant_id            TEXT NOT NULL,
    machine_id           TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    driver_id            TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    facility_id          TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    engine_on_at         DATETIME NOT NULL,
    engine_off_at        DATETIME,
    engine_hours         REAL NOT NULL DEFAULT 0 CHECK (engine_hours >= 0),
    idle_hours           REAL NOT NULL DEFAULT 0 CHECK (idle_hours >= 0),
    fuel_consumed_litres REAL NOT NULL DEFAULT 0 CHECK (fuel_consumed_litres >= 0),
    source               TEXT NOT NULL DEFAULT 'telemetry' CHECK (source IN ('telemetry','manual','backfill')),
    created_at           DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at           DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (engine_off_at IS NULL OR engine_off_at >= engine_on_at),
    CHECK (idle_hours <= engine_hours)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_engine_runtime_open_machine
    ON engine_runtime_sessions(machine_id) WHERE engine_off_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_engine_runtime_tenant_machine_time
    ON engine_runtime_sessions(tenant_id, machine_id, engine_on_at DESC);
CREATE INDEX IF NOT EXISTS idx_engine_runtime_driver_time
    ON engine_runtime_sessions(driver_id, engine_on_at DESC) WHERE driver_id IS NOT NULL;

ALTER TABLE vehicle_ops_profiles ADD COLUMN engine_hours REAL NOT NULL DEFAULT 0;

ALTER TABLE maintenance_plans ADD COLUMN cycle_interval_hours REAL;
ALTER TABLE maintenance_plans ADD COLUMN last_scheduled_hours REAL;
ALTER TABLE maintenance_plans ADD COLUMN next_due_hours REAL;

ALTER TABLE maintenance_schedules ADD COLUMN interval_hours REAL;
ALTER TABLE maintenance_schedules ADD COLUMN last_done_hours REAL;
ALTER TABLE maintenance_schedules ADD COLUMN due_hours REAL;

ALTER TABLE maintenance_records ADD COLUMN engine_hours REAL;
ALTER TABLE work_orders ADD COLUMN due_hours REAL;
ALTER TABLE fuel_issues ADD COLUMN engine_hours REAL;

-- Tenant isolation triggers (00103 rule)
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_equipment_site_assignments_tenant_fk_insert
BEFORE INSERT ON equipment_site_assignments
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for equipment_site_assignments.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_equipment_site_assignments_tenant_fk_update
BEFORE UPDATE OF tenant_id ON equipment_site_assignments
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for equipment_site_assignments.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_engine_runtime_sessions_tenant_fk_insert
BEFORE INSERT ON engine_runtime_sessions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for engine_runtime_sessions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_engine_runtime_sessions_tenant_fk_update
BEFORE UPDATE OF tenant_id ON engine_runtime_sessions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for engine_runtime_sessions.tenant_id') END;
END;
-- +goose StatementEnd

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
