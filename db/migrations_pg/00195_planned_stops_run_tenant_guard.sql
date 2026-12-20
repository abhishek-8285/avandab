-- +goose Up
-- 00195: PG port of 00195_planned_stops_run_tenant_guard.sql.
--
-- 00160's PG port added planned_stops.run_id with a plain FK, so a run from
-- another tenant could be linked (the SQLite chain guards it with triggers).
-- Mirror the SQLite guard: the referenced run must belong to the stop's tenant.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION planned_stops_run_tenant_guard() RETURNS trigger AS $$
BEGIN
    IF NEW.run_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM planner_runs WHERE id = NEW.run_id AND tenant_id = NEW.tenant_id
    ) THEN
        RAISE EXCEPTION 'FK violation: planner_runs(%) missing for planned_stops.run_id', NEW.run_id;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS planned_stops_run_tenant_ins ON planned_stops;
CREATE TRIGGER planned_stops_run_tenant_ins
BEFORE INSERT ON planned_stops
FOR EACH ROW EXECUTE FUNCTION planned_stops_run_tenant_guard();

DROP TRIGGER IF EXISTS planned_stops_run_tenant_upd ON planned_stops;
CREATE TRIGGER planned_stops_run_tenant_upd
BEFORE UPDATE OF run_id ON planned_stops
FOR EACH ROW EXECUTE FUNCTION planned_stops_run_tenant_guard();

-- +goose Down
DROP TRIGGER IF EXISTS planned_stops_run_tenant_upd ON planned_stops;
DROP TRIGGER IF EXISTS planned_stops_run_tenant_ins ON planned_stops;
DROP FUNCTION IF EXISTS planned_stops_run_tenant_guard();
