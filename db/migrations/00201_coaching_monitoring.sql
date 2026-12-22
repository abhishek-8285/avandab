-- +goose Up
-- 00201 - Post-coaching monitoring.
-- One evaluation window per assignment: risk events before vs after the
-- coaching, so the outcome is a measured delta and not a guess. Unique
-- assignment keeps a re-run updating the same window instead of duplicating it.

CREATE TABLE IF NOT EXISTS coaching_monitor_windows (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    assignment_id   TEXT NOT NULL UNIQUE REFERENCES coaching_assignments(id) ON DELETE CASCADE,
    driver_id       TEXT NOT NULL REFERENCES drivers(id) ON DELETE CASCADE,
    module_id       TEXT NOT NULL REFERENCES coaching_modules(id) ON DELETE CASCADE,
    window_start    DATETIME NOT NULL,
    window_end      DATETIME NOT NULL,
    pre_event_count INTEGER NOT NULL DEFAULT 0 CHECK (pre_event_count >= 0),
    post_event_count INTEGER NOT NULL DEFAULT 0 CHECK (post_event_count >= 0),
    outcome         TEXT NOT NULL DEFAULT 'PENDING' CHECK (outcome IN ('PENDING','IMPROVED','UNCHANGED','WORSENED','INSUFFICIENT_DATA')),
    evaluated_at    DATETIME,
    created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    CHECK (window_end > window_start)
);

CREATE INDEX IF NOT EXISTS idx_coaching_monitor_driver
    ON coaching_monitor_windows (tenant_id, driver_id, window_end DESC);
CREATE INDEX IF NOT EXISTS idx_coaching_monitor_outcome
    ON coaching_monitor_windows (tenant_id, outcome, evaluated_at);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_monitor_windows_tenant_fk_insert
BEFORE INSERT ON coaching_monitor_windows
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_monitor_windows.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_coaching_monitor_windows_tenant_fk_update
BEFORE UPDATE OF tenant_id ON coaching_monitor_windows
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for coaching_monitor_windows.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP INDEX IF EXISTS idx_coaching_monitor_outcome;
DROP INDEX IF EXISTS idx_coaching_monitor_driver;
DROP TABLE IF EXISTS coaching_monitor_windows;
