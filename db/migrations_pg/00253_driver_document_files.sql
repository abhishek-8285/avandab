-- PG port of 00253_driver_document_files.sql
-- Driver (role 5) uploads own documents; files:read intentionally not granted.
-- +goose Up
INSERT INTO role_permissions (role_id, permission_id)
SELECT 5, id FROM permissions WHERE name = 'files:create'
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM role_permissions WHERE role_id = 5 AND permission_id IN (
    SELECT id FROM permissions WHERE name = 'files:create');
