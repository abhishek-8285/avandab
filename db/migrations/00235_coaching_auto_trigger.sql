-- +goose Up
-- 00235 - Auto-coaching trigger provenance.
-- The auto-coaching worker records which risk event opened an assignment, so a
-- repeated scan of the same event can never create a second assignment. The
-- partial unique index is the idempotency key; NULL stays free for manual work.
ALTER TABLE coaching_assignments ADD COLUMN trigger_event_id TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS uq_coaching_assignments_trigger_event
    ON coaching_assignments (tenant_id, trigger_event_id, module_id)
    WHERE trigger_event_id IS NOT NULL;

-- Throttle scans: assignments per driver per week and cooldown per event type.
CREATE INDEX IF NOT EXISTS idx_coaching_assignments_driver_created
    ON coaching_assignments (tenant_id, driver_id, created_at);

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_assignments_driver_created;
DROP INDEX IF EXISTS uq_coaching_assignments_trigger_event;
ALTER TABLE coaching_assignments DROP COLUMN trigger_event_id;
