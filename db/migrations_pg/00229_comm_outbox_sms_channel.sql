-- PG port of 00229_comm_outbox_sms_channel.sql
-- +goose Up
-- comm_outbox.channel gains 'sms'; the inline CHECK from 00118 is named
-- comm_outbox_channel_check by Postgres, so swap it in place (no rebuild).
ALTER TABLE comm_outbox DROP CONSTRAINT IF EXISTS comm_outbox_channel_check;
ALTER TABLE comm_outbox ADD CONSTRAINT comm_outbox_channel_check
    CHECK (channel IN ('email', 'whatsapp', 'sms'));

-- +goose Down
ALTER TABLE comm_outbox DROP CONSTRAINT IF EXISTS comm_outbox_channel_check;
ALTER TABLE comm_outbox ADD CONSTRAINT comm_outbox_channel_check
    CHECK (channel IN ('email', 'whatsapp'));
