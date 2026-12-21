package gear_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"transport-app/internal/gear"
)

func newGearTestDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("test_gear_%d", time.Now().UnixNano())
	db, err := sql.Open("sqlite", "file:"+name+"?mode=memory&cache=shared&_pragma=journal_mode(WAL)")
	require.NoError(t, err)
	_ = goose.SetDialect("sqlite")
	require.NoError(t, goose.Up(db, "../../db/migrations"))

	_, err = db.Exec(`INSERT INTO tenants (id, name, slug) VALUES
		('tenant-A', 'Gear Tenant A', 'tenant-A'),
		('tenant-B', 'Gear Tenant B', 'tenant-B')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO vehicles
		(id, tenant_id, registration_number, vehicle_number, vehicle_type, capacity,
		 insurance_expiry, fitness_expiry, permit_expiry)
		VALUES
		('veh-A', 'tenant-A', 'KA-01-GA-1001', 'GA-001', 'truck', 15, date('now','+1 year'), date('now','+1 year'), date('now','+1 year')),
		('veh-B', 'tenant-B', 'MH-02-GB-2002', 'GB-002', 'truck', 12, date('now','+1 year'), date('now','+1 year'), date('now','+1 year'))`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO drivers
		(id, tenant_id, driver_id, first_name, last_name, phone, license_number, license_expiry, status)
		VALUES
		('drv-A', 'tenant-A', 'DRV-GA1', 'Ravi', 'Kumar', '+919800000001', 'DL-GA-1', date('now','+2 year'), 'available'),
		('drv-B', 'tenant-B', 'DRV-GB1', 'Sita', 'Devi', '+919800000002', 'DL-GB-1', date('now','+2 year'), 'available')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, email, password_hash, name, role_id, tenant_id) VALUES
		('user-A', 'gear-a@example.com', 'x', 'Gear Admin A', 1, 'tenant-A'),
		('user-B', 'gear-b@example.com', 'x', 'Gear Admin B', 1, 'tenant-B')`)
	require.NoError(t, err)

	t.Cleanup(func() { _ = db.Close() })
	return db
}

func f64(v float64) *float64 { return &v }

func shiftAt(at time.Time, from, to int, rpm, speed float64) gear.ShiftEvent {
	return gear.ShiftEvent{
		FromGear: from, ToGear: to, RPM: f64(rpm), SpeedKMH: f64(speed), OccurredAt: at,
	}
}

func TestDrivetrain_ExpectedGear(t *testing.T) {
	model := gear.DefaultDrivetrain()
	profile := &gear.VehicleProfile{GearCount: 6}
	for g := 1; g <= 6; g++ {
		speed := 45.0
		rpm := model.RPMForGear(speed, g, 6)
		got, conf := model.ExpectedGear(speed, rpm, profile)
		assert.Equal(t, g, got, "gear %d should be recovered from its own rpm", g)
		assert.Greater(t, conf, 0.5, "exact ratio match must be confident")
	}

	got, _ := model.ExpectedGear(0, 800, profile)
	assert.Equal(t, 0, got, "stationary is neutral")
	got, _ = model.ExpectedGear(50, 0, profile)
	assert.Equal(t, 0, got, "missing rpm cannot predict a gear")

	// A profile that only uses 5 gears must never predict gear 6.
	p5 := &gear.VehicleProfile{GearCount: 6, TopGear: intPtr(5)}
	speed := 60.0
	rpm := model.RPMForGear(speed, 5, 6)
	got, _ = model.ExpectedGear(speed, rpm, p5)
	assert.LessOrEqual(t, got, 5)
}

func TestClassify_FlagClasses(t *testing.T) {
	model := gear.DefaultDrivetrain()
	classifier := gear.NewClassifier(model)
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	typesOf := func(cands []gear.FlagCandidate) map[gear.FlagType]gear.FlagCandidate {
		out := map[gear.FlagType]gear.FlagCandidate{}
		for _, c := range cands {
			_, dup := out[c.Type]
			assert.False(t, dup, "one stored flag per type per event: %s", c.Type)
			out[c.Type] = c
		}
		return out
	}

	t.Run("over_rev", func(t *testing.T) {
		got := typesOf(classifier.Classify(shiftAt(base, 3, 3, 3000, 40), nil, nil))
		require.Contains(t, got, gear.FlagOverRev)
		assert.Equal(t, gear.SeverityCritical, got[gear.FlagOverRev].Severity)
	})

	t.Run("lugging", func(t *testing.T) {
		got := typesOf(classifier.Classify(shiftAt(base, 4, 5, 600, 40), nil, nil))
		require.Contains(t, got, gear.FlagLugging)
	})

	t.Run("wrong_gear_for_speed", func(t *testing.T) {
		speed := 40.0
		rpm := model.RPMForGear(speed, 3, 6)
		got := typesOf(classifier.Classify(shiftAt(base, 2, 5, rpm, speed), nil, nil))
		require.Contains(t, got, gear.FlagWrongGear)
		assert.Equal(t, 3, *got[gear.FlagWrongGear].PredictedGear)
		assert.Equal(t, 5, *got[gear.FlagWrongGear].ActualGear)
	})

	t.Run("harsh_downshift", func(t *testing.T) {
		got := typesOf(classifier.Classify(shiftAt(base, 6, 2, 2600, 50), nil, nil))
		require.Contains(t, got, gear.FlagExcessiveDownshift)
	})

	t.Run("skip_shift maps to wrong_gear", func(t *testing.T) {
		got := typesOf(classifier.Classify(shiftAt(base, 2, 4, 1500, 20), nil, nil))
		require.Contains(t, got, gear.FlagWrongGear)
	})

	t.Run("neutral_coast maps to wrong_gear", func(t *testing.T) {
		got := typesOf(classifier.Classify(shiftAt(base, 5, 0, 900, 50), nil, nil))
		require.Contains(t, got, gear.FlagWrongGear)
	})

	t.Run("idle_in_gear", func(t *testing.T) {
		got := typesOf(classifier.Classify(shiftAt(base, 0, 1, 700, 0), nil, nil))
		require.Contains(t, got, gear.FlagIdleInGear)
	})

	t.Run("gear_hunting", func(t *testing.T) {
		recent := []gear.ShiftEvent{
			shiftAt(base, 3, 4, 1500, 25),
			shiftAt(base.Add(3*time.Second), 4, 3, 1600, 25),
			shiftAt(base.Add(6*time.Second), 3, 4, 1500, 25),
		}
		got := typesOf(classifier.Classify(shiftAt(base.Add(9*time.Second), 4, 3, 1600, 25), nil, recent))
		require.Contains(t, got, gear.FlagGearHunting)
	})
}

func TestIngest_IdempotentByProviderMsgID(t *testing.T) {
	db := newGearTestDB(t)
	repo := gear.NewSQLRepository(db)
	svc := gear.NewService(repo)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	in := []gear.ShiftInput{{
		VehicleID: "veh-A", DriverID: "drv-A", FromGear: 3, ToGear: 4,
		RPM: f64(2900), SpeedKMH: f64(40), ProviderMsgID: "msg-1", OccurredAt: at,
	}}

	first, err := svc.IngestShifts(ctx, "tenant-A", in)
	require.NoError(t, err)
	assert.Equal(t, 1, first.Inserted)
	assert.Equal(t, 0, first.Duplicates)
	require.Greater(t, first.Flags, 0)

	second, err := svc.IngestShifts(ctx, "tenant-A", in)
	require.NoError(t, err)
	assert.Equal(t, 0, second.Inserted)
	assert.Equal(t, 1, second.Duplicates)
	assert.Equal(t, 0, second.Flags, "a replay must not create duplicate flags")

	var events, flags int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM gear_shift_events`).Scan(&events))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM gear_inefficiency_flags`).Scan(&flags))
	assert.Equal(t, 1, events)
	assert.Equal(t, first.Flags, flags)
}

func TestRollup_Math(t *testing.T) {
	db := newGearTestDB(t)
	svc := gear.NewService(gear.NewSQLRepository(db))
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	inputs := []gear.ShiftInput{
		{VehicleID: "veh-A", DriverID: "drv-A", FromGear: 1, ToGear: 2, RPM: f64(1500), SpeedKMH: f64(20), ProviderMsgID: "r1", OccurredAt: base},
		{VehicleID: "veh-A", DriverID: "drv-A", FromGear: 2, ToGear: 3, RPM: f64(1700), SpeedKMH: f64(30), ProviderMsgID: "r2", OccurredAt: base.Add(time.Minute)},
		{VehicleID: "veh-A", DriverID: "drv-A", FromGear: 3, ToGear: 2, RPM: f64(2300), SpeedKMH: f64(40), ProviderMsgID: "r3", OccurredAt: base.Add(2 * time.Minute)},
		{VehicleID: "veh-A", DriverID: "drv-A", FromGear: 2, ToGear: 1, RPM: f64(2600), SpeedKMH: f64(10), ProviderMsgID: "r4", OccurredAt: base.Add(3 * time.Minute)},
	}
	_, err := svc.IngestShifts(ctx, "tenant-A", inputs)
	require.NoError(t, err)

	rows, err := gear.NewSQLRepository(db).ListDailyUsage(ctx, "tenant-A", "drv-A", "2026-12-20", "2026-12-20", 10, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	row := rows[0]
	assert.Equal(t, 4, row.ShiftCount)
	assert.Equal(t, 2, row.UpshiftCount)
	assert.Equal(t, 2, row.DownshiftCount)
	require.NotNil(t, row.OptimalBandPct)
	assert.InDelta(t, 50, *row.OptimalBandPct, 0.01, "2 of 4 samples inside 1000-1800 rpm")
	assert.Greater(t, row.OverRevSeconds, 0.0)
	assert.Greater(t, row.InefficiencyScore, 0.0)

	// Recompute is idempotent: same inputs, same row.
	require.NoError(t, svc.RecomputeDaily(ctx, "tenant-A", "drv-A", "2026-12-20"))
	rows, err = gear.NewSQLRepository(db).ListDailyUsage(ctx, "tenant-A", "drv-A", "2026-12-20", "2026-12-20", 10, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, row.ShiftCount, rows[0].ShiftCount)
	assert.InDelta(t, row.InefficiencyScore, rows[0].InefficiencyScore, 0.001)
}

func TestCoaching_LifecycleAndTenantGuard(t *testing.T) {
	db := newGearTestDB(t)
	repo := gear.NewSQLRepository(db)
	svc := gear.NewService(repo)
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	_, err := svc.IngestShifts(ctx, "tenant-A", []gear.ShiftInput{{
		VehicleID: "veh-A", DriverID: "drv-A", FromGear: 4, ToGear: 5,
		RPM: f64(600), SpeedKMH: f64(40), ProviderMsgID: "c1", OccurredAt: base,
	}})
	require.NoError(t, err)
	flags, total, err := svc.ListFlags(ctx, "tenant-A", gear.FlagFilter{})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.NotEmpty(t, flags)
	id := flags[0].ID

	// Coaching without a note is rejected.
	_, err = svc.CoachFlag(ctx, "tenant-A", id, gear.CoachingInput{Action: gear.ActionCoach, UserID: "user-A"})
	require.ErrorIs(t, err, gear.ErrInvalidInput)

	f, err := svc.CoachFlag(ctx, "tenant-A", id, gear.CoachingInput{Action: gear.ActionAcknowledge, UserID: "user-A"})
	require.NoError(t, err)
	assert.Equal(t, gear.StatusAcknowledged, f.Status)

	sevBefore := f.Severity
	f, err = svc.CoachFlag(ctx, "tenant-A", id, gear.CoachingInput{Action: gear.ActionEscalate, Notes: "repeat offender", UserID: "user-A"})
	require.NoError(t, err)
	assert.Equal(t, gear.StatusAcknowledged, f.Status)
	assert.Greater(t, f.Severity.Rank(), sevBefore.Rank(), "escalation bumps severity")
	assert.Contains(t, f.Notes, "[escalated]")

	f, err = svc.CoachFlag(ctx, "tenant-A", id, gear.CoachingInput{Action: gear.ActionCoach, Notes: "debrief done", UserID: "user-A"})
	require.NoError(t, err)
	assert.Equal(t, gear.StatusCoached, f.Status)
	assert.Equal(t, "user-A", f.CoachedBy)
	require.NotNil(t, f.CoachedAt)

	_, err = svc.CoachFlag(ctx, "tenant-A", id, gear.CoachingInput{Action: gear.ActionDismiss, UserID: "user-A"})
	require.ErrorIs(t, err, gear.ErrInvalidTransition, "coached is terminal")

	// Another tenant cannot see or coach the flag.
	_, err = svc.CoachFlag(ctx, "tenant-B", id, gear.CoachingInput{Action: gear.ActionAcknowledge, UserID: "user-B"})
	require.ErrorIs(t, err, gear.ErrNotFound)

	stored, err := repo.GetFlag(ctx, "tenant-A", id)
	require.NoError(t, err)
	assert.Equal(t, gear.StatusCoached, stored.Status)

	// A dismissed flag stops penalising the daily inefficiency score.
	_, err = svc.IngestShifts(ctx, "tenant-A", []gear.ShiftInput{{
		VehicleID: "veh-A", DriverID: "drv-A", FromGear: 3, ToGear: 3,
		RPM: f64(3000), SpeedKMH: f64(40), ProviderMsgID: "c2", OccurredAt: base.Add(time.Minute),
	}})
	require.NoError(t, err)
	open, _, err := svc.ListFlags(ctx, "tenant-A", gear.FlagFilter{Status: string(gear.StatusOpen)})
	require.NoError(t, err)
	require.NotEmpty(t, open)
	withOpen, err := repo.ListDailyUsage(ctx, "tenant-A", "drv-A", "2026-12-20", "2026-12-20", 1, 0)
	require.NoError(t, err)
	require.Len(t, withOpen, 1)

	_, err = svc.CoachFlag(ctx, "tenant-A", open[0].ID, gear.CoachingInput{Action: gear.ActionDismiss, UserID: "user-A"})
	require.NoError(t, err)
	afterDismiss, err := repo.ListDailyUsage(ctx, "tenant-A", "drv-A", "2026-12-20", "2026-12-20", 1, 0)
	require.NoError(t, err)
	require.Len(t, afterDismiss, 1)
	assert.Less(t, afterDismiss[0].InefficiencyScore, withOpen[0].InefficiencyScore)
}

func TestTenantIsolation(t *testing.T) {
	db := newGearTestDB(t)
	repo := gear.NewSQLRepository(db)
	svc := gear.NewService(repo)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	_, err := svc.UpsertVehicleProfile(ctx, "tenant-A", "veh-A", gear.ProfileInput{GearCount: 6})
	require.NoError(t, err)
	_, err = svc.IngestShifts(ctx, "tenant-A", []gear.ShiftInput{{
		VehicleID: "veh-A", DriverID: "drv-A", FromGear: 2, ToGear: 3,
		RPM: f64(3000), SpeedKMH: f64(40), ProviderMsgID: "iso-1", OccurredAt: at,
	}})
	require.NoError(t, err)

	// Reads from the other tenant see nothing.
	flags, total, err := svc.ListFlags(ctx, "tenant-B", gear.FlagFilter{})
	require.NoError(t, err)
	assert.Equal(t, 0, total)
	assert.Empty(t, flags)
	summaries, err := svc.DriverSummaries(ctx, "tenant-B", "", "", 10)
	require.NoError(t, err)
	assert.Empty(t, summaries)

	// Cross-tenant detail is indistinguishable from missing.
	_, err = svc.GetVehicleProfile(ctx, "tenant-B", "veh-A")
	require.ErrorIs(t, err, gear.ErrNotFound)
	_, err = svc.UpsertVehicleProfile(ctx, "tenant-B", "veh-A", gear.ProfileInput{GearCount: 6})
	require.ErrorIs(t, err, gear.ErrNotFound)
	_, err = svc.DailyUsage(ctx, "tenant-B", "drv-A", "", "", 10, 0)
	require.ErrorIs(t, err, gear.ErrNotFound)
	_, err = svc.IngestShifts(ctx, "tenant-B", []gear.ShiftInput{{
		VehicleID: "veh-A", FromGear: 1, ToGear: 2, ProviderMsgID: "iso-2", OccurredAt: at,
	}})
	require.ErrorIs(t, err, gear.ErrNotFound)

	// Gear-seconds JSON is scoped to the owning tenant.
	secs, err := svc.GearSeconds(ctx, "tenant-A", "drv-A", "2026-12-20")
	require.NoError(t, err)
	assert.NotEmpty(t, secs)
}

func TestProfile_Validation(t *testing.T) {
	db := newGearTestDB(t)
	svc := gear.NewService(gear.NewSQLRepository(db))
	ctx := context.Background()

	p, err := svc.UpsertVehicleProfile(ctx, "tenant-A", "veh-A", gear.ProfileInput{})
	require.NoError(t, err)
	assert.Equal(t, 6, p.GearCount, "gear count defaults to 6")

	_, err = svc.UpsertVehicleProfile(ctx, "tenant-A", "veh-A", gear.ProfileInput{GearCount: 30})
	require.ErrorIs(t, err, gear.ErrInvalidInput)
	_, err = svc.UpsertVehicleProfile(ctx, "tenant-A", "veh-A", gear.ProfileInput{GearCount: 6, TopGear: intPtr(9)})
	require.ErrorIs(t, err, gear.ErrInvalidInput)
	_, err = svc.UpsertVehicleProfile(ctx, "tenant-A", "veh-A", gear.ProfileInput{
		GearCount: 6, OptimalRPMMin: f64(1800), OptimalRPMMax: f64(1200),
	})
	require.ErrorIs(t, err, gear.ErrInvalidInput)
	_, err = svc.UpsertVehicleProfile(ctx, "tenant-A", "veh-A", gear.ProfileInput{
		GearCount: 6, OptimalRPMMax: f64(2000), OverRevRPM: f64(1900),
	})
	require.ErrorIs(t, err, gear.ErrInvalidInput)
}

func intPtr(v int) *int { return &v }

// A driver-day with more than one page of flags must count every flag: the
// old 500-row cap silently understated gear-hunting totals.
func TestRecomputeDailyCountsFlagsBeyond500(t *testing.T) {
	db := newGearTestDB(t)
	repo := gear.NewSQLRepository(db)
	svc := gear.NewService(repo)
	ctx := context.Background()

	stmt, err := db.Prepare(`INSERT INTO gear_inefficiency_flags
		(id, tenant_id, vehicle_id, driver_id, flag_type, detected_at)
		VALUES (?, 'tenant-A', 'veh-A', 'drv-A', 'gear_hunting', '2026-12-20 12:00:00')`)
	require.NoError(t, err)
	defer func() { _ = stmt.Close() }()
	for i := 0; i < 501; i++ {
		_, err := stmt.Exec(fmt.Sprintf("gif-%d", i))
		require.NoError(t, err)
	}

	require.NoError(t, svc.RecomputeDaily(ctx, "tenant-A", "drv-A", "2026-12-20"))
	rows, err := repo.ListDailyUsage(ctx, "tenant-A", "drv-A", "2026-12-20", "2026-12-20", 10, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 501, rows[0].GearHuntingCount)
}
