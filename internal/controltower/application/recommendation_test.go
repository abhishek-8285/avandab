package application

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	alertsdomain "transport-app/internal/alerts/domain"
	"transport-app/internal/controltower/domain"
)

func fptr(v float64) *float64 { return &v }

func recIDs(recs []Recommendation) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.ID
	}
	return out
}

func TestRankRecommendations_ImpactOrderAndDeterminism(t *testing.T) {
	recs := []Recommendation{
		{ID: "b", Kind: RecKindDelayedTrip, Impact: 90},
		{ID: "a", Kind: RecKindDelayedTrip, Impact: 90},
		{ID: "low", Kind: RecKindIdleVehicle, Impact: 20},
		{ID: "over", Kind: RecKindSOS, Impact: 140},
		{ID: "neg", Kind: RecKindIdleVehicle, Impact: -5},
	}
	got := RankRecommendations(recs)
	assert.Equal(t, []string{"over", "a", "b", "low", "neg"}, recIDs(got))
	assert.Equal(t, 100, got[0].Impact, "impact is capped at 100")
	assert.Equal(t, "critical", got[0].Severity)
	assert.Equal(t, 0, got[4].Impact, "impact floors at 0")
	assert.Equal(t, "low", got[4].Severity)

	// Input is not mutated and repeated ranking is stable.
	assert.Equal(t, 140, recs[3].Impact)
	assert.Equal(t, recIDs(got), recIDs(RankRecommendations(recs)))
}

func TestImpactSeverityBands(t *testing.T) {
	assert.Equal(t, "critical", ImpactSeverity(85))
	assert.Equal(t, "high", ImpactSeverity(60))
	assert.Equal(t, "medium", ImpactSeverity(40))
	assert.Equal(t, "low", ImpactSeverity(39))
}

func TestBuildRecommendations_DeterministicAcrossInputs(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	delayedEta := now.Add(-30 * time.Minute)
	trips := []domain.ControlTowerTrip{
		{
			TripID: "trip-delayed", TripNumber: "TRIP-1", Status: "in_transit",
			Driver:  domain.DriverInfo{ID: "d1", Name: "Driver One", Phone: "999"},
			Vehicle: domain.VehicleInfo{ID: "v1", VehicleNumber: "VH-1"},
			Stops:   []domain.ControlTowerStop{{ID: "s1", StopSequence: 1, Latitude: 28.6, Longitude: 77.1, Status: "pending"}},
			CurrentStop: &domain.ControlTowerStop{
				ID: "s1", StopSequence: 1, Latitude: 28.6, Longitude: 77.1, Status: "pending",
			},
			Progression: domain.ControlTowerProgression{TotalStops: 2, CompletedStops: 1, ProgressPercent: 50},
			Telemetry:   domain.ControlTowerTelemetry{EtaMax: &delayedEta, MarkerStatus: "running"},
		},
		{
			TripID: "trip-nodriver", TripNumber: "TRIP-2", Status: "assigned",
			Stops:       []domain.ControlTowerStop{{ID: "s2", StopSequence: 1, Latitude: 28.0, Longitude: 77.0, Status: "pending"}},
			CurrentStop: &domain.ControlTowerStop{ID: "s2", StopSequence: 1, Latitude: 28.0, Longitude: 77.0, Status: "pending"},
		},
	}
	alerts := []alertsdomain.Alert{
		{
			ID: "alert-1", Severity: alertsdomain.SeverityCritical, SeverityRank: alertsdomain.RankCritical,
			AckStatus: alertsdomain.AckStatusOpen, Title: "SOS overspeed",
			CreatedAt: now.Add(-2 * time.Hour),
		},
		{
			ID: "alert-info", Severity: alertsdomain.SeverityInfo, SeverityRank: alertsdomain.RankInfo,
			AckStatus: alertsdomain.AckStatusOpen, Title: "noise", CreatedAt: now,
		},
	}
	snap := RecommendationSnapshot{
		Now:    now,
		Trips:  trips,
		Alerts: alerts,
		AvailableDrivers: []DriverCandidate{
			{ID: "d-far", Name: "Far", Latitude: fptr(10), Longitude: fptr(10)},
			{ID: "d-near", Name: "Near", Latitude: fptr(28.01), Longitude: fptr(77.01)},
		},
		AvailableVehicles: []VehicleCandidate{
			{ID: "v-idle", Number: "VH-IDLE", Latitude: fptr(28.0), Longitude: fptr(77.0)},
		},
	}
	first := BuildRecommendations(snap)
	second := BuildRecommendations(snap)
	require.Equal(t, recIDs(first), recIDs(second))

	assert.Equal(t, []string{
		"critical_alert:alert-1",
		"stuck_dispatch:trip-nodriver:no_driver",
		"delayed_trip:trip-delayed",
		"idle_vehicle:v-idle",
	}, recIDs(first))

	// Critical alert: rank-1 base 95 + 2h age.
	assert.Equal(t, 97, first[0].Impact)
	// Nearest driver (positioned) wins over the far one.
	noDriver := first[1]
	require.NotEmpty(t, noDriver.Actions)
	assert.Equal(t, ActionAssignDriver, noDriver.Actions[0].Type)
	assert.Equal(t, "d-near", noDriver.Actions[0].Args["driver_id"])
	// Delayed: 60 + 30m/5 = 66.
	assert.Equal(t, 66, first[2].Impact)
	// Info alert is not an exception.
	for _, r := range first {
		assert.NotEqual(t, "critical_alert:alert-info", r.ID)
	}
}

func TestBuildRecommendations_NoDriverWhenNoneAvailable(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	recs := BuildRecommendations(RecommendationSnapshot{
		Now: now,
		Trips: []domain.ControlTowerTrip{{
			TripID: "trip-1", TripNumber: "TRIP-1", Status: "assigned",
		}},
	})
	require.Len(t, recs, 1)
	assert.Equal(t, RecKindStuckDispatch, recs[0].Kind)
	assert.Contains(t, recs[0].Reason, "no driver is available")
	for _, a := range recs[0].Actions {
		assert.NotEqual(t, ActionAssignDriver, a.Type)
	}
}

func TestBuildRecommendations_StaleTelemetryAndSOS(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	lastSeen := now.Add(-50 * time.Minute)
	recs := BuildRecommendations(RecommendationSnapshot{
		Now: now,
		Trips: []domain.ControlTowerTrip{{
			TripID: "trip-sos", TripNumber: "TRIP-SOS", Status: "started",
			Driver:    domain.DriverInfo{ID: "d1", Phone: "123"},
			Vehicle:   domain.VehicleInfo{ID: "v1"},
			Safety:    domain.ControlTowerSafety{HasActiveSOS: true},
			SyncState: domain.ControlTowerSyncState{IsStale: true},
			Telemetry: domain.ControlTowerTelemetry{LastSeenAt: &lastSeen, MarkerStatus: "no_signal"},
		}},
	})
	require.GreaterOrEqual(t, len(recs), 2)
	assert.Equal(t, RecKindSOS, recs[0].Kind, "SOS ranks first")
	assert.Equal(t, 100, recs[0].Impact)
	var stuck *Recommendation
	for i := range recs {
		if recs[i].Kind == RecKindStuckDispatch {
			stuck = &recs[i]
		}
	}
	require.NotNil(t, stuck)
	assert.Contains(t, stuck.ID, "no_signal")
	assert.Equal(t, 55+5, stuck.Impact, "50 stale minutes at 10m per point")
}

func TestBuildRecommendations_SLABreachFromPlannedArrival(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	recs := BuildRecommendations(RecommendationSnapshot{
		Now: now,
		Trips: []domain.ControlTowerTrip{{
			TripID: "trip-sla", TripNumber: "TRIP-SLA", Status: "in_transit",
			Driver:  domain.DriverInfo{ID: "d1"},
			Vehicle: domain.VehicleInfo{ID: "v1"},
		}},
		PlannedArrivals: map[string]time.Time{"trip-sla": now.Add(-20 * time.Minute)},
	})
	require.Len(t, recs, 1)
	assert.Equal(t, RecKindSLABreach, recs[0].Kind)
	assert.Equal(t, 88+2, recs[0].Impact)
}

func TestNearestDriver_FallbackWithoutPositions(t *testing.T) {
	d, km, ok := nearestDriver([]DriverCandidate{
		{ID: "d-b", Name: "B"}, {ID: "d-a", Name: "A"},
	}, fptr(0), fptr(0))
	require.True(t, ok)
	assert.Equal(t, "d-a", d.ID, "stable ID order when no positions exist")
	assert.Equal(t, 0.0, km)
}

func TestHaversineKM(t *testing.T) {
	// Delhi (28.6139,77.2090) → Jaipur (26.9124,75.7873) ≈ 240 km.
	km := haversineKM(28.6139, 77.2090, 26.9124, 75.7873)
	assert.InDelta(t, 240, km, 10)
	assert.Equal(t, 0.0, haversineKM(0, 0, 0, 0))
}

func TestHumanDuration(t *testing.T) {
	assert.Equal(t, "<1m", humanDuration(30*time.Second))
	assert.Equal(t, "5m", humanDuration(5*time.Minute))
	assert.Equal(t, "2.5h", humanDuration(150*time.Minute))
	assert.Equal(t, "2.0d", humanDuration(48*time.Hour))
}
