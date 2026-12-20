-- PG port of 00226_secondary_jobs.sql
-- +goose Up
-- Secondary jobs - a trip can be a leg of a parent job. leg_type values are
-- app-enforced text; leg_sequence orders the legs of one parent.
ALTER TABLE trips ADD COLUMN parent_trip_id TEXT REFERENCES trips(id) ON DELETE SET NULL;
ALTER TABLE trips ADD COLUMN leg_type TEXT NOT NULL DEFAULT 'primary';
ALTER TABLE trips ADD COLUMN leg_sequence INTEGER NOT NULL DEFAULT 1;

CREATE UNIQUE INDEX IF NOT EXISTS uq_trips_parent_leg
    ON trips (tenant_id, parent_trip_id, leg_sequence) WHERE parent_trip_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS secondary_job_daily_rollups (
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    rollup_date      DATE NOT NULL,
    leg_type         TEXT NOT NULL DEFAULT 'primary',
    job_count        INTEGER NOT NULL DEFAULT 0 CHECK (job_count >= 0),
    completed_count  INTEGER NOT NULL DEFAULT 0 CHECK (completed_count >= 0),
    distance_km      DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (distance_km >= 0),
    expense_minor    INTEGER NOT NULL DEFAULT 0,
    toll_minor       INTEGER NOT NULL DEFAULT 0,
    settlement_minor INTEGER NOT NULL DEFAULT 0,
    margin_minor     INTEGER NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (tenant_id, rollup_date, leg_type)
);

CREATE INDEX IF NOT EXISTS idx_secondary_rollups_leg
    ON secondary_job_daily_rollups (leg_type, rollup_date DESC);

-- +goose Down
DROP TABLE IF EXISTS secondary_job_daily_rollups;
DROP INDEX IF EXISTS uq_trips_parent_leg;
ALTER TABLE trips DROP COLUMN leg_sequence;
ALTER TABLE trips DROP COLUMN leg_type;
ALTER TABLE trips DROP COLUMN parent_trip_id;
