-- +goose Up
-- 00214 - Yard management: slot master, gate visits, an append-only gate
-- event ledger, weighbridge tickets and slot occupancy. Occupancy is tracked
-- in yard_slot_assignments (released_at NULL = live) so the partial unique
-- indexes enforce one occupant per slot and one slot per vehicle.

CREATE TABLE IF NOT EXISTS yard_slots (
    id                    TEXT PRIMARY KEY,
    tenant_id             TEXT NOT NULL,
    facility_id           TEXT NOT NULL REFERENCES facilities(id) ON DELETE CASCADE,
    slot_code             TEXT NOT NULL,
    zone                  TEXT NOT NULL DEFAULT '',
    slot_type             TEXT NOT NULL DEFAULT 'PARKING'
                          CHECK (slot_type IN ('PARKING','LOADING','UNLOADING','STAGING','WEIGHBRIDGE','MAINTENANCE','QUARANTINE')),
    status                TEXT NOT NULL DEFAULT 'AVAILABLE'
                          CHECK (status IN ('AVAILABLE','BLOCKED','MAINTENANCE')),
    max_vehicle_length_mm REAL CHECK (max_vehicle_length_mm IS NULL OR max_vehicle_length_mm > 0),
    notes                 TEXT NOT NULL DEFAULT '',
    created_at            DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at            DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, facility_id, slot_code)
);

CREATE INDEX IF NOT EXISTS idx_yard_slots_tenant_facility
    ON yard_slots(tenant_id, facility_id, status, slot_type);

CREATE TABLE IF NOT EXISTS yard_visits (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    facility_id      TEXT NOT NULL REFERENCES facilities(id) ON DELETE CASCADE,
    vehicle_id       TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    driver_id        TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    trip_id          TEXT REFERENCES trips(id) ON DELETE SET NULL,
    booking_id       TEXT REFERENCES bookings(id) ON DELETE SET NULL,
    purpose          TEXT NOT NULL DEFAULT 'OTHER'
                     CHECK (purpose IN ('LOADING','UNLOADING','PARKING','MAINTENANCE','WEIGHING','OTHER')),
    status           TEXT NOT NULL DEFAULT 'OPEN'
                     CHECK (status IN ('OPEN','CLOSED','CANCELLED')),
    gate_pass_number TEXT NOT NULL DEFAULT '',
    entered_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    exited_at        DATETIME,
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_yard_visits_tenant_facility
    ON yard_visits(tenant_id, facility_id, status, entered_at DESC);
CREATE INDEX IF NOT EXISTS idx_yard_visits_vehicle
    ON yard_visits(vehicle_id, entered_at DESC);
CREATE INDEX IF NOT EXISTS idx_yard_visits_trip
    ON yard_visits(trip_id) WHERE trip_id IS NOT NULL;
-- A vehicle can only have one open visit at a time.
CREATE UNIQUE INDEX IF NOT EXISTS idx_yard_visits_vehicle_open
    ON yard_visits(vehicle_id) WHERE status = 'OPEN';

-- Append-only gate log: rows are never updated, corrections are new events.
CREATE TABLE IF NOT EXISTS yard_gate_events (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    facility_id      TEXT NOT NULL REFERENCES facilities(id) ON DELETE CASCADE,
    visit_id         TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    vehicle_id       TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id        TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    event_type       TEXT NOT NULL
                     CHECK (event_type IN ('ENTRY','EXIT','DENIED','MANUAL_OVERRIDE')),
    gate_code        TEXT NOT NULL DEFAULT '',
    gate_pass_number TEXT NOT NULL DEFAULT '',
    occurred_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    recorded_by      TEXT REFERENCES users(id) ON DELETE SET NULL,
    notes            TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_yard_gate_events_tenant_time
    ON yard_gate_events(tenant_id, facility_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_yard_gate_events_visit
    ON yard_gate_events(visit_id, occurred_at DESC);

CREATE TABLE IF NOT EXISTS weigh_tickets (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    facility_id     TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    visit_id        TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    vehicle_id      TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    trip_id         TEXT REFERENCES trips(id) ON DELETE SET NULL,
    ticket_number   TEXT NOT NULL,
    external_ref    TEXT,
    gross_weight_kg REAL NOT NULL CHECK (gross_weight_kg > 0),
    tare_weight_kg  REAL NOT NULL DEFAULT 0 CHECK (tare_weight_kg >= 0),
    net_weight_kg   REAL NOT NULL CHECK (net_weight_kg >= 0),
    tolerance_kg    REAL NOT NULL DEFAULT 0 CHECK (tolerance_kg >= 0),
    uom             TEXT NOT NULL DEFAULT 'KG' CHECK (uom IN ('KG','TO')),
    weighed_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    weighed_by      TEXT REFERENCES users(id) ON DELETE SET NULL,
    notes           TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, ticket_number),
    CHECK (gross_weight_kg >= tare_weight_kg),
    CHECK (ABS(net_weight_kg - (gross_weight_kg - tare_weight_kg)) <= tolerance_kg)
);

CREATE INDEX IF NOT EXISTS idx_weigh_tickets_tenant_vehicle
    ON weigh_tickets(tenant_id, vehicle_id, weighed_at DESC);
CREATE INDEX IF NOT EXISTS idx_weigh_tickets_visit
    ON weigh_tickets(visit_id, weighed_at DESC);
-- External source reference is idempotent: one ticket per ref per tenant.
CREATE UNIQUE INDEX IF NOT EXISTS idx_weigh_tickets_external_ref
    ON weigh_tickets(tenant_id, external_ref)
    WHERE external_ref IS NOT NULL AND external_ref != '';

CREATE TABLE IF NOT EXISTS yard_slot_assignments (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    slot_id      TEXT NOT NULL REFERENCES yard_slots(id) ON DELETE CASCADE,
    visit_id     TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    vehicle_id   TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    assigned_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    released_at  DATETIME,
    assigned_by  TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (released_at IS NULL OR released_at >= assigned_at)
);

CREATE INDEX IF NOT EXISTS idx_yard_slot_assignments_tenant_slot
    ON yard_slot_assignments(tenant_id, slot_id, released_at);
CREATE INDEX IF NOT EXISTS idx_yard_slot_assignments_tenant_vehicle
    ON yard_slot_assignments(tenant_id, vehicle_id, released_at);
-- Live assignment only: one occupant per slot, one slot per vehicle.
CREATE UNIQUE INDEX IF NOT EXISTS idx_yard_slot_assignments_slot_active
    ON yard_slot_assignments(slot_id) WHERE released_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_yard_slot_assignments_vehicle_active
    ON yard_slot_assignments(vehicle_id) WHERE released_at IS NULL;

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_slots_tenant_fk_insert
BEFORE INSERT ON yard_slots
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_slots.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_slots_tenant_fk_update
BEFORE UPDATE OF tenant_id ON yard_slots
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_slots.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_visits_tenant_fk_insert
BEFORE INSERT ON yard_visits
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_visits.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_visits_tenant_fk_update
BEFORE UPDATE OF tenant_id ON yard_visits
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_visits.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_gate_events_tenant_fk_insert
BEFORE INSERT ON yard_gate_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_gate_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_gate_events_tenant_fk_update
BEFORE UPDATE OF tenant_id ON yard_gate_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_gate_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_weigh_tickets_tenant_fk_insert
BEFORE INSERT ON weigh_tickets
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for weigh_tickets.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_weigh_tickets_tenant_fk_update
BEFORE UPDATE OF tenant_id ON weigh_tickets
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for weigh_tickets.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_slot_assignments_tenant_fk_insert
BEFORE INSERT ON yard_slot_assignments
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_slot_assignments.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_yard_slot_assignments_tenant_fk_update
BEFORE UPDATE OF tenant_id ON yard_slot_assignments
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for yard_slot_assignments.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_yard_slot_assignments_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_yard_slot_assignments_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_weigh_tickets_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_weigh_tickets_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_yard_gate_events_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_yard_gate_events_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_yard_visits_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_yard_visits_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_yard_slots_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_yard_slots_tenant_fk_insert;

DROP INDEX IF EXISTS idx_yard_slot_assignments_vehicle_active;
DROP INDEX IF EXISTS idx_yard_slot_assignments_slot_active;
DROP INDEX IF EXISTS idx_yard_slot_assignments_tenant_vehicle;
DROP INDEX IF EXISTS idx_yard_slot_assignments_tenant_slot;
DROP INDEX IF EXISTS idx_weigh_tickets_external_ref;
DROP INDEX IF EXISTS idx_weigh_tickets_visit;
DROP INDEX IF EXISTS idx_weigh_tickets_tenant_vehicle;
DROP INDEX IF EXISTS idx_yard_gate_events_visit;
DROP INDEX IF EXISTS idx_yard_gate_events_tenant_time;
DROP INDEX IF EXISTS idx_yard_visits_vehicle_open;
DROP INDEX IF EXISTS idx_yard_visits_trip;
DROP INDEX IF EXISTS idx_yard_visits_vehicle;
DROP INDEX IF EXISTS idx_yard_visits_tenant_facility;
DROP INDEX IF EXISTS idx_yard_slots_tenant_facility;

DROP TABLE IF EXISTS yard_slot_assignments;
DROP TABLE IF EXISTS weigh_tickets;
DROP TABLE IF EXISTS yard_gate_events;
DROP TABLE IF EXISTS yard_visits;
DROP TABLE IF EXISTS yard_slots;
