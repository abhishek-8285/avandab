-- +goose Up
-- 00254 — driver-facing support tickets: scope contact_submissions rows to
-- the authenticated user + tenant. Legacy contact-form rows keep NULL
-- (company-global inbox) and are never returned to drivers.

ALTER TABLE contact_submissions ADD COLUMN user_id TEXT;
ALTER TABLE contact_submissions ADD COLUMN tenant_id TEXT;

CREATE INDEX IF NOT EXISTS idx_contact_submissions_user
    ON contact_submissions(tenant_id, user_id, created_at);

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_contact_submissions_tenant_fk_insert
BEFORE INSERT ON contact_submissions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for contact_submissions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS trg_contact_submissions_tenant_fk_update
BEFORE UPDATE OF tenant_id ON contact_submissions
FOR EACH ROW WHEN NEW.tenant_id IS NOT NULL AND NEW.tenant_id != ''
BEGIN
  SELECT CASE WHEN NOT EXISTS (SELECT 1 FROM tenants WHERE id = NEW.tenant_id)
  THEN RAISE(ABORT, 'FK violation: tenants(id) missing for contact_submissions.tenant_id') END;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS trg_contact_submissions_tenant_fk_update;
DROP TRIGGER IF EXISTS trg_contact_submissions_tenant_fk_insert;
DROP INDEX IF EXISTS idx_contact_submissions_user;
ALTER TABLE contact_submissions DROP COLUMN tenant_id;
ALTER TABLE contact_submissions DROP COLUMN user_id;
