-- PG port of 00239_epod_exception_agent.sql
-- +goose Up
-- ePOD exception agent: exception queue, accountability, SLA resolution loop
-- and an append-only action audit. The SQLite chain is authoritative; this is
-- the faithful PG mirror (TIMESTAMPTZ, NOW(), plpgsql triggers).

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
    assigned_to       TEXT NOT NULL CHECK (assigned_to IN ('driver', 'consignee', 'ops')),
    evidence_json     TEXT NOT NULL DEFAULT '{}',
    dedupe_key        TEXT NOT NULL,
    pod_sha256        TEXT NOT NULL DEFAULT '',
    signature_sha256  TEXT NOT NULL DEFAULT '',
    sla_hours         INTEGER NOT NULL DEFAULT 24 CHECK (sla_hours > 0),
    due_at            TIMESTAMPTZ,
    escalated_at      TIMESTAMPTZ,
    alert_id          TEXT,
    resolution_action TEXT NOT NULL DEFAULT '',
    resolution_reason TEXT NOT NULL DEFAULT '',
    resolved_by       TEXT NOT NULL DEFAULT '',
    resolved_at       TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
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

CREATE TABLE IF NOT EXISTS epod_exception_actions (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL REFERENCES tenants(id),
    exception_id TEXT NOT NULL REFERENCES epod_exceptions(id) ON DELETE CASCADE,
    action       TEXT NOT NULL CHECK (action IN (
        'detected', 'acknowledged', 'request_repod', 'accept', 'dispute',
        'write_off', 'dismiss', 'escalated', 'ai_summary', 'ai_proposal')),
    reason       TEXT NOT NULL DEFAULT '',
    actor        TEXT NOT NULL DEFAULT 'system',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_epod_actions_exception
    ON epod_exception_actions (tenant_id, exception_id, created_at);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION epod_actions_append_only() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'epod exception actions are append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER trg_epod_actions_no_update
BEFORE UPDATE ON epod_exception_actions
FOR EACH ROW EXECUTE FUNCTION epod_actions_append_only();
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER trg_epod_actions_no_delete
BEFORE DELETE ON epod_exception_actions
FOR EACH ROW EXECUTE FUNCTION epod_actions_append_only();
-- +goose StatementEnd

INSERT INTO alert_sources (id, name, description) VALUES
 ('src_epod', 'epod', 'ePOD exception and resolution-SLA events')
ON CONFLICT DO NOTHING;

INSERT INTO alert_rules
 (id, source, alert_type, name, severity, cooldown_seconds, storm_window_seconds,
  storm_batch_min, channel_routing, escalation_schedule) VALUES
 ('rule_epod_exception', 'epod', 'epod_exception', 'ePOD exception needs review',
  'critical', 300, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":3600,"target_role":"ops","channel":"in_app"}]'),
 ('rule_epod_sla_breach', 'epod', 'epod_sla_breach', 'ePOD exception SLA breached',
  'critical', 300, 60, 3, '{"in_app":true,"telegram":["critical","blocker"]}',
  '[{"after_seconds":1800,"target_role":"ops","channel":"in_app"},{"after_seconds":7200,"target_role":"admin","channel":"in_app"}]')
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM alert_rules WHERE id IN ('rule_epod_exception', 'rule_epod_sla_breach');
DELETE FROM alert_sources WHERE id = 'src_epod';
DROP TRIGGER IF EXISTS trg_epod_actions_no_delete ON epod_exception_actions;
DROP TRIGGER IF EXISTS trg_epod_actions_no_update ON epod_exception_actions;
DROP FUNCTION IF EXISTS epod_actions_append_only();
DROP INDEX IF EXISTS idx_epod_actions_exception;
DROP TABLE IF EXISTS epod_exception_actions;
DROP INDEX IF EXISTS idx_epod_exceptions_stop;
DROP INDEX IF EXISTS idx_epod_exceptions_due;
DROP INDEX IF EXISTS idx_epod_exceptions_queue;
DROP INDEX IF EXISTS uq_epod_exceptions_live;
DROP TABLE IF EXISTS epod_exceptions;
