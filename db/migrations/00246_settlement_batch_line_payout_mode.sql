-- +goose Up
-- 00246 - Per-payee payout mode for bulk settlement batches. Bulk batches pay
-- one payout instruction per line, so the rail mode (IMPS/NEFT/RTGS/UPI) and
-- the UPI VPA must be snapshotted with the line: approval retries reuse them.

ALTER TABLE settlement_batch_lines ADD COLUMN payout_mode TEXT NOT NULL DEFAULT 'IMPS';
ALTER TABLE settlement_batch_lines ADD COLUMN payout_vpa TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE settlement_batch_lines DROP COLUMN payout_vpa;
ALTER TABLE settlement_batch_lines DROP COLUMN payout_mode;
