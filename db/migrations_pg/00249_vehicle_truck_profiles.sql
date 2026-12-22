-- PG port of 00249_vehicle_truck_profiles.sql
-- +goose Up
-- 00249: Truck routing profile per vehicle. Satellite of vehicles (width
-- rule): class, axle count and physical dimensions feed the route cost model
-- in internal/route/optimizer. hazmat_allowed is the vehicle capability flag.
CREATE TABLE IF NOT EXISTS vehicle_truck_profiles (
    vehicle_id     TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id      TEXT NOT NULL REFERENCES tenants(id),
    vehicle_class  TEXT NOT NULL DEFAULT 'truck_2axle',
    axle_count     INTEGER NOT NULL DEFAULT 2 CHECK (axle_count BETWEEN 1 AND 12),
    height_m       DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (height_m >= 0 AND height_m <= 6),
    weight_kg      DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (weight_kg >= 0 AND weight_kg <= 100000),
    length_m       DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (length_m >= 0 AND length_m <= 30),
    hazmat_allowed BOOLEAN NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_vehicle_truck_profiles_tenant
    ON vehicle_truck_profiles(tenant_id);

-- +goose Down
DROP TABLE IF EXISTS vehicle_truck_profiles;
