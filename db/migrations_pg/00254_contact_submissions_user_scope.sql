-- PG port of 00254_contact_submissions_user_scope.sql
-- +goose Up
ALTER TABLE contact_submissions ADD COLUMN user_id TEXT;
ALTER TABLE contact_submissions ADD COLUMN tenant_id TEXT;

CREATE INDEX IF NOT EXISTS idx_contact_submissions_user
    ON contact_submissions(tenant_id, user_id, created_at);

-- +goose Down
DROP INDEX IF EXISTS idx_contact_submissions_user;
ALTER TABLE contact_submissions DROP COLUMN tenant_id;
ALTER TABLE contact_submissions DROP COLUMN user_id;
