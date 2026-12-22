-- PG port of 00249_controltower_recommendation_feedback.sql
-- +goose Up
-- 00249: Control Tower recommendation feedback (operator decisions on ranked
-- recommendations, incl. queued AI proposals). Tenant FK is a real
-- REFERENCES here; SQLite uses the 00103 trigger convention.

CREATE TABLE IF NOT EXISTS controltower_recommendation_feedback (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants(id),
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
    acted_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ct_rec_feedback_tenant_time
    ON controltower_recommendation_feedback (tenant_id, acted_at DESC);
CREATE INDEX IF NOT EXISTS idx_ct_rec_feedback_tenant_rec
    ON controltower_recommendation_feedback (tenant_id, recommendation_id);

-- +goose Down
DROP INDEX IF EXISTS idx_ct_rec_feedback_tenant_rec;
DROP INDEX IF EXISTS idx_ct_rec_feedback_tenant_time;
DROP TABLE IF EXISTS controltower_recommendation_feedback;
