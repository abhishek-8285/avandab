-- PG port of 00231_ptt_messages_retry_window.sql
-- +goose Up
-- Persisted retry/delivery-window state for PTT messages.
ALTER TABLE ptt_messages ADD COLUMN IF NOT EXISTS attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ptt_messages ADD COLUMN IF NOT EXISTS eligible_after TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP;
ALTER TABLE ptt_messages ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
UPDATE ptt_messages SET eligible_after = COALESCE(sent_at, created_at);

-- +goose Down
ALTER TABLE ptt_messages DROP COLUMN IF EXISTS expires_at;
ALTER TABLE ptt_messages DROP COLUMN IF EXISTS eligible_after;
ALTER TABLE ptt_messages DROP COLUMN IF EXISTS attempts;
