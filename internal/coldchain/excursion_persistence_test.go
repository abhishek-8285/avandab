package coldchain_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/coldchain"
)

// failingExcursionRepo embeds the interface so only the methods this service
// path touches need overriding. Any unexpected call panics, which keeps the
// test honest about the service's real dependencies.
type failingExcursionRepo struct {
	coldchain.Repository
	profile         *coldchain.ReeferProfile
	active          *coldchain.TemperatureExcursion
	createErr       error
	updateErr       error
	telemetryStored bool
	created         []*coldchain.TemperatureExcursion
	updated         []*coldchain.TemperatureExcursion
}

func (r *failingExcursionRepo) GetProfile(context.Context, string, string) (*coldchain.ReeferProfile, error) {
	return r.profile, nil
}

func (r *failingExcursionRepo) GetActiveExcursion(_ context.Context, _ string, _ string, _ int, excursionType string) (*coldchain.TemperatureExcursion, error) {
	if r.active != nil && r.active.ExcursionType == excursionType {
		return r.active, nil
	}
	return nil, nil
}

func (r *failingExcursionRepo) CreateExcursion(_ context.Context, e *coldchain.TemperatureExcursion) error {
	if r.createErr != nil {
		return r.createErr
	}
	r.created = append(r.created, e)
	return nil
}

func (r *failingExcursionRepo) UpdateExcursion(_ context.Context, e *coldchain.TemperatureExcursion) error {
	if r.updateErr != nil {
		return r.updateErr
	}
	r.updated = append(r.updated, e)
	return nil
}

func (r *failingExcursionRepo) UpsertTelemetry(context.Context, *coldchain.ReeferTelemetry) error {
	r.telemetryStored = true
	return nil
}

func chilledProfile() *coldchain.ReeferProfile {
	return &coldchain.ReeferProfile{
		VehicleID:        "veh-ref-1",
		TenantID:         "tenant-cc-a",
		Zone1MinTempC:    2.0,
		Zone1MaxTempC:    8.0,
		Zone1TargetTempC: 4.0,
	}
}

// A cold-chain excursion is a regulated GDP/HACCP record. If the database
// refuses to persist it, the ingest must fail closed rather than store a
// temperature reading whose breach has no audit trail.
func TestIngestTelemetry_ExcursionWriteFailureFailsClosed(t *testing.T) {
	ctx := context.Background()
	hot := coldchain.IngestReeferTelemetryInput{
		VehicleID:  "veh-ref-1",
		Zone1TempC: 12.5, // above 8C max + 3C -> critical over-temp
	}

	t.Run("new excursion create error surfaces and telemetry is not stored", func(t *testing.T) {
		repo := &failingExcursionRepo{profile: chilledProfile(), createErr: errors.New("disk full")}
		svc := coldchain.NewService(repo)

		got, err := svc.IngestTelemetry(ctx, "tenant-cc-a", hot)
		require.Error(t, err, "failed excursion persistence must not be swallowed")
		assert.ErrorContains(t, err, "disk full")
		assert.Nil(t, got)
		assert.False(t, repo.telemetryStored, "must not store telemetry without its breach record")
	})

	t.Run("active excursion update error surfaces and telemetry is not stored", func(t *testing.T) {
		active := &coldchain.TemperatureExcursion{
			ID:            "exc-1",
			TenantID:      "tenant-cc-a",
			VehicleID:     "veh-ref-1",
			ZoneNumber:    1,
			ExcursionType: coldchain.ExcursionOverTemp,
			Status:        coldchain.ExcursionOpen,
			PeakTempC:     11.0,
		}
		repo := &failingExcursionRepo{profile: chilledProfile(), active: active, updateErr: errors.New("write conflict")}
		svc := coldchain.NewService(repo)

		got, err := svc.IngestTelemetry(ctx, "tenant-cc-a", hot)
		require.Error(t, err)
		assert.ErrorContains(t, err, "write conflict")
		assert.Nil(t, got)
		assert.False(t, repo.telemetryStored)
	})

	t.Run("healthy repository still stores telemetry", func(t *testing.T) {
		repo := &failingExcursionRepo{profile: chilledProfile()}
		svc := coldchain.NewService(repo)

		got, err := svc.IngestTelemetry(ctx, "tenant-cc-a", hot)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.True(t, got.HasActiveExcursion)
		assert.True(t, repo.telemetryStored)
	})
}

// A reading of the opposite direction must not be written into the existing
// incident: it resolves that one and opens a fresh incident of the right type.
func TestIngestTelemetry_OppositeDirectionOpensNewExcursion(t *testing.T) {
	ctx := context.Background()
	under := &coldchain.TemperatureExcursion{
		ID: "exc-under", TenantID: "tenant-cc-a", VehicleID: "veh-ref-1",
		ZoneNumber: 1, ExcursionType: coldchain.ExcursionUnderTemp,
		Status: coldchain.ExcursionOpen, Severity: coldchain.SeverityWarning,
		StartTime: time.Now().Add(-10 * time.Minute), PeakTempC: 0.5,
	}
	repo := &failingExcursionRepo{profile: chilledProfile(), active: under}
	svc := coldchain.NewService(repo)

	_, err := svc.IngestTelemetry(ctx, "tenant-cc-a", coldchain.IngestReeferTelemetryInput{
		VehicleID: "veh-ref-1", Zone1TempC: 12.5, // over max + 3 → critical
	})
	require.NoError(t, err)

	require.Len(t, repo.updated, 1, "the opposite-direction incident is resolved")
	assert.Equal(t, coldchain.ExcursionUnderTemp, repo.updated[0].ExcursionType)
	assert.Equal(t, coldchain.ExcursionResolved, repo.updated[0].Status)
	require.NotNil(t, repo.updated[0].EndTime)

	require.Len(t, repo.created, 1, "a new incident of the correct type is opened")
	assert.Equal(t, coldchain.ExcursionOverTemp, repo.created[0].ExcursionType)
	assert.Equal(t, coldchain.SeverityCritical, repo.created[0].Severity)
}

// An existing WARNING incident escalates to CRITICAL when the peak crosses
// the critical band (severity was previously never persisted on update).
func TestIngestTelemetry_ExistingExcursionEscalatesSeverity(t *testing.T) {
	ctx := context.Background()
	over := &coldchain.TemperatureExcursion{
		ID: "exc-over", TenantID: "tenant-cc-a", VehicleID: "veh-ref-1",
		ZoneNumber: 1, ExcursionType: coldchain.ExcursionOverTemp,
		Status: coldchain.ExcursionOpen, Severity: coldchain.SeverityWarning,
		StartTime: time.Now().Add(-5 * time.Minute), PeakTempC: 9.0,
	}
	repo := &failingExcursionRepo{profile: chilledProfile(), active: over}
	svc := coldchain.NewService(repo)

	_, err := svc.IngestTelemetry(ctx, "tenant-cc-a", coldchain.IngestReeferTelemetryInput{
		VehicleID: "veh-ref-1", Zone1TempC: 12.5,
	})
	require.NoError(t, err)
	require.Len(t, repo.updated, 1)
	assert.Equal(t, coldchain.SeverityCritical, repo.updated[0].Severity)
	assert.Equal(t, 12.5, repo.updated[0].PeakTempC)
	assert.Empty(t, repo.created, "no duplicate incident for the same direction")
}

// A prolonged door-open breach must exist as a HACCP record that escalates and
// resolves; previously only a boolean flag was set and lost on the next frame.
func TestIngestTelemetry_ProlongedDoorOpenExcursionLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := &failingExcursionRepo{profile: chilledProfile()}
	svc := coldchain.NewService(repo)

	// 240 s open → WARNING incident created even though temperature is fine.
	_, err := svc.IngestTelemetry(ctx, "tenant-cc-a", coldchain.IngestReeferTelemetryInput{
		VehicleID: "veh-ref-1", Zone1TempC: 4.0,
		DoorStatus: coldchain.DoorOpen, DoorOpenDurationSec: 240,
	})
	require.NoError(t, err)
	require.Len(t, repo.created, 1)
	doorExc := repo.created[0]
	assert.Equal(t, coldchain.ExcursionDoorProlongedOpen, doorExc.ExcursionType)
	assert.Equal(t, coldchain.SeverityWarning, doorExc.Severity)
	assert.Equal(t, coldchain.ExcursionOpen, doorExc.Status)

	// 320 s open → same incident escalates to CRITICAL.
	repo.active = doorExc
	_, err = svc.IngestTelemetry(ctx, "tenant-cc-a", coldchain.IngestReeferTelemetryInput{
		VehicleID: "veh-ref-1", Zone1TempC: 4.0,
		DoorStatus: coldchain.DoorOpen, DoorOpenDurationSec: 320,
	})
	require.NoError(t, err)
	require.Len(t, repo.updated, 1)
	assert.Equal(t, coldchain.SeverityCritical, repo.updated[0].Severity)

	// Door closed → incident resolved with an end time.
	repo.active = repo.updated[0]
	_, err = svc.IngestTelemetry(ctx, "tenant-cc-a", coldchain.IngestReeferTelemetryInput{
		VehicleID: "veh-ref-1", Zone1TempC: 4.0,
		DoorStatus: coldchain.DoorClosed, DoorOpenDurationSec: 0,
	})
	require.NoError(t, err)
	require.Len(t, repo.updated, 2)
	assert.Equal(t, coldchain.ExcursionResolved, repo.updated[1].Status)
	require.NotNil(t, repo.updated[1].EndTime)
}
