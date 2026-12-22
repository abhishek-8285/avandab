-- +goose Up
-- 00217 - Trailer asset class.
-- Coupling history between trailers and prime movers, with at most one active
-- coupling per trailer and per tractor (partial unique indexes).
-- Asset classification lives in vehicle_ops_profiles instead of vehicles (the
-- wide vehicles table is at its column ceiling). asset_class is app-enforced:
-- prime_mover | trailer | machinery.

CREATE TABLE IF NOT EXISTS trailer_couplings (
    id                       TEXT PRIMARY KEY,
    tenant_id                TEXT NOT NULL,
    trailer_id               TEXT NOT NULL REFERENCES vehicles(id),
    prime_mover_id           TEXT NOT NULL REFERENCES vehicles(id),
    status                   TEXT NOT NULL DEFAULT 'coupled' CHECK (status IN ('coupled','uncoupled')),
    coupled_at               DATETIME NOT NULL DEFAULT (datetime('now')),
    uncoupled_at             DATETIME,
    prime_mover_odometer_km  REAL CHECK (prime_mover_odometer_km IS NULL OR prime_mover_odometer_km >= 0),
    trailer_odometer_km      REAL CHECK (trailer_odometer_km IS NULL OR trailer_odometer_km >= 0),
    uncoupled_odometer_km    REAL CHECK (uncoupled_odometer_km IS NULL OR uncoupled_odometer_km >= 0),
    remarks                  TEXT NOT NULL DEFAULT '',
    created_at               DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at               DATETIME NOT NULL DEFAULT (datetime('now')),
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

CREATE TABLE IF NOT EXISTS vehicle_ops_profiles (
    vehicle_id    TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id     TEXT NOT NULL,
    asset_class   TEXT NOT NULL DEFAULT 'prime_mover',
    asset_subtype TEXT,
    created_at    DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at    DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_vehicle_ops_profiles_tenant_class
    ON vehicle_ops_profiles(tenant_id, asset_class);

ALTER TABLE trips ADD COLUMN trailer_id TEXT REFERENCES vehicles(id);
CREATE INDEX IF NOT EXISTS idx_trips_trailer
    ON trips(trailer_id) WHERE trailer_id IS NOT NULL;

-- Tenant isolation triggers (00103 rule)
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_trailer_couplings_tenant_fk_insert
BEFORE INSERT ON trailer_couplings
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for trailer_couplings.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_trailer_couplings_tenant_fk_update
BEFORE UPDATE OF tenant_id ON trailer_couplings
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for trailer_couplings.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_ops_profiles_tenant_fk_insert
BEFORE INSERT ON vehicle_ops_profiles
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_ops_profiles.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_ops_profiles_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_ops_profiles
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_ops_profiles.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP INDEX IF EXISTS idx_trips_trailer;
ALTER TABLE trips DROP COLUMN trailer_id;
DROP TABLE IF EXISTS vehicle_ops_profiles;
DROP TABLE IF EXISTS trailer_couplings;
