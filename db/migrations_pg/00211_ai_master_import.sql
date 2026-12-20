-- +goose Up
-- PG port of 00211_ai_master_import.sql
-- Import templates, jobs and staged rows with validation errors.

CREATE TABLE IF NOT EXISTS import_templates (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    name         TEXT NOT NULL,
    entity_type  TEXT NOT NULL,
    file_format  TEXT NOT NULL DEFAULT 'csv' CHECK (file_format IN ('csv','xlsx','json')),
    column_map   TEXT NOT NULL DEFAULT '{}',
    options_json TEXT NOT NULL DEFAULT '{}',
    version      INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    is_active    INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0,1)),
    created_by   TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, name, version)
);

CREATE INDEX IF NOT EXISTS idx_import_templates_tenant_entity
    ON import_templates (tenant_id, entity_type, is_active);

CREATE TABLE IF NOT EXISTS import_jobs (
    id            TEXT PRIMARY KEY,
    tenant_id     TEXT NOT NULL REFERENCES tenants(id),
    template_id   TEXT REFERENCES import_templates(id) ON DELETE SET NULL,
    entity_type   TEXT NOT NULL,
    source_file   TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','parsing','validating','importing','completed','failed','cancelled')),
    total_rows    INTEGER NOT NULL DEFAULT 0 CHECK (total_rows >= 0),
    valid_rows    INTEGER NOT NULL DEFAULT 0 CHECK (valid_rows >= 0),
    error_rows    INTEGER NOT NULL DEFAULT 0 CHECK (error_rows >= 0),
    imported_rows INTEGER NOT NULL DEFAULT 0 CHECK (imported_rows >= 0),
    error_message TEXT,
    started_at    TIMESTAMPTZ,
    finished_at   TIMESTAMPTZ,
    created_by    TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_import_jobs_tenant_status
    ON import_jobs (tenant_id, status, created_at DESC);

CREATE TABLE IF NOT EXISTS import_rows (
    id                TEXT PRIMARY KEY,
    tenant_id         TEXT NOT NULL REFERENCES tenants(id),
    job_id            TEXT NOT NULL REFERENCES import_jobs(id) ON DELETE CASCADE,
    row_number        INTEGER NOT NULL CHECK (row_number >= 1),
    status            TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','valid','invalid','imported','skipped')),
    raw_json          TEXT NOT NULL DEFAULT '{}',
    normalized_json   TEXT,
    validation_errors TEXT NOT NULL DEFAULT '[]',
    entity_id         TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (job_id, row_number)
);

CREATE INDEX IF NOT EXISTS idx_import_rows_tenant_job_status
    ON import_rows (tenant_id, job_id, status);

-- +goose Down
DROP TABLE IF EXISTS import_rows;
DROP TABLE IF EXISTS import_jobs;
DROP TABLE IF EXISTS import_templates;
