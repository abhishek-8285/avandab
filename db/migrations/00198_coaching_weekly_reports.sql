-- +goose Up
-- 00198 - Weekly coaching reports.
-- One run row per tenant/week (idempotent batch) and one frozen report per
-- driver/week. The report content snapshot is written once so later edits to
-- the module or driver data never rewrite a delivered report.

CREATE TABLE IF NOT EXISTS coaching_report_runs (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL,
    week_start          DATETIME NOT NULL,
    week_end            DATETIME NOT NULL,
    status              TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','RUNNING','COMPLETED','PARTIAL','FAILED')),
    drivers_total       INTEGER NOT NULL DEFAULT 0 CHECK (drivers_total >= 0),
    drivers_processed   INTEGER NOT NULL DEFAULT 0 CHECK (drivers_processed >= 0),
    reports_generated   INTEGER NOT NULL DEFAULT 0 CHECK (reports_generated >= 0),
    reports_failed      INTEGER NOT NULL DEFAULT 0 CHECK (reports_failed >= 0),
    deliveries_sent     INTEGER NOT NULL DEFAULT 0 CHECK (deliveries_sent >= 0),
    deliveries_failed   INTEGER NOT NULL DEFAULT 0 CHECK (deliveries_failed >= 0),
    error               TEXT NOT NULL DEFAULT '',
    triggered_by        TEXT NOT NULL DEFAULT '',
    started_at          DATETIME,
    finished_at         DATETIME,
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (week_end > week_start),
    UNIQUE (tenant_id, week_start)
);

CREATE TABLE IF NOT EXISTS coaching_reports (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL,
    run_id           TEXT REFERENCES coaching_report_runs(id) ON DELETE SET NULL,
    driver_id        TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    week_start       DATETIME NOT NULL,
    week_end         DATETIME NOT NULL,
    content_json     TEXT NOT NULL DEFAULT '{}',
    content_hash     TEXT NOT NULL DEFAULT '',
    delivery_channel TEXT NOT NULL DEFAULT 'IN_APP' CHECK (delivery_channel IN ('IN_APP','EMAIL','WHATSAPP','SMS')),
    delivery_status  TEXT NOT NULL DEFAULT 'PENDING' CHECK (delivery_status IN ('PENDING','SENT','FAILED','SKIPPED')),
    delivered_at     DATETIME,
    delivery_error   TEXT NOT NULL DEFAULT '',
    created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at       DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (week_end > week_start),
    UNIQUE (tenant_id, driver_id, week_start)
);

CREATE INDEX IF NOT EXISTS idx_coaching_report_runs_status
    ON coaching_report_runs (status, week_start);
CREATE INDEX IF NOT EXISTS idx_coaching_reports_tenant_week
    ON coaching_reports (tenant_id, week_start);
CREATE INDEX IF NOT EXISTS idx_coaching_reports_driver_week
    ON coaching_reports (driver_id, week_start DESC);
CREATE INDEX IF NOT EXISTS idx_coaching_reports_delivery
    ON coaching_reports (delivery_status, created_at);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_report_runs_tenant_fk_insert
BEFORE INSERT ON coaching_report_runs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_report_runs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_report_runs_tenant_fk_update
BEFORE UPDATE OF tenant_id ON coaching_report_runs
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_report_runs.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_reports_tenant_fk_insert
BEFORE INSERT ON coaching_reports
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_reports.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_reports_tenant_fk_update
BEFORE UPDATE OF tenant_id ON coaching_reports
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_reports.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_reports_delivery;
DROP INDEX IF EXISTS idx_coaching_reports_driver_week;
DROP INDEX IF EXISTS idx_coaching_reports_tenant_week;
DROP INDEX IF EXISTS idx_coaching_report_runs_status;
DROP TABLE IF EXISTS coaching_reports;
DROP TABLE IF EXISTS coaching_report_runs;
