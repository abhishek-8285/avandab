-- +goose Up
-- 00241: driver payroll. Attendance feeds proration, the monthly tripsheet
-- aggregates trips read-only (adjustments are the only writable lines),
-- budgets track planned vs actual spend, and salary runs snapshot a
-- configurable structure into maker-checker approved payouts that reuse the
-- settlement/payout rail (no second payout path, no new permissions).

CREATE TABLE IF NOT EXISTS driver_attendance (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    driver_id       TEXT NOT NULL,
    attendance_date TEXT NOT NULL, -- YYYY-MM-DD
    status          TEXT NOT NULL CHECK (status IN ('present','absent','leave','half_day','rest')),
    source          TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual','app')),
    notes           TEXT NOT NULL DEFAULT '',
    recorded_by     TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, driver_id, attendance_date),
    FOREIGN KEY (driver_id) REFERENCES drivers(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_driver_attendance_period
    ON driver_attendance (tenant_id, driver_id, attendance_date);

CREATE TABLE IF NOT EXISTS payroll_tripsheet_adjustments (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL,
    driver_id  TEXT NOT NULL,
    period     TEXT NOT NULL, -- YYYY-MM
    kind       TEXT NOT NULL CHECK (kind IN ('bonus','deduction')),
    amount     REAL NOT NULL CHECK (amount > 0),
    reason     TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (driver_id) REFERENCES drivers(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_payroll_tripsheet_adj_period
    ON payroll_tripsheet_adjustments (tenant_id, driver_id, period);

CREATE TABLE IF NOT EXISTS payroll_budgets (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL,
    period     TEXT NOT NULL, -- YYYY-MM
    category   TEXT NOT NULL CHECK (category IN ('driver_salary','fuel','maintenance','kharcha','other')),
    amount     REAL NOT NULL DEFAULT 0 CHECK (amount >= 0),
    notes      TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, period, category)
);

CREATE TABLE IF NOT EXISTS payroll_salary_structures (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    driver_id      TEXT NOT NULL DEFAULT '', -- '' = tenant default
    base_monthly   REAL NOT NULL DEFAULT 0 CHECK (base_monthly >= 0),
    per_day        REAL NOT NULL DEFAULT 0 CHECK (per_day >= 0),
    per_km         REAL NOT NULL DEFAULT 0 CHECK (per_km >= 0),
    currency       TEXT NOT NULL DEFAULT 'INR',
    effective_from TEXT NOT NULL DEFAULT '', -- YYYY-MM-DD
    is_active      INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0,1)),
    created_by     TEXT NOT NULL DEFAULT '',
    created_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, driver_id)
);

CREATE TABLE IF NOT EXISTS payroll_salary_runs (
    id                     TEXT PRIMARY KEY,
    tenant_id              TEXT NOT NULL,
    driver_id              TEXT NOT NULL,
    period                 TEXT NOT NULL, -- YYYY-MM
    structure_id           TEXT NOT NULL DEFAULT '',
    base_amount            REAL NOT NULL DEFAULT 0,
    per_day_amount         REAL NOT NULL DEFAULT 0,
    per_km_amount          REAL NOT NULL DEFAULT 0,
    days_in_month          INTEGER NOT NULL DEFAULT 0,
    payable_days           REAL NOT NULL DEFAULT 0,
    total_km               REAL NOT NULL DEFAULT 0,
    bonus_amount           REAL NOT NULL DEFAULT 0,
    penalties_deducted     REAL NOT NULL DEFAULT 0,
    advances_deducted      REAL NOT NULL DEFAULT 0,
    gross_amount           REAL NOT NULL DEFAULT 0,
    total_deductions       REAL NOT NULL DEFAULT 0,
    net_amount             REAL NOT NULL DEFAULT 0,
    status                 TEXT NOT NULL DEFAULT 'draft'
                           CHECK (status IN ('draft','pending_approval','approved','rejected','paid','failed')),
    created_by             TEXT NOT NULL DEFAULT '',
    submitted_at           DATETIME,
    approved_by            TEXT NOT NULL DEFAULT '',
    approved_at            DATETIME,
    rejected_by            TEXT NOT NULL DEFAULT '',
    rejected_at            DATETIME,
    reject_reason          TEXT NOT NULL DEFAULT '',
    payout_instruction_id  TEXT NOT NULL DEFAULT '',
    paid_at                DATETIME,
    payslip_json           TEXT NOT NULL DEFAULT '{}',
    created_at             DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at             DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, driver_id, period),
    FOREIGN KEY (driver_id) REFERENCES drivers(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_payroll_salary_runs_period
    ON payroll_salary_runs (tenant_id, period, status);

CREATE TABLE IF NOT EXISTS payroll_salary_lines (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL,
    run_id     TEXT NOT NULL,
    line_type  TEXT NOT NULL CHECK (line_type IN ('earning','deduction')),
    component  TEXT NOT NULL DEFAULT '',
    label      TEXT NOT NULL DEFAULT '',
    amount     REAL NOT NULL, -- signed: earnings positive, deductions negative
    ref_id     TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (run_id) REFERENCES payroll_salary_runs(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_payroll_salary_lines_run
    ON payroll_salary_lines (tenant_id, run_id);

-- Tenant FK enforcement per the 00103 convention (triggers, not ALTER FKs).
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_driver_attendance_tenant_fk_insert
BEFORE INSERT ON driver_attendance
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'driver_attendance.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_driver_attendance_tenant_fk_update
BEFORE UPDATE OF tenant_id ON driver_attendance
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'driver_attendance.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_tripsheet_adj_tenant_fk_insert
BEFORE INSERT ON payroll_tripsheet_adjustments
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_tripsheet_adjustments.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_tripsheet_adj_tenant_fk_update
BEFORE UPDATE OF tenant_id ON payroll_tripsheet_adjustments
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_tripsheet_adjustments.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_budgets_tenant_fk_insert
BEFORE INSERT ON payroll_budgets
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_budgets.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_budgets_tenant_fk_update
BEFORE UPDATE OF tenant_id ON payroll_budgets
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_budgets.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_salary_structures_tenant_fk_insert
BEFORE INSERT ON payroll_salary_structures
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_salary_structures.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_salary_structures_tenant_fk_update
BEFORE UPDATE OF tenant_id ON payroll_salary_structures
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_salary_structures.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_salary_runs_tenant_fk_insert
BEFORE INSERT ON payroll_salary_runs
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_salary_runs.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_salary_runs_tenant_fk_update
BEFORE UPDATE OF tenant_id ON payroll_salary_runs
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_salary_runs.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_salary_lines_tenant_fk_insert
BEFORE INSERT ON payroll_salary_lines
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_salary_lines.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payroll_salary_lines_tenant_fk_update
BEFORE UPDATE OF tenant_id ON payroll_salary_lines
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payroll_salary_lines.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_payroll_salary_lines_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_payroll_salary_lines_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_payroll_salary_runs_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_payroll_salary_runs_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_payroll_salary_structures_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_payroll_salary_structures_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_payroll_budgets_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_payroll_budgets_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_payroll_tripsheet_adj_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_payroll_tripsheet_adj_tenant_fk_insert;
DROP TRIGGER IF EXISTS trg_driver_attendance_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_driver_attendance_tenant_fk_insert;
DROP INDEX IF EXISTS idx_payroll_salary_lines_run;
DROP TABLE IF EXISTS payroll_salary_lines;
DROP INDEX IF EXISTS idx_payroll_salary_runs_period;
DROP TABLE IF EXISTS payroll_salary_runs;
DROP TABLE IF EXISTS payroll_salary_structures;
DROP TABLE IF EXISTS payroll_budgets;
DROP INDEX IF EXISTS idx_payroll_tripsheet_adj_period;
DROP TABLE IF EXISTS payroll_tripsheet_adjustments;
DROP INDEX IF EXISTS idx_driver_attendance_period;
DROP TABLE IF EXISTS driver_attendance;
