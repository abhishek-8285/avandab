-- +goose Up
-- 00238: freight document verification runs (forged/tampered detection).
-- One immutable row per run: the normalised input, its hashes, the aggregated
-- verdict and the per-check findings JSON (the audit trail). Duplicate
-- detection reads the tenant-scoped fingerprint / attachment-hash indexes.
CREATE TABLE IF NOT EXISTS freight_document_verifications (
    id              TEXT PRIMARY KEY,
    tenant_id       TEXT NOT NULL,
    doc_type        TEXT NOT NULL CHECK (doc_type IN ('invoice', 'ewaybill', 'lr', 'pod')),
    document_number TEXT NOT NULL,
    document_date   TEXT NOT NULL DEFAULT '',
    party_gstin     TEXT NOT NULL DEFAULT '',
    supplier_state  TEXT NOT NULL DEFAULT '',
    vehicle_number  TEXT NOT NULL DEFAULT '',
    driver_ref      TEXT NOT NULL DEFAULT '',
    taxable_amount  REAL NOT NULL DEFAULT 0,
    tax_amount      REAL NOT NULL DEFAULT 0,
    line_total      REAL NOT NULL DEFAULT 0,
    total_amount    REAL NOT NULL DEFAULT 0,
    ewb_number      TEXT NOT NULL DEFAULT '',
    ewb_date        TEXT NOT NULL DEFAULT '',
    ewb_valid_until TEXT NOT NULL DEFAULT '',
    attachment_hash TEXT NOT NULL DEFAULT '',
    fingerprint     TEXT NOT NULL,
    input_hash      TEXT NOT NULL,
    verdict         TEXT NOT NULL CHECK (verdict IN ('PASS', 'SUSPECT', 'UNVERIFIED')),
    external_status TEXT NOT NULL DEFAULT '',
    findings_json   TEXT NOT NULL DEFAULT '[]',
    submitted_by    TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX IF NOT EXISTS idx_fdv_tenant_created
    ON freight_document_verifications (tenant_id, created_at DESC);
-- Duplicate invoice fingerprint (same number + date + amount + party) and a
-- reused POD attachment hash are flagged inside one tenant, never across.
CREATE INDEX IF NOT EXISTS idx_fdv_tenant_fingerprint
    ON freight_document_verifications (tenant_id, fingerprint);
CREATE INDEX IF NOT EXISTS idx_fdv_tenant_attachment
    ON freight_document_verifications (tenant_id, attachment_hash)
    WHERE attachment_hash != '';
CREATE INDEX IF NOT EXISTS idx_fdv_tenant_number
    ON freight_document_verifications (tenant_id, doc_type, document_number);

-- +goose Down
DROP INDEX IF EXISTS idx_fdv_tenant_number;
DROP INDEX IF EXISTS idx_fdv_tenant_attachment;
DROP INDEX IF EXISTS idx_fdv_tenant_fingerprint;
DROP INDEX IF EXISTS idx_fdv_tenant_created;
DROP TABLE IF EXISTS freight_document_verifications;
