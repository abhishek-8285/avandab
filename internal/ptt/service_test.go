package ptt_test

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

	"transport-app/internal/ptt"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_ptt_%s_%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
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
	_, err = db.Exec(`INSERT INTO vehicles (id, registration_number, vehicle_number, vehicle_type, capacity,
		insurance_expiry, fitness_expiry, permit_expiry, tenant_id)
		VALUES ('veh-1','REG-1','REG-1','truck',1000,'2030-01-01','2030-01-01','2030-01-01','tenant-a')`)
	require.NoError(t, err)
	return db
}

func count(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(q, args...).Scan(&n))
	return n
}

func TestIdempotency(t *testing.T) {
	db := openTestDB(t)
	svc := ptt.NewService(db)
	ctx := context.Background()
	in := ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DriverToDispatch,
		AudioURL: "https://audio.example/1.m4a", Transcript: "reached gate", IdempotencyKey: "client-1",
	}
	first, created, err := svc.Send(ctx, in)
	require.NoError(t, err)
	assert.True(t, created)
	second, created, err := svc.Send(ctx, in)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM ptt_messages WHERE idempotency_key = 'client-1'`))

	in.IdempotencyKey = "client-2"
	third, created, err := svc.Send(ctx, in)
	require.NoError(t, err)
	assert.True(t, created)
	assert.NotEqual(t, first.ID, third.ID)
}

func TestQueueOrdering(t *testing.T) {
	db := openTestDB(t)
	svc := ptt.NewService(db)
	ctx := context.Background()
	for _, p := range []string{ptt.PriorityLow, ptt.PriorityUrgent, ptt.PriorityHigh} {
		_, _, err := svc.Send(ctx, ptt.SendInput{
			TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
			AudioURL: "https://audio.example/out.m4a", Priority: p,
		})
		require.NoError(t, err)
	}
	got := []string{}
	for {
		m, err := svc.FetchNext(ctx, "tenant-a", "veh-1")
		if err == ptt.ErrNotFound {
			break
		}
		require.NoError(t, err)
		assert.Equal(t, ptt.StatusSent, m.Status)
		got = append(got, m.Priority)
	}
	assert.Equal(t, []string{ptt.PriorityUrgent, ptt.PriorityHigh, ptt.PriorityLow}, got)
}

func TestSafeDeliveryWindow(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	longTTL := func(string) time.Duration { return 48 * time.Hour }
	early := ptt.NewService(db, ptt.Options{Now: func() time.Time { return base }, TTL: longTTL})
	_, _, err := early.Send(ctx, ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a", EligibleAfter: base.Add(10 * time.Minute),
	})
	require.NoError(t, err)
	_, err = early.FetchNext(ctx, "tenant-a", "veh-1")
	require.ErrorIs(t, err, ptt.ErrNotFound, "not eligible before the window opens")

	later := ptt.NewService(db, ptt.Options{Now: func() time.Time { return base.Add(11 * time.Minute) }, TTL: longTTL})
	m, err := later.FetchNext(ctx, "tenant-a", "veh-1")
	require.NoError(t, err)
	assert.Equal(t, ptt.StatusSent, m.Status)
}

func TestExpiry(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	svc := ptt.NewService(db, ptt.Options{
		Now: func() time.Time { return now },
		TTL: func(string) time.Duration { return -time.Minute },
	})
	m, _, err := svc.Send(ctx, ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a",
	})
	require.NoError(t, err)
	_, err = svc.FetchNext(ctx, "tenant-a", "veh-1")
	require.ErrorIs(t, err, ptt.ErrNotFound)
	got, err := svc.Get(ctx, "tenant-a", m.ID)
	require.NoError(t, err)
	assert.Equal(t, ptt.StatusCancelled, got.Status)
}

func TestAckState(t *testing.T) {
	db := openTestDB(t)
	svc := ptt.NewService(db)
	ctx := context.Background()
	_, _, err := svc.Send(ctx, ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a",
	})
	require.NoError(t, err)
	m, err := svc.FetchNext(ctx, "tenant-a", "veh-1")
	require.NoError(t, err)

	delivered, err := svc.Ack(ctx, "tenant-a", m.ID, ptt.StatusDelivered)
	require.NoError(t, err)
	assert.Equal(t, ptt.StatusDelivered, delivered.Status)
	assert.NotEmpty(t, delivered.DeliveredAt)

	played, err := svc.Ack(ctx, "tenant-a", m.ID, ptt.StatusPlayed)
	require.NoError(t, err)
	assert.Equal(t, ptt.StatusPlayed, played.Status)
	assert.NotEmpty(t, played.PlayedAt)

	_, err = svc.Ack(ctx, "tenant-a", m.ID, ptt.StatusQueued)
	require.Error(t, err)
}

func TestRetry(t *testing.T) {
	db := openTestDB(t)
	svc := ptt.NewService(db)
	ctx := context.Background()
	_, _, err := svc.Send(ctx, ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a",
	})
	require.NoError(t, err)
	m, err := svc.FetchNext(ctx, "tenant-a", "veh-1")
	require.NoError(t, err)
	_, err = svc.Ack(ctx, "tenant-a", m.ID, ptt.StatusFailed)
	require.NoError(t, err)
	retried, err := svc.Retry(ctx, "tenant-a", m.ID)
	require.NoError(t, err)
	assert.Equal(t, ptt.StatusQueued, retried.Status)
	_, err = svc.Retry(ctx, "tenant-a", m.ID)
	require.Error(t, err, "a queued message is not retryable")
}

func TestTenantIsolation(t *testing.T) {
	db := openTestDB(t)
	svc := ptt.NewService(db)
	ctx := context.Background()
	m, _, err := svc.Send(ctx, ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a",
	})
	require.NoError(t, err)

	_, err = svc.Get(ctx, "tenant-b", m.ID)
	require.ErrorIs(t, err, ptt.ErrNotFound)
	_, err = svc.Ack(ctx, "tenant-b", m.ID, ptt.StatusDelivered)
	require.ErrorIs(t, err, ptt.ErrNotFound)
	_, err = svc.FetchNext(ctx, "tenant-b", "veh-1")
	require.ErrorIs(t, err, ptt.ErrNotFound)
	list, err := svc.List(ctx, "tenant-b", ptt.ListFilter{})
	require.NoError(t, err)
	assert.Empty(t, list)
}

// 00231: the retry cap lives on the row, not in the caller.
func TestRetryCapIsPersisted(t *testing.T) {
	db := openTestDB(t)
	svc := ptt.NewService(db, ptt.Options{MaxAttempts: 1})
	ctx := context.Background()
	_, _, err := svc.Send(ctx, ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a",
	})
	require.NoError(t, err)
	m, err := svc.FetchNext(ctx, "tenant-a", "veh-1")
	require.NoError(t, err)
	assert.Equal(t, 1, m.Attempts, "claiming counts an attempt")
	_, err = svc.Ack(ctx, "tenant-a", m.ID, ptt.StatusFailed)
	require.NoError(t, err)
	_, err = svc.Retry(ctx, "tenant-a", m.ID)
	require.ErrorIs(t, err, ptt.ErrRetriesExhausted)
}

// 00231: Ack/Retry honor the persisted deadline and close the row.
func TestExpiryUsesRowDeadline(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	svc := ptt.NewService(db, ptt.Options{Now: func() time.Time { return now }})
	m, _, err := svc.Send(ctx, ptt.SendInput{
		TenantID: "tenant-a", VehicleID: "veh-1", Direction: ptt.DispatchToDriver,
		AudioURL: "https://audio.example/out.m4a",
	})
	require.NoError(t, err)
	assert.NotEmpty(t, m.EligibleAfter)
	assert.NotEmpty(t, m.ExpiresAt)

	now = now.Add(16 * time.Minute) // past the NORMAL 15m TTL, stored on the row
	_, err = svc.Ack(ctx, "tenant-a", m.ID, ptt.StatusDelivered)
	require.ErrorIs(t, err, ptt.ErrExpired)
	got, err := svc.Get(ctx, "tenant-a", m.ID)
	require.NoError(t, err)
	assert.Equal(t, ptt.StatusCancelled, got.Status, "expiry closes the message as CANCELLED")
}
