-- +goose Up
-- 00092 seeded driver:read-self / driver:write-self but granted them only to
-- the admin role. The driver role (id 5, created in 00027) needs them for the
-- self-scoped routes: MQTT credentials, trip sharing, driver money.
INSERT OR IGNORE INTO role_permissions (role_id, permission_id)
SELECT 5, id FROM permissions WHERE name IN ('driver:read-self', 'driver:write-self');

-- +goose Down
DELETE FROM role_permissions WHERE role_id = 5 AND permission_id IN (
  SELECT id FROM permissions WHERE name IN ('driver:read-self', 'driver:write-self')
);
