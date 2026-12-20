-- PG port of 00225_call_jobs.sql
-- +goose Up
-- AI dispatch caller - outbound call jobs (dispatch confirmation or alert
-- IVR), per-attempt provider results, DTMF/ack capture and transcript refs.

CREATE TABLE IF NOT EXISTS call_jobs (
    id                      TEXT PRIMARY KEY,
    tenant_id               TEXT NOT NULL REFERENCES tenants(id),
    purpose                 TEXT NOT NULL CHECK (purpose IN ('dispatch_ai', 'alert_ivr')),
    booking_id              TEXT REFERENCES bookings(id) ON DELETE SET NULL,
    trip_id                 TEXT REFERENCES trips(id) ON DELETE SET NULL,
    dispatch_offer_id       TEXT REFERENCES dispatch_offers(id) ON DELETE SET NULL,
    alert_id                TEXT REFERENCES alerts(id) ON DELETE SET NULL,
    recipient_type          TEXT NOT NULL DEFAULT 'driver'
                            CHECK (recipient_type IN ('driver', 'customer', 'dispatcher', 'consignee', 'other')),
    recipient_id            TEXT,
    recipient_name          TEXT NOT NULL DEFAULT '',
    recipient_role          TEXT NOT NULL DEFAULT '',
    recipient_phone         TEXT NOT NULL DEFAULT '',
    phone_resolution_source TEXT NOT NULL DEFAULT 'driver_profile'
                            CHECK (phone_resolution_source IN (
                                'driver_profile', 'customer_profile', 'booking_contact',
                                'dispatch_offer', 'alert_target', 'manual', 'fallback'
                            )),
    provider                TEXT NOT NULL DEFAULT '',
    status                  TEXT NOT NULL DEFAULT 'queued'
                            CHECK (status IN ('queued', 'dialing', 'in_progress', 'completed', 'failed', 'no_answer', 'cancelled')),
    attempts                INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at         TIMESTAMPTZ,
    outcome                 TEXT,
    dispatch_effect         TEXT,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_call_jobs_queue
    ON call_jobs (status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_call_jobs_tenant_created
    ON call_jobs (tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_call_jobs_dispatch_offer
    ON call_jobs (dispatch_offer_id);

CREATE TABLE IF NOT EXISTS call_attempts (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    job_id           TEXT NOT NULL REFERENCES call_jobs(id) ON DELETE CASCADE,
    attempt_no       INTEGER NOT NULL CHECK (attempt_no >= 1),
    provider_call_id TEXT,
    status           TEXT NOT NULL DEFAULT 'initiated'
                     CHECK (status IN ('initiated', 'ringing', 'answered', 'completed', 'failed', 'no_answer', 'busy', 'cancelled')),
    dtmf_digits      TEXT,
    ack_status       TEXT,
    ack_at           TIMESTAMPTZ,
    intent           TEXT,
    confidence       DOUBLE PRECISION CHECK (confidence IS NULL OR confidence BETWEEN 0.0 AND 1.0),
    transcript_ref   TEXT,
    recording_ref    TEXT,
    started_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    ended_at         TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (job_id, attempt_no)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_call_attempts_provider_call
    ON call_attempts (provider_call_id) WHERE provider_call_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_call_attempts_tenant_time
    ON call_attempts (tenant_id, started_at DESC);

-- Response provenance for dispatch offers (IVR, app, SMS, ...).
ALTER TABLE dispatch_offers ADD COLUMN response_channel TEXT;
ALTER TABLE dispatch_offers ADD COLUMN response_reason TEXT;

-- +goose Down
ALTER TABLE dispatch_offers DROP COLUMN response_reason;
ALTER TABLE dispatch_offers DROP COLUMN response_channel;
DROP TABLE IF EXISTS call_attempts;
DROP TABLE IF EXISTS call_jobs;
