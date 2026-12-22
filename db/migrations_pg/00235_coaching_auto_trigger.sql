-- PG port of 00235_coaching_auto_trigger.sql
-- +goose Up
-- Auto-coaching trigger provenance: one assignment per risk event + module.
ALTER TABLE coaching_assignments ADD COLUMN trigger_event_id TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS uq_coaching_assignments_trigger_event
    ON coaching_assignments (tenant_id, trigger_event_id, module_id)
    WHERE trigger_event_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_coaching_assignments_driver_created
    ON coaching_assignments (tenant_id, driver_id, created_at);

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_assignments_driver_created;
DROP INDEX IF EXISTS uq_coaching_assignments_trigger_event;
ALTER TABLE coaching_assignments DROP COLUMN trigger_event_id;
