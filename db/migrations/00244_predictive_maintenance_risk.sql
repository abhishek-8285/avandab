-- +goose Up
-- 00244: predictive maintenance heuristic risk scores.
-- This is NOT machine learning: a deterministic weighted model over signals
-- already in the DB (DTCs, service staleness, overdue plans, harsh driving,
-- idle ratio, tyre CPKM, fuel-efficiency trend, breakdown history). Every
-- factor's weight, normalized value and contribution is stored with the
-- score so the result is explainable. Reuses the existing maintenance RBAC.

CREATE TABLE IF NOT EXISTS vehicle_risk_scores (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL,
    vehicle_id         TEXT NOT NULL,
    score              INTEGER NOT NULL CHECK (score BETWEEN 0 AND 100),
    band               TEXT NOT NULL CHECK (band IN ('low','medium','high','critical')),
    factors            TEXT NOT NULL DEFAULT '[]', -- JSON [{key,label,weight,normalized,contribution,detail}]
    recommended_action TEXT NOT NULL DEFAULT '',
    computed_at        DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, vehicle_id),
    FOREIGN KEY (vehicle_id) REFERENCES vehicles(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_vehicle_risk_scores_band
    ON vehicle_risk_scores (tenant_id, band, score DESC);
CREATE INDEX IF NOT EXISTS idx_vehicle_risk_scores_vehicle
    ON vehicle_risk_scores (tenant_id, vehicle_id);

-- Tenant FK triggers (00103 convention: SQLite cannot ALTER-ADD a FK).
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_risk_scores_tenant_fk_insert
BEFORE INSERT ON vehicle_risk_scores
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'vehicle_risk_scores.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_vehicle_risk_scores_tenant_fk_update
BEFORE UPDATE OF tenant_id ON vehicle_risk_scores
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'vehicle_risk_scores.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- Alert-pipeline rule for high/critical risk: the engine's dedup key
-- (source:alert_type:entity_id) plus a 24h cooldown keeps one open alert per
-- vehicle instead of one per recompute.
INSERT OR IGNORE INTO alert_sources (id, name, description) VALUES
 ('src_maintenance','maintenance','Predictive maintenance risk and service-due events');
INSERT OR IGNORE INTO alert_rules (id, source, alert_type, name, severity, threshold, threshold_unit, cooldown_seconds, storm_window_seconds, storm_batch_min, channel_routing) VALUES
 ('rule_predictive_maint','maintenance','predictive_maintenance_risk','Predictive Maintenance Risk','warning',80.0,'risk score',86400,300,3,'{"in_app":true}');

-- +goose Down
UPDATE alerts SET rule_id = NULL WHERE rule_id = 'rule_predictive_maint';
DELETE FROM alert_rules WHERE id = 'rule_predictive_maint';
DELETE FROM alert_sources WHERE id = 'src_maintenance';
DROP TRIGGER IF EXISTS trg_vehicle_risk_scores_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_vehicle_risk_scores_tenant_fk_insert;
DROP INDEX IF EXISTS idx_vehicle_risk_scores_vehicle;
DROP INDEX IF EXISTS idx_vehicle_risk_scores_band;
DROP TABLE IF EXISTS vehicle_risk_scores;
