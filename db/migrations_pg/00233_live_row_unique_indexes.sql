-- PG port of 00233_live_row_unique_indexes.sql
-- +goose Up
-- Database-level guarantees for "one live row" invariants that were only
-- app-enforced. Existing duplicates abort the migration on purpose; resolve
-- them manually (never by guessing which row to delete) and retry.
CREATE UNIQUE INDEX IF NOT EXISTS uq_load_plans_trip_live
    ON load_plans (trip_id)
    WHERE trip_id IS NOT NULL AND status NOT IN ('COMPLETED','CANCELLED');

CREATE UNIQUE INDEX IF NOT EXISTS uq_call_jobs_dispatch_live
    ON call_jobs (tenant_id, dispatch_offer_id)
    WHERE purpose = 'dispatch_ai' AND dispatch_offer_id IS NOT NULL
      AND status IN ('queued','dialing','in_progress');

CREATE UNIQUE INDEX IF NOT EXISTS uq_voice_escalation_log_live
    ON voice_escalation_log (alert_id, level)
    WHERE alert_id IS NOT NULL AND status IN ('PENDING','SENT','PLAYED');

CREATE UNIQUE INDEX IF NOT EXISTS idx_sim_devices_tenant_iccid
    ON sim_tracking_devices (tenant_id, iccid)
    WHERE iccid IS NOT NULL AND iccid != '';

-- +goose Down
DROP INDEX IF EXISTS idx_sim_devices_tenant_iccid;
DROP INDEX IF EXISTS uq_voice_escalation_log_live;
DROP INDEX IF EXISTS uq_call_jobs_dispatch_live;
DROP INDEX IF EXISTS uq_load_plans_trip_live;
