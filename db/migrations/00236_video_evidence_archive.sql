-- +goose Up
-- 00236: Court-admissible video evidence archive + face-match accountability.
--
-- Evidence snapshots the reviewed event's clip/thumbnail references with
-- SHA-256 hashes and keeps an append-only custody chain (prev_hash -> hash).
-- legal_hold blocks the 90-day video retention purge (internal/retention).
--
-- HONEST LIMIT: hashes cover the stored REFERENCES (URL strings) and the event
-- metadata snapshot, not the media bytes -- the media stays at the device /
-- partner URL. hash_scope records that so an export never overclaims.
--
-- Face embeddings are stored only as opaque camera output. This platform does
-- NOT perform biometric face recognition: no identity is inferred from the
-- vector, and driver_mismatch is a plain driver/trip assignment comparison.

CREATE TABLE IF NOT EXISTS video_evidence (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    event_id            TEXT NOT NULL,
    vehicle_id          TEXT NOT NULL DEFAULT '',
    driver_id           TEXT,
    trip_id             TEXT,
    event_type          TEXT NOT NULL DEFAULT '',
    severity            TEXT NOT NULL DEFAULT '',
    event_time          DATETIME,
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
    legal_hold_at       DATETIME,
    chain_head_hash     TEXT NOT NULL DEFAULT '',
    created_by          TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (event_id)
);

CREATE INDEX IF NOT EXISTS idx_video_evidence_tenant_created
    ON video_evidence(tenant_id, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_video_evidence_tenant_hold
    ON video_evidence(tenant_id, legal_hold);

-- Custody chain: append-only. The triggers refuse UPDATE/DELETE so a custody
-- history can never be rewritten in place, even by a future buggy caller.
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
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (evidence_id, seq)
);

CREATE INDEX IF NOT EXISTS idx_video_evidence_chain_tenant
    ON video_evidence_chain(tenant_id, evidence_id, seq);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_video_evidence_chain_no_update
BEFORE UPDATE ON video_evidence_chain
BEGIN
  SELECT RAISE(ABORT, 'video evidence custody chain is append-only');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_video_evidence_chain_no_delete
BEFORE DELETE ON video_evidence_chain
BEGIN
  SELECT RAISE(ABORT, 'video evidence custody chain is append-only');
END;
-- +goose StatementEnd

-- Export log: every manifest/zip handed to an insurer or authority.
CREATE TABLE IF NOT EXISTS video_evidence_exports (
    id                  TEXT PRIMARY KEY,
    tenant_id           TEXT NOT NULL REFERENCES tenants(id),
    evidence_ids        TEXT NOT NULL,
    format              TEXT NOT NULL DEFAULT 'ZIP' CHECK (format IN ('ZIP')),
    manifest_sha256     TEXT NOT NULL,
    archive_sha256      TEXT NOT NULL,
    exported_by         TEXT NOT NULL DEFAULT '',
    created_at          DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_video_evidence_exports_tenant
    ON video_evidence_exports(tenant_id, created_at DESC);

-- Face-match accountability (non-biometric). The camera's optional embedding
-- is stored as opaque JSON for a future, separately-authorized comparison; it
-- is never matched here and never turned into an identity claim.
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
    created_at          DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_video_face_match_tenant
    ON video_face_match_assessments(tenant_id, driver_mismatch);

-- +goose Down
DROP INDEX IF EXISTS idx_video_face_match_tenant;
DROP TABLE IF EXISTS video_face_match_assessments;
DROP INDEX IF EXISTS idx_video_evidence_exports_tenant;
DROP TABLE IF EXISTS video_evidence_exports;
DROP TRIGGER IF EXISTS trg_video_evidence_chain_no_delete;
DROP TRIGGER IF EXISTS trg_video_evidence_chain_no_update;
DROP INDEX IF EXISTS idx_video_evidence_chain_tenant;
DROP TABLE IF EXISTS video_evidence_chain;
DROP INDEX IF EXISTS idx_video_evidence_tenant_hold;
DROP INDEX IF EXISTS idx_video_evidence_tenant_created;
DROP TABLE IF EXISTS video_evidence;
