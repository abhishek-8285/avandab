package sql

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "modernc.org/sqlite"
	"transport-app/internal/geofence/domain"
)

func newSuggestionTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_sug_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, "../../../../../db/migrations"))
	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('1', 'Default', 'default'), ('2', 'Tenant 2', 'tenant-2')`)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedSuggestionVehicle(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO vehicles
		(id, registration_number, vehicle_number, vehicle_type, capacity, fuel_type,
		 insurance_expiry, fitness_expiry, permit_expiry, status)
		VALUES (?, ?, ?, 'truck', 2000, 'diesel', '2027-01-01', '2027-01-01', '2027-01-01', 'available')`,
		id, id, id)
	require.NoError(t, err)
}

func seedFix(t *testing.T, db *sql.DB, tenant, vehicle, at string, speed float64, lat, lng float64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO telemetry_positions
		(id, tenant_id, imei, device_time, latitude, longitude, speed, vehicle_id)
		VALUES (?, ?, 'imei-1', ?, ?, ?, ?, ?)`,
		fmt.Sprintf("%s-%s-%s-%f", tenant, vehicle, at, speed), tenant, at, lat, lng, speed, vehicle)
	require.NoError(t, err)
}

func TestSuggestionRepository_ListStopRunsFoldsDwell(t *testing.T) {
	db := newSuggestionTestDB(t)
	seedSuggestionVehicle(t, db, "v1")
	seedSuggestionVehicle(t, db, "v2")

	// v1: 15m stop, then a separate 10m stop after a long gap.
	seedFix(t, db, "1", "v1", "2026-12-20 09:00:00", 40, 12.97, 77.59)
	seedFix(t, db, "1", "v1", "2026-12-20 09:05:00", 0, 12.9701, 77.5901)
	seedFix(t, db, "1", "v1", "2026-12-20 09:10:00", 0, 12.9702, 77.5902)
	seedFix(t, db, "1", "v1", "2026-12-20 09:15:00", 0, 12.9701, 77.5901)
	seedFix(t, db, "1", "v1", "2026-12-20 09:20:00", 30, 12.98, 77.60)
	seedFix(t, db, "1", "v1", "2026-12-20 11:00:00", 0, 13.10, 77.70)
	seedFix(t, db, "1", "v1", "2026-12-20 11:05:00", 0, 13.1001, 77.7001)
	seedFix(t, db, "1", "v1", "2026-12-20 11:10:00", 0, 13.1002, 77.7002)
	// v2: one 20m stop.
	seedFix(t, db, "1", "v2", "2026-12-20 12:00:00", 0, 14.50, 78.10)
	seedFix(t, db, "1", "v2", "2026-12-20 12:20:00", 0, 14.5001, 78.1001)
	// Other tenant: must never leak.
	seedFix(t, db, "2", "v2", "2026-12-20 12:00:00", 0, 19.00, 72.00)

	repo := NewSuggestionRepository(db)
	from := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	runs, err := repo.ListStopRuns(context.Background(), domain.StopQuery{
		TenantID: "1", From: from, To: from.Add(24 * time.Hour),
		MaxSpeedKMH: 5, MaxGap: 30 * time.Minute,
	})
	require.NoError(t, err)
	require.Len(t, runs, 3)

	byVehicle := map[string][]domain.StopRun{}
	for _, r := range runs {
		byVehicle[r.VehicleID] = append(byVehicle[r.VehicleID], r)
	}
	require.Len(t, byVehicle["v1"], 2)
	assert.Equal(t, 15*time.Minute, byVehicle["v1"][0].Dwell())
	assert.Equal(t, 10*time.Minute, byVehicle["v1"][1].Dwell())
	assert.Equal(t, 20*time.Minute, byVehicle["v2"][0].Dwell())
	assert.InDelta(t, 12.9701, byVehicle["v1"][0].Lat, 1e-4)

	// Vehicle filter narrows the scan.
	runs, err = repo.ListStopRuns(context.Background(), domain.StopQuery{
		TenantID: "1", VehicleID: "v2", From: from, To: from.Add(24 * time.Hour),
	})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "v2", runs[0].VehicleID)
}

func TestSuggestionRepository_ReviewLifecycleIsTenantScoped(t *testing.T) {
	db := newSuggestionTestDB(t)
	repo := NewSuggestionRepository(db)
	ctx := context.Background()
	first := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	last := first.Add(time.Hour)

	s := domain.GeofenceSuggestion{
		ID: "sug-1", TenantID: "1", Name: "Auto zone", Kind: domain.KindDepot,
		Shape: domain.ShapeCircle, CenterLat: 12.97, CenterLng: 77.59, RadiusM: 120,
		StopCount: 3, DwellSeconds: 1800, VehicleCount: 2, SampleVehicleIDs: "v1,v2",
		FirstSeen: &first, LastSeen: &last, Status: domain.SuggestionPending,
	}
	require.NoError(t, repo.InsertSuggestion(ctx, s))

	pending, err := repo.ListSuggestions(ctx, "1", domain.SuggestionPending)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, "Auto zone", pending[0].Name)
	require.NotNil(t, pending[0].FirstSeen)
	assert.True(t, first.Equal(*pending[0].FirstSeen))

	otherTenant, err := repo.ListSuggestions(ctx, "2", "")
	require.NoError(t, err)
	assert.Empty(t, otherTenant)

	found, err := repo.FindSuggestion(ctx, "1", "sug-1")
	require.NoError(t, err)
	assert.Equal(t, 3, found.StopCount)
	_, err = repo.FindSuggestion(ctx, "2", "sug-1")
	assert.Error(t, err, "cross-tenant find must fail")

	reviewer := "admin-1"
	zoneID := "zone-1"
	ok, err := repo.MarkSuggestion(ctx, "1", "sug-1", domain.SuggestionApproved, &zoneID, &reviewer, time.Now().UTC())
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = repo.MarkSuggestion(ctx, "1", "sug-1", domain.SuggestionRejected, nil, &reviewer, time.Now().UTC())
	require.NoError(t, err)
	assert.False(t, ok, "second review must lose the pending race")

	approved, err := repo.ListSuggestions(ctx, "1", domain.SuggestionApproved)
	require.NoError(t, err)
	require.Len(t, approved, 1)
	require.NotNil(t, approved[0].GeofenceID)
	assert.Equal(t, "zone-1", *approved[0].GeofenceID)
}

func TestSuggestionRepository_TenantTriggerRejectsUnknownTenant(t *testing.T) {
	db := newSuggestionTestDB(t)
	repo := NewSuggestionRepository(db)
	err := repo.InsertSuggestion(context.Background(), domain.GeofenceSuggestion{
		ID: "sug-x", TenantID: "no-such-tenant", Name: "x", Kind: domain.KindDepot,
		Shape: domain.ShapeCircle, CenterLat: 1, CenterLng: 1, RadiusM: 10,
		Status: domain.SuggestionPending,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FK violation")
}
