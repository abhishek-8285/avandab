-- +goose Up
-- Driver (role 5) uploads own KYC/vehicle documents from the mobile vault.
-- files:read is deliberately NOT granted: the Files List endpoint has no
-- per-owner scoping, so read access would expose other entities' files.
INSERT OR IGNORE INTO role_permissions (role_id, permission_id)
SELECT 5, id FROM permissions WHERE name = 'files:create';

-- +goose Down
DELETE FROM role_permissions WHERE role_id = 5 AND permission_id IN (
    SELECT id FROM permissions WHERE name = 'files:create');
