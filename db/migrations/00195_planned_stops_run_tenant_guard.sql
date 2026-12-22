-- +goose Up
-- 00195: planned_stops.run_id tenant guard (SQLite side is already covered
-- by the triggers added in 00160; this version exists so the PG chain gets
-- the same guard without editing an applied migration). No-op here.
SELECT 1;

-- +goose Down
SELECT 1;
