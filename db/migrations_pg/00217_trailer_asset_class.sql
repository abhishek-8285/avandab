-- +goose Up
-- PG port of 00217_trailer_asset_class.sql
-- Trailer asset class: coupling history + vehicle asset classification.
-- vehicles.asset_class has no CHECK on purpose (no wide-table rebuild); the
-- allowed values are: prime_mover | trailer | equipment | bus | car | other.

CREATE TABLE IF NOT EXISTS trailer_couplings (
    id                       TEXT PRIMARY KEY,
    tenant_id                TEXT NOT NULL REFERENCES tenants(id),
    trailer_id               TEXT NOT NULL REFERENCES vehicles(id),
    prime_mover_id           TEXT NOT NULL REFERENCES vehicles(id),
    status                   TEXT NOT NULL DEFAULT 'coupled' CHECK (status IN ('coupled','uncoupled')),
    coupled_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    uncoupled_at             TIMESTAMPTZ,
    prime_mover_odometer_km  DOUBLE PRECISION CHECK (prime_mover_odometer_km IS NULL OR prime_mover_odometer_km >= 0),
    trailer_odometer_km      DOUBLE PRECISION CHECK (trailer_odometer_km IS NULL OR trailer_odometer_km >= 0),
    uncoupled_odometer_km    DOUBLE PRECISION CHECK (uncoupled_odometer_km IS NULL OR uncoupled_odometer_km >= 0),
    remarks                  TEXT NOT NULL DEFAULT '',
    created_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at               TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (trailer_id != prime_mover_id),
    CHECK (uncoupled_at IS NULL OR uncoupled_at >= coupled_at)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_trailer_couplings_active_trailer
    ON trailer_couplings(trailer_id) WHERE status = 'coupled';
CREATE UNIQUE INDEX IF NOT EXISTS idx_trailer_couplings_active_tractor
    ON trailer_couplings(prime_mover_id) WHERE status = 'coupled';
CREATE INDEX IF NOT EXISTS idx_trailer_couplings_tenant_status
    ON trailer_couplings(tenant_id, status, coupled_at DESC);
CREATE INDEX IF NOT EXISTS idx_trailer_couplings_trailer_time
    ON trailer_couplings(trailer_id, coupled_at DESC);

ALTER TABLE vehicles ADD COLUMN asset_class TEXT NOT NULL DEFAULT 'prime_mover';
ALTER TABLE vehicles ADD COLUMN asset_subtype TEXT;
CREATE INDEX IF NOT EXISTS idx_vehicles_tenant_asset_class
    ON vehicles(tenant_id, asset_class);

ALTER TABLE trips ADD COLUMN trailer_id TEXT REFERENCES vehicles(id);
CREATE INDEX IF NOT EXISTS idx_trips_trailer
    ON trips(trailer_id) WHERE trailer_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_trips_trailer;
ALTER TABLE trips DROP COLUMN trailer_id;
DROP INDEX IF EXISTS idx_vehicles_tenant_asset_class;
ALTER TABLE vehicles DROP COLUMN asset_subtype;
ALTER TABLE vehicles DROP COLUMN asset_class;
DROP TABLE IF EXISTS trailer_couplings;
