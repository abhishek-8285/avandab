package db

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestMigration00249VehicleTruckProfiles(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig_00249.db")
	database, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=foreign_keys(1)")
	require.NoError(t, err)
	defer database.Close()

	ctx := context.Background()
	migFS, err := fs.Sub(Migrations, "migrations")
	require.NoError(t, err)
	provider, err := goose.NewProvider(goose.DialectSQLite3, database, migFS)
	require.NoError(t, err)

	_, err = provider.UpTo(ctx, 249)
	require.NoError(t, err)
	assertForeignKeyCheckClean(t, database, "after 00249 up")

	var n int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='vehicle_truck_profiles'`).Scan(&n))
	require.Equal(t, 1, n, "vehicle_truck_profiles must exist")

	// Earlier rebuild migrations leave foreign_keys off on this connection;
	// re-enable it before proving the child FK (same pattern as 00236).
	_, err = database.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	require.NoError(t, err)

	// The profile is a child of vehicles: an unknown vehicle id is rejected.
	_, err = database.ExecContext(ctx,
		`INSERT INTO vehicle_truck_profiles (vehicle_id, tenant_id) VALUES ('no-such-vehicle', '1')`)
	require.Error(t, err, "vehicle FK must reject unknown vehicle")

	// A real vehicle gets a profile, read back with its defaults.
	_, err = database.ExecContext(ctx,
		`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity, insurance_expiry, fitness_expiry, permit_expiry)
		 VALUES ('v-249', 'REG-249', 'MH-249', 'truck', 100, '2030-01-01', '2030-01-01', '2030-01-01')`)
	require.NoError(t, err)
	_, err = database.ExecContext(ctx,
		`INSERT INTO vehicle_truck_profiles (vehicle_id, tenant_id, vehicle_class, axle_count, height_m, weight_kg, hazmat_allowed)
		 VALUES ('v-249', '1', 'truck_3axle', 3, 4.1, 25000, 1)`)
	require.NoError(t, err)
	var class string
	var axles int
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT vehicle_class, axle_count FROM vehicle_truck_profiles WHERE vehicle_id='v-249'`).Scan(&class, &axles))
	require.Equal(t, "truck_3axle", class)
	require.Equal(t, 3, axles)

	// Down rollback removes the satellite table.
	_, err = provider.DownTo(ctx, 248)
	require.NoError(t, err)
	require.NoError(t, database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='vehicle_truck_profiles'`).Scan(&n))
	require.Equal(t, 0, n, "down must drop the table")
	assertForeignKeyCheckClean(t, database, "after 00249 down")
}
