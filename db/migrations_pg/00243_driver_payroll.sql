-- PG port of 00243_driver_payroll.sql
-- +goose Up
-- 00243: driver payroll (attendance, tripsheet adjustments, budgets, salary
-- structures/runs/lines). Tenant FKs are real REFERENCES here (the SQLite side
-- uses the 00103 trigger convention). No new permissions: the routes reuse
-- settlements:read/write/approve.

CREATE TABLE IF NOT EXISTS driver_attendance (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    driver_id       TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    attendance_date TEXT NOT NULL,
    status          TEXT NOT NULL CHECK (status IN ('present','absent','leave','half_day','rest')),
    source          TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual','app')),
    notes           TEXT NOT NULL DEFAULT '',
    recorded_by     TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, driver_id, attendance_date)
);

CREATE INDEX IF NOT EXISTS idx_driver_attendance_period
    ON driver_attendance (tenant_id, driver_id, attendance_date);

CREATE TABLE IF NOT EXISTS payroll_tripsheet_adjustments (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL REFERENCES tenants(id),
    driver_id  TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    period     TEXT NOT NULL,
    kind       TEXT NOT NULL CHECK (kind IN ('bonus','deduction')),
    amount     REAL NOT NULL CHECK (amount > 0),
    reason     TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_payroll_tripsheet_adj_period
    ON payroll_tripsheet_adjustments (tenant_id, driver_id, period);

CREATE TABLE IF NOT EXISTS payroll_budgets (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL REFERENCES tenants(id),
    period     TEXT NOT NULL,
    category   TEXT NOT NULL CHECK (category IN ('driver_salary','fuel','maintenance','kharcha','other')),
    amount     REAL NOT NULL DEFAULT 0 CHECK (amount >= 0),
    notes      TEXT NOT NULL DEFAULT '',
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, period, category)
);

CREATE TABLE IF NOT EXISTS payroll_salary_structures (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL REFERENCES tenants(id),
    driver_id      TEXT NOT NULL DEFAULT '',
    base_monthly   REAL NOT NULL DEFAULT 0 CHECK (base_monthly >= 0),
    per_day        REAL NOT NULL DEFAULT 0 CHECK (per_day >= 0),
    per_km         REAL NOT NULL DEFAULT 0 CHECK (per_km >= 0),
    currency       TEXT NOT NULL DEFAULT 'INR',
    effective_from TEXT NOT NULL DEFAULT '',
    is_active      INTEGER NOT NULL DEFAULT 1 CHECK (is_active IN (0,1)),
    created_by     TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, driver_id)
);

CREATE TABLE IF NOT EXISTS payroll_salary_runs (
    id                     TEXT PRIMARY KEY,
    tenant_id              TEXT NOT NULL REFERENCES tenants(id),
    driver_id              TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    period                 TEXT NOT NULL,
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
    submitted_at           TIMESTAMPTZ,
    approved_by            TEXT NOT NULL DEFAULT '',
    approved_at            TIMESTAMPTZ,
    rejected_by            TEXT NOT NULL DEFAULT '',
    rejected_at            TIMESTAMPTZ,
    reject_reason          TEXT NOT NULL DEFAULT '',
    payout_instruction_id  TEXT NOT NULL DEFAULT '',
    paid_at                TIMESTAMPTZ,
    payslip_json           TEXT NOT NULL DEFAULT '{}',
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, driver_id, period)
);

CREATE INDEX IF NOT EXISTS idx_payroll_salary_runs_period
    ON payroll_salary_runs (tenant_id, period, status);

CREATE TABLE IF NOT EXISTS payroll_salary_lines (
    id         TEXT PRIMARY KEY,
    tenant_id  TEXT NOT NULL REFERENCES tenants(id),
    run_id     TEXT NOT NULL REFERENCES payroll_salary_runs(id) ON DELETE CASCADE,
    line_type  TEXT NOT NULL CHECK (line_type IN ('earning','deduction')),
    component  TEXT NOT NULL DEFAULT '',
    label      TEXT NOT NULL DEFAULT '',
    amount     REAL NOT NULL,
    ref_id     TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_payroll_salary_lines_run
    ON payroll_salary_lines (tenant_id, run_id);

-- +goose Down
DROP TABLE IF EXISTS payroll_salary_lines;
DROP TABLE IF EXISTS payroll_salary_runs;
DROP TABLE IF EXISTS payroll_salary_structures;
DROP TABLE IF EXISTS payroll_budgets;
DROP TABLE IF EXISTS payroll_tripsheet_adjustments;
DROP TABLE IF EXISTS driver_attendance;
