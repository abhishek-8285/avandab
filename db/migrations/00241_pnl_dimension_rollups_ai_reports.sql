-- +goose Up
-- 00241: per-route / per-vehicle P&L rollups and persisted AI report drafts.
--
-- pnl_dimension_daily mirrors the pnl_daily snapshot pattern for dimensions:
-- one row per (tenant, day, dimension, dimension_id), refreshed from the
-- trip/cost sources and read back with an indexed range scan instead of
-- re-aggregating every trip per page.
--
-- pnl_ai_reports stores AI-drafted P&L narratives. A row is never "final"
-- until a human approves it (status pending_approval -> approved/rejected);
-- the snapshot hash pins the deterministic data the narrative was written
-- from, and ai_available records whether a model actually answered (fail
-- closed: false means the deterministic report only, never fabricated text).
CREATE TABLE IF NOT EXISTS pnl_dimension_daily (
    id               TEXT PRIMARY KEY,
    tenant_id        TEXT NOT NULL DEFAULT '1',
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
    created_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (tenant_id, snapshot_date, dimension, dimension_id)
);
CREATE INDEX IF NOT EXISTS idx_pnl_dim_tenant_dim_date
    ON pnl_dimension_daily (tenant_id, dimension, snapshot_date);

CREATE TABLE IF NOT EXISTS pnl_ai_reports (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL DEFAULT '1',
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
    approved_at     DATETIME,
    rejected_reason TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at      DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_pnl_ai_reports_tenant_status
    ON pnl_ai_reports (tenant_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_pnl_ai_reports_hash
    ON pnl_ai_reports (tenant_id, snapshot_hash);

-- Tenant FK enforcement per the 00103 convention (SQLite cannot add a real FK
-- to an existing table; triggers are the house rule).
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_pnl_dimension_daily_tenant_fk_insert
BEFORE INSERT ON pnl_dimension_daily
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'pnl_dimension_daily.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_pnl_dimension_daily_tenant_fk_update
BEFORE UPDATE OF tenant_id ON pnl_dimension_daily
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'pnl_dimension_daily.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_pnl_ai_reports_tenant_fk_insert
BEFORE INSERT ON pnl_ai_reports
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'pnl_ai_reports.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_pnl_ai_reports_tenant_fk_update
BEFORE UPDATE OF tenant_id ON pnl_ai_reports
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'pnl_ai_reports.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_pnl_ai_reports_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_pnl_ai_reports_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_pnl_dimension_daily_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_pnl_dimension_daily_tenant_fk_insert;
DROP INDEX IF EXISTS idx_pnl_ai_reports_hash;
DROP INDEX IF EXISTS idx_pnl_ai_reports_tenant_status;
DROP TABLE IF EXISTS pnl_ai_reports;
DROP INDEX IF EXISTS idx_pnl_dim_tenant_dim_date;
DROP TABLE IF EXISTS pnl_dimension_daily;
