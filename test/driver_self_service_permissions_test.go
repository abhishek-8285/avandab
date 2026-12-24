package test

import (
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDriverRoleHasSelfServicePermissions: 00255 grants driver:read-self and
// driver:write-self to the driver role. Without them the self-scoped routes
// (MQTT broker credentials, trip sharing, driver money) answer 403 for drivers.
func TestDriverRoleHasSelfServicePermissions(t *testing.T) {
	db := NewTestDB(t)

	count := func() int {
		var n int
		require.NoError(t, db.QueryRow(`
			SELECT count(*) FROM role_permissions rp
			JOIN permissions p ON p.id = rp.permission_id
			JOIN roles r ON r.id = rp.role_id
			WHERE r.name = 'driver' AND p.name IN ('driver:read-self', 'driver:write-self')`).
			Scan(&n))
		return n
	}

	require.Equal(t, 2, count(), "driver role must hold both self-service permissions")

	// New migrations must apply AND roll back: down to 254 removes the grant,
	// re-up restores it.
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.DownTo(db, "../db/migrations", 254))
	assert.Equal(t, 0, count(), "rollback removes the driver self-service grants")

	require.NoError(t, goose.Up(db, "../db/migrations"))
	assert.Equal(t, 2, count(), "re-applying 00255 restores the grants")
}
