package tyre_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	alertpipeline "transport-app/internal/alerts/pipeline"
	alertsqlite "transport-app/internal/alerts/repository/sqlite"
	"transport-app/internal/tyre"
)

type recordingSink struct {
	alerts []tyre.TPMSAlert
}

func (s *recordingSink) raise(_ context.Context, a tyre.TPMSAlert) error {
	s.alerts = append(s.alerts, a)
	return nil
}

type fixedClock struct{ at time.Time }

func (c fixedClock) Now() time.Time { return c.at }

func TestTPMS_DecodeFailsClosed(t *testing.T) {
	p := tyre.TPMSProvider{}
	ok := `{"sensor_id":"S-1","tyre_id":"tyre-1","vehicle_id":"veh-1","axle_position":"fl",
		"pressure_kpa":690,"temp_c":42.5,"battery_pct":87,"observed_at":"2026-12-21T10:00:00Z"}`
	frame, err := p.Decode([]byte(ok))
	require.NoError(t, err)
	assert.Equal(t, "S-1", frame.SensorID)
	assert.Equal(t, "FL", frame.AxlePosition)
	assert.Equal(t, 690.0, frame.PressureKPA)
	assert.True(t, frame.ObservedAt.Equal(time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)))

	bad := []string{
		`{"sensor_id":"S-1","pressure_kpa":690,"temp_c":40,"observed_at":"2026-12-21T10:00:00Z","bogus":1}`,
		`{"pressure_kpa":690,"temp_c":40,"observed_at":"2026-12-21T10:00:00Z"}`,
		`{"sensor_id":"S-1","temp_c":40,"observed_at":"2026-12-21T10:00:00Z"}`,
		`{"sensor_id":"S-1","pressure_kpa":690,"observed_at":"2026-12-21T10:00:00Z"}`,
		`{"sensor_id":"S-1","pressure_kpa":690,"temp_c":40}`,
		`{"sensor_id":"S-1","pressure_kpa":5000,"temp_c":40,"observed_at":"2026-12-21T10:00:00Z"}`,
		`{"sensor_id":"S-1","pressure_kpa":690,"temp_c":500,"observed_at":"2026-12-21T10:00:00Z"}`,
		`{"sensor_id":"S-1","pressure_kpa":690,"temp_c":40,"battery_pct":101,"observed_at":"2026-12-21T10:00:00Z"}`,
		`{"sensor_id":"S-1","pressure_kpa":690,"temp_c":40,"observed_at":"not-a-time"}`,
		`not json`,
	}
	for _, raw := range bad {
		_, err := p.Decode([]byte(raw))
		require.ErrorIs(t, err, tyre.ErrTPMSInvalidFrame, raw)
	}
}

func TestTPMS_IngestIdempotentAndTenantIsolated(t *testing.T) {
	db := newTestTyreDB(t)
	repo := tyre.NewSQLRepository(db)
	sink := &recordingSink{}
	svc := tyre.NewTPMSService(repo).WithAlerter(sink.raise)
	ctx := context.Background()

	t1, err := tyre.NewService(repo).CreateTyre(ctx, "tenant-a", tyre.CreateTyreInput{
		SerialNumber: "TPMS-T1", Brand: "MRF", Size: "295/80R22.5",
	})
	require.NoError(t, err)
	_, err = tyre.NewService(repo).MountTyre(ctx, "tenant-a", t1.ID, tyre.MountTyreInput{
		VehicleID: "veh-1", AxlePosition: "FL", MountOdometerKM: 1000,
	})
	require.NoError(t, err)

	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	frame := tyre.TPMSFrame{
		SensorID: "S-1", VehicleID: "veh-1", AxlePosition: "FL",
		PressureKPA: 700, TempC: 35, ObservedAt: at,
	}
	res, err := svc.Ingest(ctx, "tenant-a", frame)
	require.NoError(t, err)
	assert.True(t, res.Inserted)
	assert.Equal(t, t1.ID, res.Reading.TyreID, "vehicle+axle resolves the mounted tyre")
	assert.Empty(t, res.Alerts)
	assert.Empty(t, sink.alerts)

	// Exact replay: no second row, no second alert evaluation.
	res, err = svc.Ingest(ctx, "tenant-a", frame)
	require.NoError(t, err)
	assert.False(t, res.Inserted)
	assert.Empty(t, res.Alerts)

	latestA, err := svc.Latest(ctx, "tenant-a", "")
	require.NoError(t, err)
	require.Len(t, latestA, 1)
	assert.Equal(t, "tenant-a", latestA[0].TenantID)

	// The same sensor id and timestamp is a different sensor in another tenant.
	resB, err := svc.Ingest(ctx, "tenant-b", tyre.TPMSFrame{
		SensorID: "S-1", PressureKPA: 700, TempC: 35, ObservedAt: at,
	})
	require.NoError(t, err)
	assert.True(t, resB.Inserted)
	latestB, err := svc.Latest(ctx, "tenant-b", "")
	require.NoError(t, err)
	require.Len(t, latestB, 1)
	assert.Equal(t, "tenant-b", latestB[0].TenantID)
	latestA, _ = svc.Latest(ctx, "tenant-a", "")
	assert.Len(t, latestA, 1, "tenant-b frame must not leak into tenant-a")

	// A foreign tyre id is a 404-equivalent miss, never a cross-tenant read.
	_, err = svc.TyreLatest(ctx, "tenant-b", t1.ID)
	assert.ErrorIs(t, err, tyre.ErrTyreNotFound)
}

func TestTPMS_RulesLowPressureLeakTempOfflineAndMissing(t *testing.T) {
	db := newTestTyreDB(t)
	repo := tyre.NewSQLRepository(db)
	sink := &recordingSink{}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	svc := tyre.NewTPMSService(repo).WithAlerter(sink.raise).SetClock(func() time.Time { return now })
	ctx := context.Background()

	t1, err := tyre.NewService(repo).CreateTyre(ctx, "tenant-a", tyre.CreateTyreInput{
		SerialNumber: "TPMS-R1", Brand: "MRF", Size: "295/80R22.5",
	})
	require.NoError(t, err)
	_, err = tyre.NewService(repo).MountTyre(ctx, "tenant-a", t1.ID, tyre.MountTyreInput{
		VehicleID: "veh-1", AxlePosition: "FL", MountOdometerKM: 1000,
	})
	require.NoError(t, err)

	minKPA := 550.0
	_, err = svc.SetPressureSpec(ctx, "tenant-a", t1.ID, tyre.PressureSpecInput{
		SensorID: "S-1", RecommendedKPA: 690, MinKPA: &minKPA, MaxTempC: 80, OfflineAfterSeconds: 3600,
	})
	require.NoError(t, err)

	base := now.Add(-time.Hour)
	ingest := func(at time.Time, pressure, temp float64) []tyre.TPMSAlert {
		res, err := svc.Ingest(ctx, "tenant-a", tyre.TPMSFrame{
			SensorID: "S-1", TyreID: t1.ID, PressureKPA: pressure, TempC: temp, ObservedAt: at,
		})
		require.NoError(t, err)
		require.True(t, res.Inserted)
		return res.Alerts
	}

	assert.Empty(t, ingest(base, 700, 40), "healthy reading raises nothing")
	assert.Contains(t, alertTypes(ingest(base.Add(time.Minute), 500, 40)), tyre.TPMSAlertLowPressure)
	// 500 -> 380 is a 120 kPa drop in 4 minutes: rapid leak too.
	leakAlerts := alertTypes(ingest(base.Add(5*time.Minute), 380, 40))
	assert.Contains(t, leakAlerts, tyre.TPMSAlertLowPressure)
	assert.Contains(t, leakAlerts, tyre.TPMSAlertRapidLeak)
	assert.Contains(t, alertTypes(ingest(base.Add(10*time.Minute), 700, 85)), tyre.TPMSAlertHighTemp)

	// Stale latest reading -> offline after the spec window.
	offline, err := svc.CheckOffline(ctx, "tenant-a", now.Add(2*time.Hour))
	require.NoError(t, err)
	assert.Contains(t, alertTypes(offline), tyre.TPMSAlertOffline)
	assert.NotContains(t, alertTypes(offline), tyre.TPMSAlertMissing)

	// A bound sensor that never reported -> missing.
	t2, err := tyre.NewService(repo).CreateTyre(ctx, "tenant-a", tyre.CreateTyreInput{
		SerialNumber: "TPMS-R2", Brand: "MRF", Size: "295/80R22.5",
	})
	require.NoError(t, err)
	_, err = svc.SetPressureSpec(ctx, "tenant-a", t2.ID, tyre.PressureSpecInput{SensorID: "S-missing"})
	require.NoError(t, err)
	missing, err := svc.CheckOffline(ctx, "tenant-a", now)
	require.NoError(t, err)
	assert.Contains(t, alertTypes(missing), tyre.TPMSAlertMissing)
}

func TestTPMS_AlertDedupeThroughExistingPipeline(t *testing.T) {
	db := newTestTyreDB(t)
	repo := tyre.NewSQLRepository(db)
	alertRepo := alertsqlite.NewAlertRepository(db)
	engine := alertpipeline.NewEngine(alertRepo, nil, nil)
	fixed := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	engine.SetClock(fixedClock{fixed})

	svc := tyre.NewTPMSService(repo).WithAlerter(func(ctx context.Context, a tyre.TPMSAlert) error {
		return engine.Ingest(ctx, alertpipeline.IngestEvent{
			Source: "telemetry", AlertType: a.AlertType, Severity: a.Severity,
			Title: a.Title, Message: a.Message, EntityType: a.EntityType,
			EntityID: a.EntityID, TenantID: a.TenantID, Metadata: a.Metadata,
		})
	})
	ctx := context.Background()

	t1, err := tyre.NewService(repo).CreateTyre(ctx, "tenant-a", tyre.CreateTyreInput{
		SerialNumber: "TPMS-D1", Brand: "MRF", Size: "295/80R22.5",
	})
	require.NoError(t, err)
	at := fixed.Add(-time.Hour)
	for i := 0; i < 2; i++ {
		_, err := svc.Ingest(ctx, "tenant-a", tyre.TPMSFrame{
			SensorID: "S-d1", TyreID: t1.ID, PressureKPA: 400, TempC: 40,
			ObservedAt: at.Add(time.Duration(i) * time.Minute),
		})
		require.NoError(t, err)
	}

	var count, occurrences int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(occurrences),0) FROM alerts
		WHERE tenant_id = 'tenant-a' AND alert_type = 'tpms_low_pressure'`).Scan(&count, &occurrences))
	assert.Equal(t, 1, count, "cooldown dedupes the second low-pressure reading")
	assert.Equal(t, 2, occurrences)
}

func alertTypes(alerts []tyre.TPMSAlert) []string {
	out := make([]string, 0, len(alerts))
	for _, a := range alerts {
		out = append(out, a.AlertType)
	}
	return out
}
