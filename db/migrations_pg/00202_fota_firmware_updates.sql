-- +goose Up
-- PG port of 00202_fota_firmware_updates.sql
-- FOTA release catalog, rollout campaigns, per-device jobs and event ledger.

CREATE TABLE IF NOT EXISTS firmware_releases (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    device_model    TEXT NOT NULL,
    version         TEXT NOT NULL,
    package_url     TEXT NOT NULL DEFAULT '',
    checksum_sha256 TEXT NOT NULL DEFAULT '',
    package_bytes   INTEGER NOT NULL DEFAULT 0 CHECK (package_bytes >= 0),
    release_notes   TEXT NOT NULL DEFAULT '',
    mandatory       INTEGER NOT NULL DEFAULT 0 CHECK (mandatory IN (0,1)),
    status          TEXT NOT NULL DEFAULT 'DRAFT' CHECK (status IN ('DRAFT','PUBLISHED','REVOKED')),
    published_at    TIMESTAMPTZ,
    created_by      TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, device_model, version)
);

CREATE TABLE IF NOT EXISTS fota_campaigns (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    name             TEXT NOT NULL,
    release_id       TEXT NOT NULL REFERENCES firmware_releases(id) ON DELETE CASCADE,
    device_model     TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'DRAFT' CHECK (status IN ('DRAFT','SCHEDULED','ACTIVE','PAUSED','COMPLETED','CANCELLED')),
    rollout_percent  INTEGER NOT NULL DEFAULT 100 CHECK (rollout_percent BETWEEN 0 AND 100),
    target_json      TEXT NOT NULL DEFAULT '{}',
    scheduled_at     TIMESTAMPTZ,
    started_at       TIMESTAMPTZ,
    completed_at     TIMESTAMPTZ,
    created_by       TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS fota_update_jobs (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    campaign_id  TEXT NOT NULL REFERENCES fota_campaigns(id) ON DELETE CASCADE,
    device_id    TEXT NOT NULL REFERENCES telemetry_devices(id) ON DELETE CASCADE,
    vehicle_id   TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    from_version TEXT NOT NULL DEFAULT '',
    to_version   TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','DOWNLOADING','READY','INSTALLING','REBOOTING','SUCCESS','FAILED','ROLLED_BACK','CANCELLED')),
    progress_pct INTEGER NOT NULL DEFAULT 0 CHECK (progress_pct BETWEEN 0 AND 100),
    attempts     INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error   TEXT NOT NULL DEFAULT '',
    started_at   TIMESTAMPTZ,
    finished_at  TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (campaign_id, device_id)
);

CREATE TABLE IF NOT EXISTS fota_job_events (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL REFERENCES tenants(id),
    job_id      TEXT NOT NULL REFERENCES fota_update_jobs(id) ON DELETE CASCADE,
    event_type  TEXT NOT NULL,
    from_status TEXT,
    to_status   TEXT,
    message     TEXT NOT NULL DEFAULT '',
    details     TEXT NOT NULL DEFAULT '{}',
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_firmware_releases_tenant_model
    ON firmware_releases (tenant_id, device_model, status);
CREATE INDEX IF NOT EXISTS idx_fota_campaigns_tenant_status
    ON fota_campaigns (tenant_id, status, scheduled_at);
CREATE INDEX IF NOT EXISTS idx_fota_jobs_tenant_status
    ON fota_update_jobs (tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_fota_jobs_device
    ON fota_update_jobs (device_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_fota_job_events_job_time
    ON fota_job_events (job_id, occurred_at);

ALTER TABLE telemetry_devices ADD COLUMN device_model TEXT NOT NULL DEFAULT '';

-- +goose Down
DROP INDEX IF EXISTS idx_fota_job_events_job_time;
DROP INDEX IF EXISTS idx_fota_jobs_device;
DROP INDEX IF EXISTS idx_fota_jobs_tenant_status;
DROP INDEX IF EXISTS idx_fota_campaigns_tenant_status;
DROP INDEX IF EXISTS idx_firmware_releases_tenant_model;

DROP TABLE IF EXISTS fota_job_events;
DROP TABLE IF EXISTS fota_update_jobs;
DROP TABLE IF EXISTS fota_campaigns;
DROP TABLE IF EXISTS firmware_releases;

ALTER TABLE telemetry_devices DROP COLUMN device_model;
