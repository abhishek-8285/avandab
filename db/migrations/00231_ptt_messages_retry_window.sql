-- +goose Up
-- 00231: ptt_messages gains the persisted retry/delivery-window state:
--   attempts       delivery attempts made (retry cap is enforced from it)
--   eligible_after earliest time the outbound message may be claimed
--   expires_at     safe-delivery deadline (NULL = no deadline, legacy rows)
-- Existing rows are backfilled from the timestamps they already have.
--
-- SQLite refuses ADD COLUMN with a non-constant default ("Cannot add a column
-- with non-constant default"), so eligible_after uses an epoch default instead
-- of CURRENT_TIMESTAMP: an insert that omits it is immediately eligible, which
-- is the same behavior. The app always writes the real value.
ALTER TABLE ptt_messages ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ptt_messages ADD COLUMN eligible_after DATETIME NOT NULL DEFAULT '1970-01-01 00:00:00';
ALTER TABLE ptt_messages ADD COLUMN expires_at DATETIME;
UPDATE ptt_messages SET eligible_after = COALESCE(NULLIF(sent_at, ''), created_at);

-- +goose Down
ALTER TABLE ptt_messages DROP COLUMN expires_at;
ALTER TABLE ptt_messages DROP COLUMN eligible_after;
ALTER TABLE ptt_messages DROP COLUMN attempts;
