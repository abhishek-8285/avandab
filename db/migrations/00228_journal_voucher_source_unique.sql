-- +goose Up
-- 00228: one live journal voucher per source document. Posting checks for an
-- existing voucher first, but two concurrent posts can both pass the check and
-- double-post; this partial unique index is the authoritative guard. Voided
-- vouchers are excluded so a document can be re-posted after a reversal.
CREATE UNIQUE INDEX IF NOT EXISTS uq_journal_vouchers_source_live
    ON journal_vouchers (tenant_id, source_table, source_id)
    WHERE source_table <> '' AND status <> 'void';

-- +goose Down
DROP INDEX IF EXISTS uq_journal_vouchers_source_live;
