-- PG port of 00228_journal_voucher_source_unique.sql
-- +goose Up
-- One live journal voucher per source document; concurrent posts lose the
-- insert and are recovered as the existing voucher.
CREATE UNIQUE INDEX IF NOT EXISTS uq_journal_vouchers_source_live
    ON journal_vouchers (tenant_id, source_table, source_id)
    WHERE source_table <> '' AND status <> 'void';

-- +goose Down
DROP INDEX IF EXISTS uq_journal_vouchers_source_live;
