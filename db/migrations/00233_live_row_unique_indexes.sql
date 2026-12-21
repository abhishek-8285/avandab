-- +goose Up
-- 00233: database-level guarantees for "one live row" invariants that were
-- only app-enforced (documented `shortcut:` races).
--
-- Each CREATE UNIQUE INDEX fails and aborts this migration when existing rows
-- already violate the invariant. That is deliberate: resolving duplicates is
-- a business decision, so rows are never guessed away. Find them first, e.g.
--   SELECT trip_id, COUNT(*) FROM load_plans
--   WHERE trip_id IS NOT NULL AND status NOT IN ('COMPLETED','CANCELLED')
--   GROUP BY trip_id HAVING COUNT(*) > 1;
-- then resolve manually and retry the migration.

-- One live load plan per trip; COMPLETED/CANCELLED release the trip.
CREATE UNIQUE INDEX IF NOT EXISTS uq_load_plans_trip_live
    ON load_plans (trip_id)
    WHERE trip_id IS NOT NULL AND status NOT IN ('COMPLETED','CANCELLED');

-- One live AI dispatch call per (tenant, dispatch offer). alert_ivr jobs and
-- terminal statuses sit outside the predicate.
CREATE UNIQUE INDEX IF NOT EXISTS uq_call_jobs_dispatch_live
    ON call_jobs (tenant_id, dispatch_offer_id)
    WHERE purpose = 'dispatch_ai' AND dispatch_offer_id IS NOT NULL
      AND status IN ('queued','dialing','in_progress');

-- One live ladder attempt per alert level; ACKED/FAILED/SKIPPED release it.
CREATE UNIQUE INDEX IF NOT EXISTS uq_voice_escalation_log_live
    ON voice_escalation_log (alert_id, level)
    WHERE alert_id IS NOT NULL AND status IN ('PENDING','SENT','PLAYED');

-- SIM serial is unique per tenant (00216 already indexes tenant+msisdn).
CREATE UNIQUE INDEX IF NOT EXISTS idx_sim_devices_tenant_iccid
    ON sim_tracking_devices (tenant_id, iccid)
    WHERE iccid IS NOT NULL AND iccid != '';

-- +goose Down
DROP INDEX IF EXISTS idx_sim_devices_tenant_iccid;
DROP INDEX IF EXISTS uq_voice_escalation_log_live;
DROP INDEX IF EXISTS uq_call_jobs_dispatch_live;
DROP INDEX IF EXISTS uq_load_plans_trip_live;
