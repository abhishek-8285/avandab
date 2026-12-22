-- PG port of 00214_yard_management.sql
-- +goose Up
-- Yard slots, gate visits, append-only gate events, weighbridge tickets and
-- live slot occupancy.

CREATE TABLE IF NOT EXISTS yard_slots (
    id                    TEXT PRIMARY KEY,
    tenant_id             TEXT NOT NULL REFERENCES tenants(id),
    facility_id           TEXT NOT NULL REFERENCES facilities(id) ON DELETE CASCADE,
    slot_code             TEXT NOT NULL,
    zone                  TEXT NOT NULL DEFAULT '',
    slot_type             TEXT NOT NULL DEFAULT 'PARKING'
                          CHECK (slot_type IN ('PARKING','LOADING','UNLOADING','STAGING','WEIGHBRIDGE','MAINTENANCE','QUARANTINE')),
    status                TEXT NOT NULL DEFAULT 'AVAILABLE'
                          CHECK (status IN ('AVAILABLE','BLOCKED','MAINTENANCE')),
    max_vehicle_length_mm DOUBLE PRECISION CHECK (max_vehicle_length_mm IS NULL OR max_vehicle_length_mm > 0),
    notes                 TEXT NOT NULL DEFAULT '',
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, facility_id, slot_code)
);

CREATE INDEX IF NOT EXISTS idx_yard_slots_tenant_facility
    ON yard_slots(tenant_id, facility_id, status, slot_type);

CREATE TABLE IF NOT EXISTS yard_visits (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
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
    entered_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    exited_at        TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_yard_visits_tenant_facility
    ON yard_visits(tenant_id, facility_id, status, entered_at DESC);
CREATE INDEX IF NOT EXISTS idx_yard_visits_vehicle
    ON yard_visits(vehicle_id, entered_at DESC);
CREATE INDEX IF NOT EXISTS idx_yard_visits_trip
    ON yard_visits(trip_id) WHERE trip_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_yard_visits_vehicle_open
    ON yard_visits(vehicle_id) WHERE status = 'OPEN';

CREATE TABLE IF NOT EXISTS yard_gate_events (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    facility_id      TEXT NOT NULL REFERENCES facilities(id) ON DELETE CASCADE,
    visit_id         TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    vehicle_id       TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    driver_id        TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    event_type       TEXT NOT NULL
                     CHECK (event_type IN ('ENTRY','EXIT','DENIED','MANUAL_OVERRIDE')),
    gate_code        TEXT NOT NULL DEFAULT '',
    gate_pass_number TEXT NOT NULL DEFAULT '',
    occurred_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    recorded_by      TEXT REFERENCES users(id) ON DELETE SET NULL,
    notes            TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_yard_gate_events_tenant_time
    ON yard_gate_events(tenant_id, facility_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_yard_gate_events_visit
    ON yard_gate_events(visit_id, occurred_at DESC);

CREATE TABLE IF NOT EXISTS weigh_tickets (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    facility_id     TEXT REFERENCES facilities(id) ON DELETE SET NULL,
    visit_id        TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    vehicle_id      TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    trip_id         TEXT REFERENCES trips(id) ON DELETE SET NULL,
    ticket_number   TEXT NOT NULL,
    external_ref    TEXT,
    gross_weight_kg DOUBLE PRECISION NOT NULL CHECK (gross_weight_kg > 0),
    tare_weight_kg  DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (tare_weight_kg >= 0),
    net_weight_kg   DOUBLE PRECISION NOT NULL CHECK (net_weight_kg >= 0),
    tolerance_kg    DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (tolerance_kg >= 0),
    uom             TEXT NOT NULL DEFAULT 'KG' CHECK (uom IN ('KG','TO')),
    weighed_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    weighed_by      TEXT REFERENCES users(id) ON DELETE SET NULL,
    notes           TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, ticket_number),
    CHECK (gross_weight_kg >= tare_weight_kg),
    CHECK (ABS(net_weight_kg - (gross_weight_kg - tare_weight_kg)) <= tolerance_kg)
);

CREATE INDEX IF NOT EXISTS idx_weigh_tickets_tenant_vehicle
    ON weigh_tickets(tenant_id, vehicle_id, weighed_at DESC);
CREATE INDEX IF NOT EXISTS idx_weigh_tickets_visit
    ON weigh_tickets(visit_id, weighed_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_weigh_tickets_external_ref
    ON weigh_tickets(tenant_id, external_ref)
    WHERE external_ref IS NOT NULL AND external_ref != '';

CREATE TABLE IF NOT EXISTS yard_slot_assignments (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    slot_id      TEXT NOT NULL REFERENCES yard_slots(id) ON DELETE CASCADE,
    visit_id     TEXT REFERENCES yard_visits(id) ON DELETE SET NULL,
    vehicle_id   TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    assigned_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    released_at  TIMESTAMPTZ,
    assigned_by  TEXT REFERENCES users(id) ON DELETE SET NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (released_at IS NULL OR released_at >= assigned_at)
);

CREATE INDEX IF NOT EXISTS idx_yard_slot_assignments_tenant_slot
    ON yard_slot_assignments(tenant_id, slot_id, released_at);
CREATE INDEX IF NOT EXISTS idx_yard_slot_assignments_tenant_vehicle
    ON yard_slot_assignments(tenant_id, vehicle_id, released_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_yard_slot_assignments_slot_active
    ON yard_slot_assignments(slot_id) WHERE released_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_yard_slot_assignments_vehicle_active
    ON yard_slot_assignments(vehicle_id) WHERE released_at IS NULL;

-- +goose Down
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
