-- +goose Up
-- +goose NO TRANSACTION
-- 00230: vehicle_commands.command_type gains 'LOCKDOWN' and 'UNLOCK' so the
-- lockdown service persists the real intent instead of mapping it onto
-- E_STOP/RESUME_MISSION. The partial unique index
-- uq_vehicle_commands_inflight_lockdown (00223) keys on those values, so it
-- only becomes effective once the CHECK accepts them.
-- SQLite cannot alter a CHECK: rebuild the table (00192 pattern).
--
-- NO TRANSACTION + PRAGMA foreign_keys=OFF is REQUIRED: vehicle_commands is a
-- referenced parent (vehicle_command_events.command_id ON DELETE CASCADE,
-- vehicle_lockdown_states.active_command_id ON DELETE SET NULL). With FK
-- enforcement ON, DROP TABLE would delete the audit rows or abort the
-- migration. Children keep their rows because the rebuild preserves every id.
PRAGMA foreign_keys=OFF;

CREATE TABLE vehicle_commands_rebuild_00230 (
    id                TEXT PRIMARY KEY,
    tenant_id         TEXT NOT NULL DEFAULT '1',
    vehicle_id        TEXT NOT NULL,
    command_type      TEXT NOT NULL CHECK (command_type IN ('E_STOP', 'HOLD_POSITION', 'RESUME_MISSION', 'SET_SPEED_LIMIT', 'REROUTE', 'RETURN_TO_BASE', 'LOCKDOWN', 'UNLOCK')),
    parameters_json   TEXT NOT NULL DEFAULT '{}',
    status            TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'transmitted', 'acknowledged', 'executed', 'failed', 'cancelled')),
    issued_by         TEXT NOT NULL,
    created_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    acknowledged_at   DATETIME,
    executed_at       DATETIME,
    error_message     TEXT,
    reason_code       TEXT,
    source_alert_id   TEXT,
    request_mode      TEXT,
    approval_status   TEXT,
    approved_by       TEXT,
    approved_at       DATETIME,
    approval_note     TEXT,
    dispatched_at     DATETIME,
    attempt_count     INTEGER,
    last_attempt_at   DATETIME,
    device_command_id TEXT,
    result_code       TEXT,
    override_of_command_id TEXT,
    expires_at        DATETIME,
    FOREIGN KEY (vehicle_id) REFERENCES vehicles(id) ON DELETE CASCADE
);

INSERT INTO vehicle_commands_rebuild_00230 (id, tenant_id, vehicle_id, command_type, parameters_json, status, issued_by, created_at, acknowledged_at, executed_at, error_message, reason_code, source_alert_id, request_mode, approval_status, approved_by, approved_at, approval_note, dispatched_at, attempt_count, last_attempt_at, device_command_id, result_code, override_of_command_id, expires_at)
SELECT id, tenant_id, vehicle_id, command_type, parameters_json, status, issued_by, created_at, acknowledged_at, executed_at, error_message, reason_code, source_alert_id, request_mode, approval_status, approved_by, approved_at, approval_note, dispatched_at, attempt_count, last_attempt_at, device_command_id, result_code, override_of_command_id, expires_at FROM vehicle_commands;
DROP TABLE vehicle_commands;
ALTER TABLE vehicle_commands_rebuild_00230 RENAME TO vehicle_commands;

CREATE INDEX idx_vehicle_commands_tenant_veh ON vehicle_commands(tenant_id, vehicle_id, created_at DESC);
CREATE INDEX idx_vehicle_commands_status ON vehicle_commands(status);
-- 00223 keyed this on vehicle_id alone, which the override flow cannot satisfy:
-- an UNLOCK is necessarily created while the LOCKDOWN it releases is still
-- acknowledged (both match the predicate). Key on command_type instead: at most
-- one in-flight command per vehicle and type, so duplicates of either are
-- blocked while the lockdown/unlock pair can coexist.
CREATE UNIQUE INDEX uq_vehicle_commands_inflight_lockdown
    ON vehicle_commands (vehicle_id, command_type)
    WHERE command_type IN ('LOCKDOWN', 'UNLOCK')
      AND status IN ('pending', 'transmitted', 'acknowledged');

-- +goose StatementBegin
CREATE TRIGGER trg_vehicle_commands_tenant_fk_insert
BEFORE INSERT ON vehicle_commands
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_commands.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER trg_vehicle_commands_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_commands
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_commands.tenant_id') END;
END;
-- +goose StatementEnd

-- Restore ambient default (see Up tail comment); boot re-establishes ON.
PRAGMA foreign_keys=OFF;

-- +goose Down
-- +goose NO TRANSACTION
-- Restore the 00137 CHECK. LOCKDOWN/UNLOCK rows are mapped back to the legacy
-- physical types the pre-00230 service wrote; request_mode keeps the real
-- intent, so no information is lost.
PRAGMA foreign_keys=OFF;

CREATE TABLE vehicle_commands_down_00230 (
    id                TEXT PRIMARY KEY,
    tenant_id         TEXT NOT NULL DEFAULT '1',
    vehicle_id        TEXT NOT NULL,
    command_type      TEXT NOT NULL CHECK (command_type IN ('E_STOP', 'HOLD_POSITION', 'RESUME_MISSION', 'SET_SPEED_LIMIT', 'REROUTE', 'RETURN_TO_BASE')),
    parameters_json   TEXT NOT NULL DEFAULT '{}',
    status            TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'transmitted', 'acknowledged', 'executed', 'failed', 'cancelled')),
    issued_by         TEXT NOT NULL,
    created_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    acknowledged_at   DATETIME,
    executed_at       DATETIME,
    error_message     TEXT,
    reason_code       TEXT,
    source_alert_id   TEXT,
    request_mode      TEXT,
    approval_status   TEXT,
    approved_by       TEXT,
    approved_at       DATETIME,
    approval_note     TEXT,
    dispatched_at     DATETIME,
    attempt_count     INTEGER,
    last_attempt_at   DATETIME,
    device_command_id TEXT,
    result_code       TEXT,
    override_of_command_id TEXT,
    expires_at        DATETIME,
    FOREIGN KEY (vehicle_id) REFERENCES vehicles(id) ON DELETE CASCADE
);

INSERT INTO vehicle_commands_down_00230 (id, tenant_id, vehicle_id, command_type, parameters_json, status, issued_by, created_at, acknowledged_at, executed_at, error_message, reason_code, source_alert_id, request_mode, approval_status, approved_by, approved_at, approval_note, dispatched_at, attempt_count, last_attempt_at, device_command_id, result_code, override_of_command_id, expires_at)
SELECT id, tenant_id, vehicle_id,
       CASE command_type WHEN 'LOCKDOWN' THEN 'E_STOP' WHEN 'UNLOCK' THEN 'RESUME_MISSION' ELSE command_type END,
       parameters_json, status, issued_by, created_at, acknowledged_at, executed_at, error_message, reason_code, source_alert_id, request_mode, approval_status, approved_by, approved_at, approval_note, dispatched_at, attempt_count, last_attempt_at, device_command_id, result_code, override_of_command_id, expires_at
FROM vehicle_commands;
DROP TABLE vehicle_commands;
ALTER TABLE vehicle_commands_down_00230 RENAME TO vehicle_commands;

CREATE INDEX idx_vehicle_commands_tenant_veh ON vehicle_commands(tenant_id, vehicle_id, created_at DESC);
CREATE INDEX idx_vehicle_commands_status ON vehicle_commands(status);
-- 00223's index: predicate matches nothing after the remap, exactly as before 00230.
CREATE UNIQUE INDEX uq_vehicle_commands_inflight_lockdown
    ON vehicle_commands (vehicle_id)
    WHERE command_type IN ('LOCKDOWN', 'UNLOCK')
      AND status IN ('pending', 'transmitted', 'acknowledged');

-- +goose StatementBegin
CREATE TRIGGER trg_vehicle_commands_tenant_fk_insert
BEFORE INSERT ON vehicle_commands
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_commands.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER trg_vehicle_commands_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_commands
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for vehicle_commands.tenant_id') END;
END;
-- +goose StatementEnd

PRAGMA foreign_keys=OFF;
