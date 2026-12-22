-- PG port of 00236_video_evidence_archive.sql
-- +goose Up
-- Court-admissible video evidence archive + face-match accountability.
-- INTEGER 0/1 is kept for the hold/mismatch flags so the Go repository scans
-- the same way on both engines (the app ships SQLite; PG is the mirror).

CREATE TABLE IF NOT EXISTS video_evidence (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    event_id            TEXT NOT NULL,
    vehicle_id          TEXT NOT NULL DEFAULT '',
    driver_id           TEXT,
    trip_id             TEXT,
    event_type          TEXT NOT NULL DEFAULT '',
    severity            TEXT NOT NULL DEFAULT '',
    event_time          TIMESTAMPTZ,
    clip_url            TEXT NOT NULL DEFAULT '',
    thumbnail_url       TEXT NOT NULL DEFAULT '',
    clip_sha256         TEXT NOT NULL DEFAULT '',
    thumbnail_sha256    TEXT NOT NULL DEFAULT '',
    snapshot_sha256     TEXT NOT NULL DEFAULT '',
    hash_scope          TEXT NOT NULL DEFAULT 'REFERENCE' CHECK (hash_scope IN ('REFERENCE')),
    retention_class     TEXT NOT NULL DEFAULT 'EVIDENCE' CHECK (retention_class IN ('EVIDENCE', 'LEGAL_HOLD', 'INSURANCE', 'AUTHORITY')),
    legal_hold          INTEGER NOT NULL DEFAULT 0 CHECK (legal_hold IN (0, 1)),
    legal_hold_reason   TEXT NOT NULL DEFAULT '',
    legal_hold_by       TEXT NOT NULL DEFAULT '',
    legal_hold_at       TIMESTAMPTZ,
    chain_head_hash     TEXT NOT NULL DEFAULT '',
    created_by          TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (event_id)
);

CREATE INDEX IF NOT EXISTS idx_video_evidence_tenant_created
    ON video_evidence(tenant_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_video_evidence_tenant_hold
    ON video_evidence(tenant_id, legal_hold);

CREATE TABLE IF NOT EXISTS video_evidence_chain (
    id                  TEXT PRIMARY KEY,
    evidence_id         TEXT NOT NULL REFERENCES video_evidence(id) ON DELETE CASCADE,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    seq                 INTEGER NOT NULL CHECK (seq > 0),
    action              TEXT NOT NULL,
    actor               TEXT NOT NULL DEFAULT '',
    detail              TEXT NOT NULL DEFAULT '',
    prev_hash           TEXT NOT NULL,
    hash                TEXT NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (evidence_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_video_evidence_chain_tenant
    ON video_evidence_chain(tenant_id, evidence_id, seq);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION video_evidence_chain_append_only() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'video evidence custody chain is append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE TRIGGER trg_video_evidence_chain_no_update
BEFORE UPDATE ON video_evidence_chain
FOR EACH ROW EXECUTE FUNCTION video_evidence_chain_append_only();
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE TRIGGER trg_video_evidence_chain_no_delete
BEFORE DELETE ON video_evidence_chain
FOR EACH ROW EXECUTE FUNCTION video_evidence_chain_append_only();
-- +goose StatementEnd

CREATE TABLE IF NOT EXISTS video_evidence_exports (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    evidence_ids        TEXT NOT NULL,
    format              TEXT NOT NULL DEFAULT 'ZIP' CHECK (format IN ('ZIP')),
    manifest_sha256     TEXT NOT NULL,
    archive_sha256      TEXT NOT NULL,
    exported_by         TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_video_evidence_exports_tenant
    ON video_evidence_exports(tenant_id, created_at DESC);

CREATE TABLE IF NOT EXISTS video_face_match_assessments (
    event_id            TEXT PRIMARY KEY REFERENCES video_safety_events(id) ON DELETE CASCADE,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    driver_id           TEXT,
    trip_id             TEXT,
    trip_driver_id      TEXT,
    driver_mismatch     INTEGER NOT NULL DEFAULT 0 CHECK (driver_mismatch IN (0, 1)),
    reason              TEXT NOT NULL DEFAULT '',
    face_embedding      TEXT,
    face_embedding_dim  INTEGER NOT NULL DEFAULT 0 CHECK (face_embedding_dim >= 0),
    face_embedding_model TEXT NOT NULL DEFAULT '',
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_video_face_match_tenant
    ON video_face_match_assessments(tenant_id, driver_mismatch);

-- +goose Down
DROP INDEX IF EXISTS idx_video_face_match_tenant;
DROP TABLE IF EXISTS video_face_match_assessments;
DROP INDEX IF EXISTS idx_video_evidence_exports_tenant;
DROP TABLE IF EXISTS video_evidence_exports;
DROP TRIGGER IF EXISTS trg_video_evidence_chain_no_delete ON video_evidence_chain;
DROP TRIGGER IF EXISTS trg_video_evidence_chain_no_update ON video_evidence_chain;
DROP FUNCTION IF EXISTS video_evidence_chain_append_only();
DROP INDEX IF EXISTS idx_video_evidence_chain_tenant;
DROP TABLE IF EXISTS video_evidence_chain;
DROP INDEX IF EXISTS idx_video_evidence_tenant_hold;
DROP INDEX IF EXISTS idx_video_evidence_tenant_created;
DROP TABLE IF EXISTS video_evidence;
