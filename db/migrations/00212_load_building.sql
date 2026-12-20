-- +goose Up
-- 00212 - Load building: one plan per loading operation, one row per placed
-- handling unit. Bay dimensions are snapshotted on the plan because the
-- physical bay can be reconfigured after a plan is dispatched.

CREATE TABLE IF NOT EXISTS load_plans (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL,
    plan_number        TEXT NOT NULL,
    status             TEXT NOT NULL DEFAULT 'DRAFT'
                       CHECK (status IN ('DRAFT','PLANNING','PLANNED','DISPATCHED','IN_TRANSIT','COMPLETED','CANCELLED')),
    facility_id        TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    bay_code           TEXT NOT NULL DEFAULT '',
    bay_length_mm      REAL CHECK (bay_length_mm IS NULL OR bay_length_mm > 0),
    bay_width_mm       REAL CHECK (bay_width_mm IS NULL OR bay_width_mm > 0),
    bay_height_mm      REAL CHECK (bay_height_mm IS NULL OR bay_height_mm > 0),
    max_payload_kg     REAL CHECK (max_payload_kg IS NULL OR max_payload_kg > 0),
    payload_weight_kg  REAL NOT NULL DEFAULT 0 CHECK (payload_weight_kg >= 0),
    payload_volume_m3  REAL NOT NULL DEFAULT 0 CHECK (payload_volume_m3 >= 0),
    utilization_pct    REAL NOT NULL DEFAULT 0 CHECK (utilization_pct BETWEEN 0 AND 100),
    trip_id            TEXT REFERENCES trips(id) ON DELETE SET NULL,
    vehicle_id         TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    notes              TEXT NOT NULL DEFAULT '',
    created_by         TEXT REFERENCES users(id) ON DELETE SET NULL,
    planned_at         DATETIME,
    dispatched_at      DATETIME,
    created_at         DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at         DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, plan_number)
);

CREATE INDEX IF NOT EXISTS idx_load_plans_tenant_status
    ON load_plans(tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_load_plans_trip
    ON load_plans(tenant_id, trip_id) WHERE trip_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_load_plans_vehicle
    ON load_plans(tenant_id, vehicle_id) WHERE vehicle_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS load_plan_items (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL,
    load_plan_id        TEXT NOT NULL REFERENCES load_plans(id) ON DELETE CASCADE,
    handling_unit_code  TEXT NOT NULL DEFAULT '',
    source_type         TEXT NOT NULL DEFAULT 'MANUAL' CHECK (source_type IN ('BOOKING','STO','MANUAL')),
    source_booking_id   TEXT REFERENCES bookings(id) ON DELETE SET NULL,
    source_sto_id       TEXT REFERENCES stock_transfer_orders(id) ON DELETE SET NULL,
    material_code       TEXT NOT NULL DEFAULT '',
    description         TEXT NOT NULL DEFAULT '',
    length_mm           REAL NOT NULL DEFAULT 0 CHECK (length_mm >= 0),
    width_mm            REAL NOT NULL DEFAULT 0 CHECK (width_mm >= 0),
    height_mm           REAL NOT NULL DEFAULT 0 CHECK (height_mm >= 0),
    weight_kg           REAL NOT NULL DEFAULT 0 CHECK (weight_kg >= 0),
    position_x_mm       REAL NOT NULL DEFAULT 0,
    position_y_mm       REAL NOT NULL DEFAULT 0,
    position_z_mm       REAL NOT NULL DEFAULT 0,
    rotation_deg        INTEGER NOT NULL DEFAULT 0 CHECK (rotation_deg >= 0 AND rotation_deg < 360),
    stack_level         INTEGER NOT NULL DEFAULT 0 CHECK (stack_level >= 0),
    unload_sequence     INTEGER NOT NULL DEFAULT 0 CHECK (unload_sequence >= 0),
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (source_booking_id IS NULL OR source_sto_id IS NULL)
);

CREATE INDEX IF NOT EXISTS idx_load_plan_items_plan
    ON load_plan_items(load_plan_id, unload_sequence);
CREATE INDEX IF NOT EXISTS idx_load_plan_items_tenant
    ON load_plan_items(tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_load_plan_items_booking
    ON load_plan_items(source_booking_id) WHERE source_booking_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_load_plan_items_sto
    ON load_plan_items(source_sto_id) WHERE source_sto_id IS NOT NULL;

-- Cargo envelope / payload rating used by the planner to reject a plan early.
-- Satellite table: vehicles is at its 62-column hard ceiling.
CREATE TABLE IF NOT EXISTS vehicle_load_profiles (
    vehicle_id          TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id           TEXT NOT NULL,
    cargo_length_mm     INTEGER CHECK (cargo_length_mm IS NULL OR cargo_length_mm > 0),
    cargo_width_mm      INTEGER CHECK (cargo_width_mm IS NULL OR cargo_width_mm > 0),
    cargo_height_mm     INTEGER CHECK (cargo_height_mm IS NULL OR cargo_height_mm > 0),
    payload_capacity_kg REAL CHECK (payload_capacity_kg IS NULL OR payload_capacity_kg >= 0),
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at          DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_vehicle_load_profiles_tenant
    ON vehicle_load_profiles(tenant_id);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_load_plans_tenant_fk_insert
BEFORE INSERT ON load_plans
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for load_plans.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_load_plans_tenant_fk_update
BEFORE UPDATE OF tenant_id ON load_plans
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for load_plans.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_load_plan_items_tenant_fk_insert
BEFORE INSERT ON load_plan_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for load_plan_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_load_plan_items_tenant_fk_update
BEFORE UPDATE OF tenant_id ON load_plan_items
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for load_plan_items.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_load_profiles_tenant_fk_insert
BEFORE INSERT ON vehicle_load_profiles
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_load_profiles.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_load_profiles_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_load_profiles
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_load_profiles.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_vehicle_load_profiles_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_vehicle_load_profiles_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_load_plan_items_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_load_plan_items_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_load_plans_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_load_plans_tenant_fk_insert;

DROP INDEX IF EXISTS idx_vehicle_load_profiles_tenant;
DROP INDEX IF EXISTS idx_load_plan_items_sto;
DROP INDEX IF EXISTS idx_load_plan_items_booking;
DROP INDEX IF EXISTS idx_load_plan_items_tenant;
DROP INDEX IF EXISTS idx_load_plan_items_plan;
DROP INDEX IF EXISTS idx_load_plans_vehicle;
DROP INDEX IF EXISTS idx_load_plans_trip;
DROP INDEX IF EXISTS idx_load_plans_tenant_status;

DROP TABLE IF EXISTS vehicle_load_profiles;
DROP TABLE IF EXISTS load_plan_items;
DROP TABLE IF EXISTS load_plans;
