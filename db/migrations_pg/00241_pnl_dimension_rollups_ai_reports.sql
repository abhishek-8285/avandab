-- PG port of 00241_pnl_dimension_rollups_ai_reports.sql
-- +goose Up
-- 00241: per-route / per-vehicle P&L rollups and persisted AI report drafts.
-- Same contract as the SQLite side; tenant integrity is a real FK here.
CREATE TABLE IF NOT EXISTS pnl_dimension_daily (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL DEFAULT '1' REFERENCES tenants(id),
    snapshot_date    DATE NOT NULL,
    dimension        TEXT NOT NULL CHECK (dimension IN ('route', 'vehicle')),
    dimension_id     TEXT NOT NULL,
    dimension_label  TEXT NOT NULL DEFAULT '',
    revenue          REAL NOT NULL DEFAULT 0.0,
    fuel_cost        REAL NOT NULL DEFAULT 0.0,
    kharcha_cost     REAL NOT NULL DEFAULT 0.0,
    settlement_cost  REAL NOT NULL DEFAULT 0.0,
    toll_cost        REAL NOT NULL DEFAULT 0.0,
    maintenance_cost REAL NOT NULL DEFAULT 0.0,
    direct_cost      REAL NOT NULL DEFAULT 0.0,
    margin           REAL NOT NULL DEFAULT 0.0,
    trip_count       INTEGER NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, snapshot_date, dimension, dimension_id)
);
CREATE INDEX IF NOT EXISTS idx_pnl_dim_tenant_dim_date
    ON pnl_dimension_daily (tenant_id, dimension, snapshot_date);

CREATE TABLE IF NOT EXISTS pnl_ai_reports (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL DEFAULT '1' REFERENCES tenants(id),
    title           TEXT NOT NULL DEFAULT '',
    dimension       TEXT NOT NULL DEFAULT 'all',
    from_date       DATE NOT NULL,
    to_date         DATE NOT NULL,
    filters_json    TEXT NOT NULL DEFAULT '{}',
    snapshot_json   TEXT NOT NULL DEFAULT '{}',
    snapshot_hash   TEXT NOT NULL,
    model           TEXT NOT NULL DEFAULT '',
    ai_available    INTEGER NOT NULL DEFAULT 0,
    narrative       TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'pending_approval'
                    CHECK (status IN ('pending_approval', 'approved', 'rejected')),
    requested_by    TEXT NOT NULL DEFAULT '',
    approved_by     TEXT NOT NULL DEFAULT '',
    approved_at     TIMESTAMPTZ,
    rejected_reason TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_pnl_ai_reports_tenant_status
    ON pnl_ai_reports (tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_pnl_ai_reports_hash
    ON pnl_ai_reports (tenant_id, snapshot_hash);

-- +goose Down
DROP INDEX IF EXISTS idx_pnl_ai_reports_hash;
DROP INDEX IF EXISTS idx_pnl_ai_reports_tenant_status;
DROP TABLE IF EXISTS pnl_ai_reports;
DROP INDEX IF EXISTS idx_pnl_dim_tenant_dim_date;
DROP TABLE IF EXISTS pnl_dimension_daily;
