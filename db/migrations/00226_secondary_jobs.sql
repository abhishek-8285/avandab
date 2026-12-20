-- +goose Up
-- 00226: Secondary jobs - a trip can be a leg of a parent job. parent_trip_id
-- is a self-referencing FK in PG and trigger-checked here (SQLite cannot add a
-- FK via ALTER TABLE). leg_type values are app-enforced text; leg_sequence
-- orders the legs of one parent.
ALTER TABLE trips ADD COLUMN parent_trip_id TEXT;
ALTER TABLE trips ADD COLUMN leg_type TEXT NOT NULL DEFAULT 'primary';
ALTER TABLE trips ADD COLUMN leg_sequence INTEGER NOT NULL DEFAULT 1;

CREATE UNIQUE INDEX IF NOT EXISTS uq_trips_parent_leg
    ON trips (tenant_id, parent_trip_id, leg_sequence) WHERE parent_trip_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS secondary_job_daily_rollups (
    tenant_id        TEXT NOT NULL,
    rollup_date      DATE NOT NULL,
    leg_type         TEXT NOT NULL DEFAULT 'primary',
    job_count        INTEGER NOT NULL DEFAULT 0 CHECK (job_count >= 0),
    completed_count  INTEGER NOT NULL DEFAULT 0 CHECK (completed_count >= 0),
    distance_km      REAL NOT NULL DEFAULT 0 CHECK (distance_km >= 0),
    expense_minor    INTEGER NOT NULL DEFAULT 0,
    toll_minor       INTEGER NOT NULL DEFAULT 0,
    settlement_minor INTEGER NOT NULL DEFAULT 0,
    margin_minor     INTEGER NOT NULL DEFAULT 0,
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (tenant_id, rollup_date, leg_type)
);

CREATE INDEX IF NOT EXISTS idx_secondary_rollups_leg
    ON secondary_job_daily_rollups (leg_type, rollup_date DESC);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_trips_parent_trip_fk_insert
BEFORE INSERT ON trips
FOR EACH ROW WHEN NEW.parent_trip_id IS NOT NULL AND NEW.parent_trip_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM trips WHERE id = NEW.parent_trip_id)
  THEN RAISE(ABORT, 'FK violation: trips(id) missing for trips.parent_trip_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_trips_parent_trip_fk_update
BEFORE UPDATE OF parent_trip_id ON trips
FOR EACH ROW WHEN NEW.parent_trip_id IS NOT NULL AND NEW.parent_trip_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM trips WHERE id = NEW.parent_trip_id)
  THEN RAISE(ABORT, 'FK violation: trips(id) missing for trips.parent_trip_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_secondary_job_daily_rollups_tenant_fk_insert
BEFORE INSERT ON secondary_job_daily_rollups
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for secondary_job_daily_rollups.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_secondary_job_daily_rollups_tenant_fk_update
BEFORE UPDATE OF tenant_id ON secondary_job_daily_rollups
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for secondary_job_daily_rollups.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS secondary_job_daily_rollups;
DROP INDEX IF EXISTS uq_trips_parent_leg;
DROP TRIGGER IF EXISTS trg_trips_parent_trip_fk_update;
DROP TRIGGER IF EXISTS trg_trips_parent_trip_fk_insert;
ALTER TABLE trips DROP COLUMN leg_sequence;
ALTER TABLE trips DROP COLUMN leg_type;
ALTER TABLE trips DROP COLUMN parent_trip_id;
