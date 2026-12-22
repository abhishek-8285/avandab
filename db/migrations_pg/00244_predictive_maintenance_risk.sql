-- PG port of 00244_predictive_maintenance_risk.sql
-- +goose Up
-- Predictive maintenance heuristic risk scores (deterministic weighted
-- factors, not ML). Tenant FKs are real REFERENCES here; the SQLite side uses
-- the 00103 trigger convention. Reuses the existing maintenance RBAC.

CREATE TABLE IF NOT EXISTS vehicle_risk_scores (
    id                 TEXT PRIMARY KEY,
    tenant_id          TEXT NOT NULL REFERENCES tenants(id),
    vehicle_id         TEXT NOT NULL REFERENCES vehicles(id) ON DELETE CASCADE,
    score              INTEGER NOT NULL CHECK (score BETWEEN 0 AND 100),
    band               TEXT NOT NULL CHECK (band IN ('low','medium','high','critical')),
    factors            TEXT NOT NULL DEFAULT '[]',
    recommended_action TEXT NOT NULL DEFAULT '',
    computed_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, vehicle_id)
);

CREATE INDEX IF NOT EXISTS idx_vehicle_risk_scores_band
    ON vehicle_risk_scores (tenant_id, band, score DESC);
CREATE INDEX IF NOT EXISTS idx_vehicle_risk_scores_vehicle
    ON vehicle_risk_scores (tenant_id, vehicle_id);

INSERT INTO alert_sources (id, name, description) VALUES
 ('src_maintenance','maintenance','Predictive maintenance risk and service-due events')
ON CONFLICT DO NOTHING;
INSERT INTO alert_rules (id, source, alert_type, name, severity, threshold, threshold_unit, cooldown_seconds, storm_window_seconds, storm_batch_min, channel_routing) VALUES
 ('rule_predictive_maint','maintenance','predictive_maintenance_risk','Predictive Maintenance Risk','warning',80.0,'risk score',86400,300,3,'{"in_app":true}')
ON CONFLICT DO NOTHING;

-- +goose Down
UPDATE alerts SET rule_id = NULL WHERE rule_id = 'rule_predictive_maint';
DELETE FROM alert_rules WHERE id = 'rule_predictive_maint';
DELETE FROM alert_sources WHERE id = 'src_maintenance';
DROP INDEX IF EXISTS idx_vehicle_risk_scores_vehicle;
DROP INDEX IF EXISTS idx_vehicle_risk_scores_band;
DROP TABLE IF EXISTS vehicle_risk_scores;
