-- +goose Up
-- PG port of 00198_coaching_weekly_reports.sql
-- Weekly coaching report runs + frozen per-driver/week report snapshots.

CREATE TABLE IF NOT EXISTS coaching_report_runs (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    week_start          TIMESTAMPTZ NOT NULL,
    week_end            TIMESTAMPTZ NOT NULL,
    status              TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','RUNNING','COMPLETED','PARTIAL','FAILED')),
    drivers_total       INTEGER NOT NULL DEFAULT 0 CHECK (drivers_total >= 0),
    drivers_processed   INTEGER NOT NULL DEFAULT 0 CHECK (drivers_processed >= 0),
    reports_generated   INTEGER NOT NULL DEFAULT 0 CHECK (reports_generated >= 0),
    reports_failed      INTEGER NOT NULL DEFAULT 0 CHECK (reports_failed >= 0),
    deliveries_sent     INTEGER NOT NULL DEFAULT 0 CHECK (deliveries_sent >= 0),
    deliveries_failed   INTEGER NOT NULL DEFAULT 0 CHECK (deliveries_failed >= 0),
    error               TEXT NOT NULL DEFAULT '',
    triggered_by        TEXT NOT NULL DEFAULT '',
    started_at          TIMESTAMPTZ,
    finished_at         TIMESTAMPTZ,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (week_end > week_start),
    UNIQUE (tenant_id, week_start)
);

CREATE TABLE IF NOT EXISTS coaching_reports (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL REFERENCES tenants(id),
    run_id           TEXT REFERENCES coaching_report_runs(id) ON DELETE SET NULL,
    driver_id        TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    week_start       TIMESTAMPTZ NOT NULL,
    week_end         TIMESTAMPTZ NOT NULL,
    content_json     TEXT NOT NULL DEFAULT '{}',
    content_hash     TEXT NOT NULL DEFAULT '',
    delivery_channel TEXT NOT NULL DEFAULT 'IN_APP' CHECK (delivery_channel IN ('IN_APP','EMAIL','WHATSAPP','SMS')),
    delivery_status  TEXT NOT NULL DEFAULT 'PENDING' CHECK (delivery_status IN ('PENDING','SENT','FAILED','SKIPPED')),
    delivered_at     TIMESTAMPTZ,
    delivery_error   TEXT NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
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

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_reports_delivery;
DROP INDEX IF EXISTS idx_coaching_reports_driver_week;
DROP INDEX IF EXISTS idx_coaching_reports_tenant_week;
DROP INDEX IF EXISTS idx_coaching_report_runs_status;
DROP TABLE IF EXISTS coaching_reports;
DROP TABLE IF EXISTS coaching_report_runs;
