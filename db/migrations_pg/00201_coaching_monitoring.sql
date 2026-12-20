-- +goose Up
-- PG port of 00201_coaching_monitoring.sql
-- Post-coaching monitoring window per assignment (pre/post event counts).

CREATE TABLE IF NOT EXISTS coaching_monitor_windows (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL REFERENCES tenants(id),
    assignment_id   TEXT NOT NULL UNIQUE REFERENCES coaching_assignments(id) ON DELETE CASCADE,
    driver_id       TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    module_id       TEXT NOT NULL REFERENCES coaching_modules(id) ON DELETE CASCADE,
    window_start    TIMESTAMPTZ NOT NULL,
    window_end      TIMESTAMPTZ NOT NULL,
    pre_event_count INTEGER NOT NULL DEFAULT 0 CHECK (pre_event_count >= 0),
    post_event_count INTEGER NOT NULL DEFAULT 0 CHECK (post_event_count >= 0),
    outcome         TEXT NOT NULL DEFAULT 'PENDING' CHECK (outcome IN ('PENDING','IMPROVED','UNCHANGED','WORSENED','INSUFFICIENT_DATA')),
    evaluated_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (window_end > window_start)
);

CREATE INDEX IF NOT EXISTS idx_coaching_monitor_driver
    ON coaching_monitor_windows (tenant_id, driver_id, window_end DESC);
CREATE INDEX IF NOT EXISTS idx_coaching_monitor_outcome
    ON coaching_monitor_windows (tenant_id, outcome, evaluated_at);

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_monitor_outcome;
DROP INDEX IF EXISTS idx_coaching_monitor_driver;
DROP TABLE IF EXISTS coaching_monitor_windows;
