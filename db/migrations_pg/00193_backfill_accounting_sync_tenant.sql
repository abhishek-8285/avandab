-- +goose Up
-- PG port of 00193_backfill_accounting_sync_tenant.sql — same data backfill.
--
-- 00191 added accounting_sync_log.tenant_id with DEFAULT '' so existing
-- pending/failed rows kept an empty tenant, while TriggerSync now filters
-- WHERE tenant_id = $1. Those rows were exported by neither the old nor the
-- new code: a silent accounting gap (audit 2026-11-18 H3).
--
-- Backfill from the entity the log row references. entity_type is set by
-- inferEntityType: 'invoice' rows point at invoices.id, 'payout' rows at
-- driver_settlements.id; payment ids are also tolerated. Rows that cannot be
-- resolved stay '' and are reported loudly by the consumer instead of being
-- silently skipped.
UPDATE accounting_sync_log
SET tenant_id = COALESCE(
    (SELECT tenant_id FROM invoices WHERE invoices.id = accounting_sync_log.entity_id),
    (SELECT tenant_id FROM payments WHERE payments.id = accounting_sync_log.entity_id),
    (SELECT tenant_id FROM driver_settlements WHERE driver_settlements.id = accounting_sync_log.entity_id)
)
WHERE tenant_id = ''
  AND COALESCE(
    (SELECT tenant_id FROM invoices WHERE invoices.id = accounting_sync_log.entity_id),
    (SELECT tenant_id FROM payments WHERE payments.id = accounting_sync_log.entity_id),
    (SELECT tenant_id FROM driver_settlements WHERE driver_settlements.id = accounting_sync_log.entity_id)
  ) IS NOT NULL;

-- +goose Down
-- Data migration: no rollback. Clearing tenant_id would re-strand the queue,
-- and '' is the exact state this migration exists to remove.
SELECT 1;
