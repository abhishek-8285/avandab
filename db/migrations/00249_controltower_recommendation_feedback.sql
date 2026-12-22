-- +goose Up
-- 00249: Control Tower recommendation feedback. Persists operator decisions
-- (applied / dismissed / queued for approval) on the ranked recommendations so
-- future ranking can be tuned and every AI-proposed action has an audit trail.
-- No new permissions: reading/writing feedback rides the cockpit's existing
-- trips:read (plus trips:assign / alerts:update for the underlying action).

CREATE TABLE IF NOT EXISTS controltower_recommendation_feedback (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL,
    recommendation_id  TEXT NOT NULL,
    kind               TEXT NOT NULL DEFAULT '',
    status             TEXT NOT NULL CHECK (status IN ('applied','dismissed','queued')),
    action_type        TEXT NOT NULL DEFAULT '',
    entity_type        TEXT NOT NULL DEFAULT '',
    entity_id          TEXT NOT NULL DEFAULT '',
    ai_assisted        INTEGER NOT NULL DEFAULT 0 CHECK (ai_assisted IN (0,1)),
    model              TEXT NOT NULL DEFAULT '',
    reason             TEXT NOT NULL DEFAULT '',
    acted_by           TEXT NOT NULL DEFAULT '',
    acted_by_name      TEXT NOT NULL DEFAULT '',
    approval_action_id TEXT NOT NULL DEFAULT '',
    acted_at           DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_ct_rec_feedback_tenant_time
    ON controltower_recommendation_feedback (tenant_id, acted_at DESC);
CREATE INDEX IF NOT EXISTS idx_ct_rec_feedback_tenant_rec
    ON controltower_recommendation_feedback (tenant_id, recommendation_id);

-- Tenant FK triggers (00103 convention: SQLite cannot ALTER-ADD a FK).
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_ct_rec_feedback_tenant_fk_insert
BEFORE INSERT ON controltower_recommendation_feedback
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'controltower_recommendation_feedback.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_ct_rec_feedback_tenant_fk_update
BEFORE UPDATE OF tenant_id ON controltower_recommendation_feedback
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'controltower_recommendation_feedback.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_ct_rec_feedback_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_ct_rec_feedback_tenant_fk_insert;
DROP INDEX IF EXISTS idx_ct_rec_feedback_tenant_rec;
DROP INDEX IF EXISTS idx_ct_rec_feedback_tenant_time;
DROP TABLE IF EXISTS controltower_recommendation_feedback;
