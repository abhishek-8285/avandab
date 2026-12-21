package incabvoice_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/incabvoice"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_voice_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	migrationsDir := "../../db/migrations"
	if _, err := os.Stat(migrationsDir); os.IsNotExist(err) {
		for _, cand := range []string{"db/migrations", "../db/migrations", "../../db/migrations"} {
			if _, err := os.Stat(cand); err == nil {
				migrationsDir = cand
				break
			}
		}
	}
	goose.SetLogger(goose.NopLogger())
	require.NoError(t, goose.SetDialect("sqlite"))
	require.NoError(t, goose.Up(db, migrationsDir))
	_, err = db.Exec(`INSERT OR IGNORE INTO tenants (id, name, slug) VALUES
		('tenant-a', 'Tenant A', 'tenant-a'), ('tenant-b', 'Tenant B', 'tenant-b')`)
	require.NoError(t, err)
	return db
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := db.Exec(q, args...)
	require.NoError(t, err)
}

func seedVehicle(t *testing.T, db *sql.DB, id, tenant string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity,
		insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ($1,$2,$2,'truck',1000,'2030-01-01','2030-01-01','2030-01-01',$3)`, id, "REG-"+id, tenant)
}

func seedDriver(t *testing.T, db *sql.DB, id, tenant, lang string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO drivers (id, driver_id, first_name, last_name, phone, license_number,
		license_expiry, tenant_id, preferred_language)
		VALUES ($1,$1,'Test','Driver','+919000000000','LIC-1','2030-01-01',$2,$3)`, id, tenant, lang)
}

func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(q, args...).Scan(&n))
	return n
}

func TestLanguageFallback(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	seedVehicle(t, db, "veh-1", "tenant-a")
	seedDriver(t, db, "drv-hi", "tenant-a", "hi")
	seedDriver(t, db, "drv-mr", "tenant-a", "mr")

	svc := incabvoice.NewService(db, incabvoice.Options{
		TenantDefaultLanguage: func(string) string { return "en" },
	})
	for _, tpl := range []struct{ code, lang, body string }{
		{"CODE-A", "hi", "गाड़ी {{.speed}} पर है"},
		{"CODE-A", "en", "vehicle at {{.speed}}"},
		{"CODE-B", "en", "default tenant english"},
		{"CODE-B", "en-IN", "default en-IN"},
		{"CODE-C", "en-IN", "only en-IN"},
	} {
		_, err := svc.UpsertTemplate(ctx, incabvoice.TemplateInput{
			TenantID: "tenant-a", AlertCode: tpl.code, Language: tpl.lang, BodyTemplate: tpl.body,
		})
		require.NoError(t, err)
	}

	// Driver preference wins.
	item, _, err := svc.Enqueue(ctx, incabvoice.EnqueueInput{
		TenantID: "tenant-a", VehicleID: "veh-1", DriverID: "drv-hi", AlertCode: "CODE-A",
		Vars: map[string]string{"speed": "80"},
	})
	require.NoError(t, err)
	assert.Equal(t, "hi", item.Language)
	assert.Equal(t, "गाड़ी 80 पर है", item.RenderedText)

	// Unsupported driver language falls back to the tenant default.
	item, _, err = svc.Enqueue(ctx, incabvoice.EnqueueInput{
		TenantID: "tenant-a", VehicleID: "veh-1", DriverID: "drv-mr", AlertCode: "CODE-B",
	})
	require.NoError(t, err)
	assert.Equal(t, "en", item.Language)

	// No tenant default -> en-IN.
	noTenantDefault := incabvoice.NewService(db)
	item, _, err = noTenantDefault.Enqueue(ctx, incabvoice.EnqueueInput{
		TenantID: "tenant-a", VehicleID: "veh-1", DriverID: "drv-mr", AlertCode: "CODE-C",
	})
	require.NoError(t, err)
	assert.Equal(t, "en-IN", item.Language)
}

func TestDedupeWhilePending(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	seedVehicle(t, db, "veh-1", "tenant-a")
	svc := incabvoice.NewService(db)
	_, err := svc.UpsertTemplate(ctx, incabvoice.TemplateInput{TenantID: "tenant-a", AlertCode: "OVERSPEED", BodyTemplate: "slow down"})
	require.NoError(t, err)

	in := incabvoice.EnqueueInput{TenantID: "tenant-a", VehicleID: "veh-1", AlertCode: "OVERSPEED", DedupeKey: "over:veh-1"}
	first, created, err := svc.Enqueue(ctx, in)
	require.NoError(t, err)
	assert.True(t, created)
	second, created, err := svc.Enqueue(ctx, in)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM in_cab_voice_queue WHERE dedupe_key = 'over:veh-1'`))

	// Once the alert is no longer pending/playing the same key may queue again.
	playing, err := svc.FetchNext(ctx, "tenant-a", "veh-1")
	require.NoError(t, err)
	_, err = svc.Ack(ctx, "tenant-a", playing.ID, incabvoice.StatusAcked)
	require.NoError(t, err)
	third, created, err := svc.Enqueue(ctx, in)
	require.NoError(t, err)
	assert.True(t, created)
	assert.NotEqual(t, first.ID, third.ID)
}

func TestPriorityOrdering(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	seedVehicle(t, db, "veh-1", "tenant-a")
	svc := incabvoice.NewService(db)
	_, err := svc.UpsertTemplate(ctx, incabvoice.TemplateInput{TenantID: "tenant-a", AlertCode: "ALERT", BodyTemplate: "x"})
	require.NoError(t, err)

	for _, p := range []string{incabvoice.PriorityLow, incabvoice.PriorityCritical, incabvoice.PriorityNormal, incabvoice.PriorityHigh} {
		_, _, err := svc.Enqueue(ctx, incabvoice.EnqueueInput{
			TenantID: "tenant-a", VehicleID: "veh-1", AlertCode: "ALERT", Priority: p,
		})
		require.NoError(t, err)
	}
	got := []string{}
	for {
		item, err := svc.FetchNext(ctx, "tenant-a", "veh-1")
		if err == incabvoice.ErrNotFound {
			break
		}
		require.NoError(t, err)
		got = append(got, item.Priority)
	}
	assert.Equal(t, []string{incabvoice.PriorityCritical, incabvoice.PriorityHigh, incabvoice.PriorityNormal, incabvoice.PriorityLow}, got)
}

func TestExpiry(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	seedVehicle(t, db, "veh-1", "tenant-a")
	svc := incabvoice.NewService(db)
	_, err := svc.UpsertTemplate(ctx, incabvoice.TemplateInput{TenantID: "tenant-a", AlertCode: "ALERT", BodyTemplate: "x"})
	require.NoError(t, err)

	expired, _, err := svc.Enqueue(ctx, incabvoice.EnqueueInput{
		TenantID: "tenant-a", VehicleID: "veh-1", AlertCode: "ALERT",
		ExpiresAt: time.Now().Add(-time.Minute),
	})
	require.NoError(t, err)

	_, err = svc.FetchNext(ctx, "tenant-a", "veh-1")
	require.ErrorIs(t, err, incabvoice.ErrNotFound)
	got, err := svc.GetQueueItem(ctx, "tenant-a", expired.ID)
	require.NoError(t, err)
	assert.Equal(t, incabvoice.StatusExpired, got.Status)

	// A fresh alert is still delivered.
	_, _, err = svc.Enqueue(ctx, incabvoice.EnqueueInput{TenantID: "tenant-a", VehicleID: "veh-1", AlertCode: "ALERT"})
	require.NoError(t, err)
	item, err := svc.FetchNext(ctx, "tenant-a", "veh-1")
	require.NoError(t, err)
	assert.Equal(t, incabvoice.StatusPlaying, item.Status)
}

func TestTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	seedVehicle(t, db, "veh-1", "tenant-a")
	svc := incabvoice.NewService(db)
	_, err := svc.UpsertTemplate(ctx, incabvoice.TemplateInput{TenantID: "tenant-a", AlertCode: "ALERT", BodyTemplate: "x"})
	require.NoError(t, err)
	item, _, err := svc.Enqueue(ctx, incabvoice.EnqueueInput{TenantID: "tenant-a", VehicleID: "veh-1", AlertCode: "ALERT"})
	require.NoError(t, err)

	_, err = svc.FetchNext(ctx, "tenant-b", "veh-1")
	require.ErrorIs(t, err, incabvoice.ErrNotFound)
	_, err = svc.Ack(ctx, "tenant-b", item.ID, incabvoice.StatusAcked)
	require.ErrorIs(t, err, incabvoice.ErrNotFound)
	_, err = svc.GetQueueItem(ctx, "tenant-b", item.ID)
	require.ErrorIs(t, err, incabvoice.ErrNotFound)
	templates, err := svc.ListTemplates(ctx, "tenant-b", 10)
	require.NoError(t, err)
	assert.Empty(t, templates)
}
