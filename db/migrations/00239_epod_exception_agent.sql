-- +goose Up
-- 00239: ePOD exception agent - deterministic exception detection on POD
-- submission, accountability (responsible party), an SLA-driven resolution
-- loop and an append-only action audit per exception.
--
-- Exceptions are tenant-scoped rows; the partial unique index keeps one live
-- (open/acknowledged) exception per dedupe key so re-evaluating the same POD
-- never floods the queue. Resolved/dismissed rows stay as history.

CREATE TABLE IF NOT EXISTS epod_exceptions (
    id                TEXT PRIMARY KEY,
    tenant_id         TEXT NOT NULL REFERENCES tenants(id),
    trip_id           TEXT NOT NULL DEFAULT '',
    stop_id           TEXT NOT NULL DEFAULT '',
    exception_type    TEXT NOT NULL CHECK (exception_type IN (
        'missing_signature', 'missing_photo', 'duplicate_photo', 'otp_mismatch',
        'gps_mismatch', 'timestamp_before_arrival', 'timestamp_excessive_delay',
        'quantity_shortfall', 'duplicate_pod', 'suspicious_attachment')),
    severity          TEXT NOT NULL CHECK (severity IN ('low', 'medium', 'high', 'critical')),
    status            TEXT NOT NULL DEFAULT 'open'
                      CHECK (status IN ('open', 'acknowledged', 'resolved', 'dismissed')),
    -- responsible party: driver (location/time), consignee (signature/short),
    -- ops (duplicates/integrity).
    assigned_to       TEXT NOT NULL CHECK (assigned_to IN ('driver', 'consignee', 'ops')),
    evidence_json     TEXT NOT NULL DEFAULT '{}',
    dedupe_key        TEXT NOT NULL,
    pod_sha256        TEXT NOT NULL DEFAULT '',
    signature_sha256  TEXT NOT NULL DEFAULT '',
    sla_hours         INTEGER NOT NULL DEFAULT 24 CHECK (sla_hours > 0),
    due_at            DATETIME,
    escalated_at      DATETIME,
    alert_id          TEXT,
    resolution_action TEXT NOT NULL DEFAULT '',
    resolution_reason TEXT NOT NULL DEFAULT '',
    resolved_by       TEXT NOT NULL DEFAULT '',
    resolved_at       DATETIME,
    created_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at        DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_epod_exceptions_live
    ON epod_exceptions (tenant_id, dedupe_key)
    WHERE status IN ('open', 'acknowledged');
CREATE INDEX IF NOT EXISTS idx_epod_exceptions_queue
    ON epod_exceptions (tenant_id, status, severity, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_epod_exceptions_due
    ON epod_exceptions (tenant_id, due_at);
CREATE INDEX IF NOT EXISTS idx_epod_exceptions_stop
    ON epod_exceptions (tenant_id, stop_id);

-- Append-only audit trail: one row per detection, decision, escalation or AI
-- proposal. Triggers refuse UPDATE/DELETE so a resolution history can never
-- be rewritten in place.
CREATE TABLE IF NOT EXISTS epod_exception_actions (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    exception_id TEXT NOT NULL REFERENCES epod_exceptions(id) ON DELETE CASCADE,
    action       TEXT NOT NULL CHECK (action IN (
        'detected', 'acknowledged', 'request_repod', 'accept', 'dispute',
        'write_off', 'dismiss', 'escalated', 'ai_summary', 'ai_proposal')),
    reason       TEXT NOT NULL DEFAULT '',
    actor        TEXT NOT NULL DEFAULT 'system',
    created_at   DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_epod_actions_exception
    ON epod_exception_actions (tenant_id, exception_id, created_at);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_epod_actions_no_update
BEFORE UPDATE ON epod_exception_actions
BEGIN
  SELECT RAISE(ABORT, 'epod exception actions are append-only');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_epod_actions_no_delete
BEFORE DELETE ON epod_exception_actions
BEGIN
  SELECT RAISE(ABORT, 'epod exception actions are append-only');
END;
-- +goose StatementEnd

-- Alert pipeline seeds: the exceptions feed the canonical alerts engine under
-- its own source. The escalation schedule is what the existing Escalator runs
-- when an alert is left unhandled (reuse, not a second escalator).
INSERT OR IGNORE INTO alert_sources (id, name, description) VALUES
 ('src_epod', 'epod', 'ePOD exception and resolution-SLA events');

INSERT OR IGNORE INTO alert_rules
 (id, source, alert_type, name, severity, cooldown_seconds, storm_window_seconds,
  storm_batch_min, channel_routing, escalation_schedule) VALUES
 ('rule_epod_exception', 'epod', 'epod_exception', 'ePOD exception needs review',
  'critical', 300, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":3600,"target_role":"ops","channel":"in_app"}]'),
 ('rule_epod_sla_breach', 'epod', 'epod_sla_breach', 'ePOD exception SLA breached',
  'critical', 300, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":1800,"target_role":"ops","channel":"in_app"},{"after_seconds":7200,"target_role":"admin","channel":"in_app"}]');

-- +goose Down
DELETE FROM alert_rules WHERE id IN ('rule_epod_exception', 'rule_epod_sla_breach');
DELETE FROM alert_sources WHERE id = 'src_epod';
DROP TRIGGER IF EXISTS trg_epod_actions_no_delete;
DROP TRIGGER IF EXISTS trg_epod_actions_no_update;
DROP INDEX IF EXISTS idx_epod_actions_exception;
DROP TABLE IF EXISTS epod_exception_actions;
DROP INDEX IF EXISTS idx_epod_exceptions_stop;
DROP INDEX IF EXISTS idx_epod_exceptions_due;
DROP INDEX IF EXISTS idx_epod_exceptions_queue;
DROP INDEX IF EXISTS uq_epod_exceptions_live;
DROP TABLE IF EXISTS epod_exceptions;
