-- +goose Up
-- 00249: automated payment-request messaging. One row per outbound request
-- (invoice + channel + day). The row is the idempotency ledger; the actual
-- send stays in comm_outbox (outbox_id) so provider retry/backoff is not
-- duplicated here. status/outcome resolve when the invoice is paid.
CREATE TABLE IF NOT EXISTS payment_requests (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL,
    invoice_id     TEXT NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    customer_id    TEXT NOT NULL DEFAULT '',
    channel        TEXT NOT NULL CHECK (channel IN ('email','whatsapp','sms')),
    trigger_kind   TEXT NOT NULL DEFAULT 'manual'
                   CHECK (trigger_kind IN ('manual','before_due','on_due','overdue')),
    recipient      TEXT NOT NULL,
    template       TEXT NOT NULL DEFAULT 'payment_request',
    amount_minor   INTEGER NOT NULL DEFAULT 0 CHECK (amount_minor >= 0),
    due_date       DATETIME,
    dedupe_key     TEXT NOT NULL,
    outbox_id      TEXT,
    status         TEXT NOT NULL DEFAULT 'queued'
                   CHECK (status IN ('queued','sent','failed','opened','paid','cancelled')),
    provider_state TEXT NOT NULL DEFAULT '',
    outcome        TEXT NOT NULL DEFAULT '',
    sent_at        DATETIME,
    resolved_at    DATETIME,
    created_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    updated_at     DATETIME NOT NULL DEFAULT (datetime('now')),
    UNIQUE (tenant_id, dedupe_key)
);

CREATE INDEX IF NOT EXISTS idx_payment_requests_invoice
    ON payment_requests (tenant_id, invoice_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_payment_requests_outbox
    ON payment_requests (outbox_id);
CREATE INDEX IF NOT EXISTS idx_payment_requests_status
    ON payment_requests (tenant_id, status, created_at);

-- Tenant FK enforcement per the 00103 convention.
-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payment_requests_tenant_fk_insert
BEFORE INSERT ON payment_requests
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payment_requests.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_payment_requests_tenant_fk_update
BEFORE UPDATE OF tenant_id ON payment_requests
WHEN NEW.tenant_id IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'payment_requests.tenant_id must reference tenants(id)')
    WHERE NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_payment_requests_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_payment_requests_tenant_fk_insert;
DROP INDEX IF EXISTS idx_payment_requests_status;
DROP INDEX IF EXISTS idx_payment_requests_outbox;
DROP INDEX IF EXISTS idx_payment_requests_invoice;
DROP TABLE IF EXISTS payment_requests;
