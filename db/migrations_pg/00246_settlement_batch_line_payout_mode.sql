-- +goose Up
-- PG port of 00246_settlement_batch_line_payout_mode.sql
-- Per-payee payout mode snapshot for bulk settlement batches.

ALTER TABLE settlement_batch_lines ADD COLUMN payout_mode TEXT NOT NULL DEFAULT 'IMPS';
ALTER TABLE settlement_batch_lines ADD COLUMN payout_vpa TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE settlement_batch_lines DROP COLUMN payout_vpa;
ALTER TABLE settlement_batch_lines DROP COLUMN payout_mode;
