-- +goose Up
-- PG port of 00252_rule_escalation_backfill.sql
-- Backfill escalation schedules for shipped rules that lack one.
UPDATE alert_rules
SET escalation_schedule = '[{"after_seconds":900,"target_role":"dispatcher","channel":"in_app"},{"after_seconds":3600,"target_role":"admin","channel":"in_app"}]'
WHERE (escalation_schedule IS NULL OR escalation_schedule = '')
  AND severity IN ('warning', 'critical', 'blocker');

-- +goose Down
-- Data backfill only; a deliberate no-op.
SELECT 1;
