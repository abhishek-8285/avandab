-- +goose Up
-- 00223: Vehicle lockdown state machine + immutable command transition audit.
-- command_type is an app-enforced enum: the legacy 00137 CHECK still lists the
-- AV command set, so LOCKDOWN/UNLOCK rows are written by the app only after a
-- later CHECK widening. The in-flight unique index already reserves the slot.

CREATE TABLE IF NOT EXISTS vehicle_lockdown_states (
    vehicle_id        TEXT PRIMARY KEY REFERENCES vehicles(id) ON DELETE CASCADE,
    tenant_id         TEXT NOT NULL,
    status            TEXT NOT NULL DEFAULT 'clear'
                      CHECK (status IN ('clear', 'lock_requested', 'locked', 'unlock_requested', 'released')),
    reason            TEXT NOT NULL DEFAULT '',
    source_alert_id   TEXT REFERENCES alerts(id) ON DELETE SET NULL,
    active_command_id TEXT REFERENCES vehicle_commands(id) ON DELETE SET NULL,
    locked_at         DATETIME,
    unlocked_at       DATETIME,
    last_command_at   DATETIME,
    created_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at        DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_vehicle_lockdown_states_tenant_status
    ON vehicle_lockdown_states (tenant_id, status);
CREATE INDEX IF NOT EXISTS idx_vehicle_lockdown_states_command
    ON vehicle_lockdown_states (active_command_id);

-- Append-only audit: rows are inserted on every command transition and never
-- updated or deleted by the application.
CREATE TABLE IF NOT EXISTS vehicle_command_events (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL,
    command_id   TEXT NOT NULL REFERENCES vehicle_commands(id) ON DELETE CASCADE,
    vehicle_id   TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    event_type   TEXT NOT NULL CHECK (event_type IN (
        'requested', 'approved', 'rejected', 'dispatched', 'acknowledged',
        'executed', 'failed', 'cancelled', 'expired', 'overridden'
    )),
    from_status  TEXT CHECK (from_status IS NULL OR from_status IN (
        'pending', 'transmitted', 'acknowledged', 'executed', 'failed', 'cancelled'
    )),
    to_status    TEXT CHECK (to_status IS NULL OR to_status IN (
        'pending', 'transmitted', 'acknowledged', 'executed', 'failed', 'cancelled'
    )),
    actor        TEXT NOT NULL DEFAULT '',
    details_json TEXT NOT NULL DEFAULT '{}',
    occurred_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    created_at   DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_vehicle_command_events_command
    ON vehicle_command_events (command_id, occurred_at);
CREATE INDEX IF NOT EXISTS idx_vehicle_command_events_vehicle
    ON vehicle_command_events (tenant_id, vehicle_id, occurred_at DESC);

-- Command lifecycle metadata. All nullable so the existing wide table is
-- extended in place; values are app-enforced (approval_status, request_mode,
-- reason_code, result_code have no DB enum until the command CHECK is widened).
ALTER TABLE vehicle_commands ADD COLUMN reason_code TEXT;
ALTER TABLE vehicle_commands ADD COLUMN source_alert_id TEXT;
ALTER TABLE vehicle_commands ADD COLUMN request_mode TEXT;
ALTER TABLE vehicle_commands ADD COLUMN approval_status TEXT;
ALTER TABLE vehicle_commands ADD COLUMN approved_by TEXT;
ALTER TABLE vehicle_commands ADD COLUMN approved_at DATETIME;
ALTER TABLE vehicle_commands ADD COLUMN approval_note TEXT;
ALTER TABLE vehicle_commands ADD COLUMN dispatched_at DATETIME;
ALTER TABLE vehicle_commands ADD COLUMN attempt_count INTEGER;
ALTER TABLE vehicle_commands ADD COLUMN last_attempt_at DATETIME;
ALTER TABLE vehicle_commands ADD COLUMN device_command_id TEXT;
ALTER TABLE vehicle_commands ADD COLUMN result_code TEXT;
ALTER TABLE vehicle_commands ADD COLUMN override_of_command_id TEXT;
ALTER TABLE vehicle_commands ADD COLUMN expires_at DATETIME;

CREATE UNIQUE INDEX IF NOT EXISTS uq_vehicle_commands_inflight_lockdown
    ON vehicle_commands (vehicle_id)
    WHERE command_type IN ('LOCKDOWN', 'UNLOCK')
      AND status IN ('pending', 'transmitted', 'acknowledged');

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_lockdown_states_tenant_fk_insert
BEFORE INSERT ON vehicle_lockdown_states
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_lockdown_states.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_lockdown_states_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_lockdown_states
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_lockdown_states.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_command_events_tenant_fk_insert
BEFORE INSERT ON vehicle_command_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_command_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_command_events_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_command_events
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_command_events.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS vehicle_command_events;
DROP TABLE IF EXISTS vehicle_lockdown_states;
DROP INDEX IF EXISTS uq_vehicle_commands_inflight_lockdown;
ALTER TABLE vehicle_commands DROP COLUMN expires_at;
ALTER TABLE vehicle_commands DROP COLUMN override_of_command_id;
ALTER TABLE vehicle_commands DROP COLUMN result_code;
ALTER TABLE vehicle_commands DROP COLUMN device_command_id;
ALTER TABLE vehicle_commands DROP COLUMN last_attempt_at;
ALTER TABLE vehicle_commands DROP COLUMN attempt_count;
ALTER TABLE vehicle_commands DROP COLUMN dispatched_at;
ALTER TABLE vehicle_commands DROP COLUMN approval_note;
ALTER TABLE vehicle_commands DROP COLUMN approved_at;
ALTER TABLE vehicle_commands DROP COLUMN approved_by;
ALTER TABLE vehicle_commands DROP COLUMN approval_status;
ALTER TABLE vehicle_commands DROP COLUMN request_mode;
ALTER TABLE vehicle_commands DROP COLUMN source_alert_id;
ALTER TABLE vehicle_commands DROP COLUMN reason_code;
