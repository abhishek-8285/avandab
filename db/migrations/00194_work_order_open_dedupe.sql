-- +goose Up
-- 00194: one open job card per (tenant, vehicle, schedule).
--
-- ensureJobCard does FindOpenWorkOrder then CreateWorkOrder; two concurrent
-- sweeps could both see none and insert duplicates (audit M95). The partial
-- unique index is the database-level guard; the worker treats a conflict as
-- "someone else won" and keeps their card.
CREATE UNIQUE INDEX IF NOT EXISTS idx_work_orders_open_dedupe
    ON work_orders (tenant_id, vehicle_id, COALESCE(schedule_id, ''))
    WHERE status IN ('open', 'assigned', 'in_progress', 'on_hold');

-- +goose Down
DROP INDEX IF EXISTS idx_work_orders_open_dedupe;
