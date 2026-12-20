-- +goose Up
-- 00202 - FOTA firmware updates.
-- Release catalog -> rollout campaign -> per-device job state machine with an
-- append-only event ledger. One job per (campaign, device): retries advance
-- the same row so device history never forks.

CREATE TABLE IF NOT EXISTS firmware_releases (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    device_model    TEXT NOT NULL,
    version         TEXT NOT NULL,
    package_url     TEXT NOT NULL DEFAULT '',
    checksum_sha256 TEXT NOT NULL DEFAULT '',
    package_bytes   INTEGER NOT NULL DEFAULT 0 CHECK (package_bytes >= 0),
    release_notes   TEXT NOT NULL DEFAULT '',
    mandatory       INTEGER NOT NULL DEFAULT 0 CHECK (mandatory IN (0,1)),
    status          TEXT NOT NULL DEFAULT 'DRAFT' CHECK (status IN ('DRAFT','PUBLISHED','REVOKED')),
    published_at    DATETIME,
    created_by      TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, device_model, version)
);

CREATE TABLE IF NOT EXISTS fota_campaigns (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    name             TEXT NOT NULL,
    release_id       TEXT NOT NULL REFERENCES firmware_releases(id) ON DELETE CASCADE,
    device_model     TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'DRAFT' CHECK (status IN ('DRAFT','SCHEDULED','ACTIVE','PAUSED','COMPLETED','CANCELLED')),
    rollout_percent  INTEGER NOT NULL DEFAULT 100 CHECK (rollout_percent BETWEEN 0 AND 100),
    target_json      TEXT NOT NULL DEFAULT '{}',
    scheduled_at     DATETIME,
    started_at       DATETIME,
    completed_at     DATETIME,
    created_by       TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE IF NOT EXISTS fota_update_jobs (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    campaign_id  TEXT NOT NULL REFERENCES fota_campaigns(id) ON DELETE CASCADE,
    device_id    TEXT NOT NULL REFERENCES telemetry_devices(id) ON DELETE CASCADE,
    vehicle_id   TEXT REFERENCES vehicles(id) ON DELETE SET NULL,
    from_version TEXT NOT NULL DEFAULT '',
    to_version   TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','DOWNLOADING','READY','INSTALLING','REBOOTING','SUCCESS','FAILED','ROLLED_BACK','CANCELLED')),
    progress_pct INTEGER NOT NULL DEFAULT 0 CHECK (progress_pct BETWEEN 0 AND 100),
    attempts     INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error   TEXT NOT NULL DEFAULT '',
    started_at   DATETIME,
    finished_at  DATETIME,
    created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at   DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (campaign_id, device_id)
);

CREATE TABLE IF NOT EXISTS fota_job_events (
    id          TEXT PRIMARY KEY,
    tenant_id   TEXT NOT NULL,
    job_id      TEXT NOT NULL REFERENCES fota_update_jobs(id) ON DELETE CASCADE,
    event_type  TEXT NOT NULL,
    from_status TEXT,
    to_status   TEXT,
    message     TEXT NOT NULL DEFAULT '',
    details     TEXT NOT NULL DEFAULT '{}',
    occurred_at DATETIME NOT NULL DEFAULT (datetime('now')),
    created_at  DATETIME NOT NULL DEFAULT (datetime('now'))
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

-- Device model drives which firmware is offered; empty means "unknown model".
ALTER TABLE telemetry_devices ADD COLUMN device_model TEXT NOT NULL DEFAULT '';

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_firmware_releases_tenant_fk_insert
BEFORE INSERT ON firmware_releases
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for firmware_releases.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_firmware_releases_tenant_fk_update
BEFORE UPDATE OF tenant_id ON firmware_releases
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for firmware_releases.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_fota_campaigns_tenant_fk_insert
BEFORE INSERT ON fota_campaigns
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for fota_campaigns.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_fota_campaigns_tenant_fk_update
BEFORE UPDATE OF tenant_id ON fota_campaigns
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for fota_campaigns.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_fota_update_jobs_tenant_fk_insert
BEFORE INSERT ON fota_update_jobs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for fota_update_jobs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_fota_update_jobs_tenant_fk_update
BEFORE UPDATE OF tenant_id ON fota_update_jobs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for fota_update_jobs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_fota_job_events_tenant_fk_insert
BEFORE INSERT ON fota_job_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for fota_job_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_fota_job_events_tenant_fk_update
BEFORE UPDATE OF tenant_id ON fota_job_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for fota_job_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_fota_job_events_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_fota_job_events_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_fota_update_jobs_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_fota_update_jobs_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_fota_campaigns_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_fota_campaigns_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_firmware_releases_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_firmware_releases_tenant_fk_insert;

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
