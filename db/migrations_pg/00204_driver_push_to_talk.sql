-- +goose Up
-- PG port of 00204_driver_push_to_talk.sql
-- Driver push-to-talk messages with audio reference and transcript.

CREATE TABLE IF NOT EXISTS ptt_messages (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    vehicle_id       TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    device_id        TEXT REFERENCES telemetry_devices(id) ON DELETE SET NULL,
    driver_id        TEXT REFERENCES drivers(id) ON DELETE SET NULL,
    trip_id          TEXT REFERENCES trips(id) ON DELETE SET NULL,
    direction        TEXT NOT NULL CHECK (direction IN ('DRIVER_TO_DISPATCH','DISPATCH_TO_DRIVER')),
    audio_url        TEXT NOT NULL DEFAULT '',
    audio_bytes      INTEGER NOT NULL DEFAULT 0 CHECK (audio_bytes >= 0),
    duration_seconds INTEGER NOT NULL DEFAULT 0 CHECK (duration_seconds >= 0),
    transcript       TEXT NOT NULL DEFAULT '',
    language         TEXT NOT NULL DEFAULT 'en',
    priority         TEXT NOT NULL DEFAULT 'NORMAL' CHECK (priority IN ('LOW','NORMAL','HIGH','URGENT')),
    status           TEXT NOT NULL DEFAULT 'QUEUED' CHECK (status IN ('QUEUED','SENT','DELIVERED','PLAYED','FAILED','CANCELLED')),
    idempotency_key  TEXT NOT NULL DEFAULT '',
    sent_at          TIMESTAMPTZ,
    delivered_at     TIMESTAMPTZ,
    played_at        TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_ptt_messages_tenant_vehicle_time
    ON ptt_messages (tenant_id, vehicle_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_ptt_messages_driver_time
    ON ptt_messages (driver_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_ptt_messages_trip
    ON ptt_messages (trip_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_ptt_messages_idempotency
    ON ptt_messages (tenant_id, idempotency_key)
    WHERE idempotency_key != '';

-- +goose Down
DROP INDEX IF EXISTS idx_ptt_messages_idempotency;
DROP INDEX IF EXISTS idx_ptt_messages_trip;
DROP INDEX IF EXISTS idx_ptt_messages_driver_time;
DROP INDEX IF EXISTS idx_ptt_messages_tenant_vehicle_time;

DROP TABLE IF EXISTS ptt_messages;
