-- +goose Up
-- 00252 - Backfill escalation schedules for shipped rules that lack one.
-- rule_predictive_maint (00244) was seeded without an escalation_schedule, so
-- a warning never reached anyone past the in-app row. Every non-info rule must
-- escalate (enforced by TestShippedAlertRules_HaveValidEscalationSchedules).
UPDATE alert_rules
SET escalation_schedule = '[{"after_seconds":900,"target_role":"dispatcher","channel":"in_app"},{"after_seconds":3600,"target_role":"admin","channel":"in_app"}]'
WHERE (escalation_schedule IS NULL OR escalation_schedule = '')
  AND severity IN ('warning', 'critical', 'blocker');

-- +goose Down
-- Data backfill only: clearing it again would re-break escalation, so the
-- down is a deliberate no-op.
SELECT 1;
