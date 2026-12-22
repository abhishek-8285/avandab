-- PG port of 00250_payment_requests.sql
-- +goose Up
-- 00250: automated payment-request messaging. Tenant FKs are real REFERENCES
-- here; SQLite uses the 00103 trigger convention. Money is minor units.
CREATE TABLE IF NOT EXISTS payment_requests (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL REFERENCES tenants(id),
    invoice_id     TEXT NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    customer_id    TEXT NOT NULL DEFAULT '',
    channel        TEXT NOT NULL CHECK (channel IN ('email','whatsapp','sms')),
    trigger_kind   TEXT NOT NULL DEFAULT 'manual'
                   CHECK (trigger_kind IN ('manual','before_due','on_due','overdue')),
    recipient      TEXT NOT NULL,
    template       TEXT NOT NULL DEFAULT 'payment_request',
    amount_minor   INTEGER NOT NULL DEFAULT 0 CHECK (amount_minor >= 0),
    due_date       TIMESTAMPTZ,
    dedupe_key     TEXT NOT NULL,
    outbox_id      TEXT,
    status         TEXT NOT NULL DEFAULT 'queued'
                   CHECK (status IN ('queued','sent','failed','opened','paid','cancelled')),
    provider_state TEXT NOT NULL DEFAULT '',
    outcome        TEXT NOT NULL DEFAULT '',
    sent_at        TIMESTAMPTZ,
    resolved_at    TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, dedupe_key)
);

CREATE INDEX IF NOT EXISTS idx_payment_requests_invoice
    ON payment_requests (tenant_id, invoice_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_payment_requests_outbox
    ON payment_requests (outbox_id);
CREATE INDEX IF NOT EXISTS idx_payment_requests_status
    ON payment_requests (tenant_id, status, created_at);

-- +goose Down
DROP INDEX IF EXISTS idx_payment_requests_status;
DROP INDEX IF EXISTS idx_payment_requests_outbox;
DROP INDEX IF EXISTS idx_payment_requests_invoice;
DROP TABLE IF EXISTS payment_requests;
