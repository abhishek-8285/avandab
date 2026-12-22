package loadplan_test

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/loadplan"
)

func itemOfSuggestion(s loadplan.SuggestedItem) loadplan.Item {
	return loadplan.Item{
		ID:          s.Reference,
		LengthMM:    s.LengthMM,
		WidthMM:     s.WidthMM,
		HeightMM:    s.HeightMM,
		WeightKG:    s.WeightKG,
		PositionXMM: s.PositionXMM,
		PositionYMM: s.PositionYMM,
		PositionZMM: s.PositionZMM,
		RotationDeg: s.RotationDeg,
		StackLevel:  s.StackLevel,
	}
}

func validateSuggestion(t *testing.T, veh loadplan.VehicleOption, sug loadplan.VehicleSuggestion) {
	t.Helper()
	bayL, bayW, bayH := veh.BayLengthMM, veh.BayWidthMM, veh.BayHeightMM
	payload := veh.MaxPayloadKG
	plan := loadplan.Plan{
		BayLengthMM:  &bayL,
		BayWidthMM:   &bayW,
		BayHeightMM:  &bayH,
		MaxPayloadKG: &payload,
	}
	for _, s := range sug.Items {
		it := itemOfSuggestion(s)
		plan.Items = append(plan.Items, it)
		require.NoError(t, plan.ValidatePlacement(it), "optimizer emitted an illegal placement for %s", s.Reference)
	}
	require.NoError(t, plan.ValidateAll())
	assert.LessOrEqual(t, sug.WeightKG, payload+1e-6, "payload ceiling is a hard constraint")
}

// TestFillRateOptimizerRespectsGeometryAndWeight proves every suggestion passes
// the real 3D AABB validator and never exceeds the payload.
func TestFillRateOptimizerRespectsGeometryAndWeight(t *testing.T) {
	veh := loadplan.VehicleOption{ID: "v1", BayLengthMM: 2000, BayWidthMM: 1000, BayHeightMM: 1200, MaxPayloadKG: 1000}
	res := loadplan.Optimize(loadplan.OptimizeInput{
		Vehicles: []loadplan.VehicleOption{veh},
		Candidates: []loadplan.Candidate{
			{Reference: "a", LengthMM: 1500, WidthMM: 900, HeightMM: 500, WeightKG: 400},
			{Reference: "b", LengthMM: 1500, WidthMM: 900, HeightMM: 500, WeightKG: 400},
			{Reference: "heavy", LengthMM: 500, WidthMM: 500, HeightMM: 500, WeightKG: 900},
		},
	})
	require.Len(t, res.Vehicles, 1)
	validateSuggestion(t, veh, res.Vehicles[0])
	assert.Len(t, res.Vehicles[0].Items, 2, "two 400kg boxes fit; the 900kg box would break the payload")
	assert.Len(t, res.Unassigned, 1)

	// Geometry, not just weight: a box longer than every bay stays out.
	res = loadplan.Optimize(loadplan.OptimizeInput{
		Vehicles: []loadplan.VehicleOption{veh},
		Candidates: []loadplan.Candidate{
			{Reference: "long", LengthMM: 3000, WidthMM: 500, HeightMM: 500, WeightKG: 10},
		},
	})
	assert.Empty(t, res.Vehicles)
	require.Len(t, res.Unassigned, 1)
	assert.Equal(t, "does not fit any bay", res.Unassigned[0].Reason)
}

// naiveFloorPack is the baseline: candidates in input order, floor only, no
// rotation, first vehicle that accepts them.
func naiveFloorPack(veh loadplan.VehicleOption, candidates []loadplan.Candidate) float64 {
	bayL, bayW, bayH := veh.BayLengthMM, veh.BayWidthMM, veh.BayHeightMM
	plan := loadplan.Plan{BayLengthMM: &bayL, BayWidthMM: &bayW, BayHeightMM: &bayH}
	var volume float64
	for _, c := range candidates {
		it := loadplan.Item{
			ID: c.Reference, LengthMM: c.LengthMM, WidthMM: c.WidthMM, HeightMM: c.HeightMM,
			WeightKG: c.WeightKG,
		}
		if err := plan.ValidatePlacement(it); err != nil {
			continue
		}
		plan.Items = append(plan.Items, it)
		volume += c.VolumeM3()
	}
	return volume
}

// TestFillRateOptimizerBeatsNaive proves the heuristic uses stacking and
// rotation the floor-only baseline cannot.
func TestFillRateOptimizerBeatsNaive(t *testing.T) {
	veh := loadplan.VehicleOption{ID: "v1", BayLengthMM: 1000, BayWidthMM: 1000, BayHeightMM: 2000, MaxPayloadKG: 5000}
	candidates := []loadplan.Candidate{
		{Reference: "a", LengthMM: 1000, WidthMM: 1000, HeightMM: 600, WeightKG: 100},
		{Reference: "b", LengthMM: 1000, WidthMM: 1000, HeightMM: 600, WeightKG: 100},
	}
	naive := naiveFloorPack(veh, candidates)
	res := loadplan.Optimize(loadplan.OptimizeInput{
		Vehicles:   []loadplan.VehicleOption{veh},
		Candidates: candidates,
	})
	require.Len(t, res.Vehicles, 1)
	validateSuggestion(t, veh, res.Vehicles[0])
	assert.Greater(t, res.Vehicles[0].VolumeM3, naive+1e-9,
		"stacking two boxes must beat the floor-only baseline")
}

// TestFillRateOptimizerIsDeterministic pins the stable tie-breaks.
func TestFillRateOptimizerIsDeterministic(t *testing.T) {
	in := loadplan.OptimizeInput{
		Vehicles: []loadplan.VehicleOption{
			{ID: "v2", BayLengthMM: 1000, BayWidthMM: 800, BayHeightMM: 800, MaxPayloadKG: 500},
			{ID: "v1", BayLengthMM: 900, BayWidthMM: 900, BayHeightMM: 900, MaxPayloadKG: 500},
		},
		Candidates: []loadplan.Candidate{
			{Reference: "b", LengthMM: 400, WidthMM: 400, HeightMM: 400, WeightKG: 50},
			{Reference: "a", LengthMM: 500, WidthMM: 500, HeightMM: 500, WeightKG: 60},
			{Reference: "c", LengthMM: 450, WidthMM: 450, HeightMM: 450, WeightKG: 55},
		},
	}
	first := loadplan.Optimize(in)
	second := loadplan.Optimize(in)
	assert.Equal(t, first, second)
}

// TestFillRateApplyCreatesPlan writes the suggestion through the normal
// service path and proves the created plan is tenant-scoped.
func TestFillRateApplyCreatesPlan(t *testing.T) {
	db := openTestDB(t)
	s := seedFleet(t, db, "tenant-a", "opt", false)
	svc := loadplan.NewService(db)
	ctx := context.Background()
	req := loadplan.OptimizeRequest{
		Vehicles: []loadplan.VehicleOption{{
			ID: s.vehicleID, BayLengthMM: 2000, BayWidthMM: 1000, BayHeightMM: 1200, MaxPayloadKG: 1000,
		}},
		Candidates: []loadplan.Candidate{
			{Reference: "a", HandlingUnitCode: "HU-A", SourceType: loadplan.SourceManual,
				LengthMM: 1000, WidthMM: 800, HeightMM: 500, WeightKG: 300},
			{Reference: "b", HandlingUnitCode: "HU-B", SourceType: loadplan.SourceManual,
				LengthMM: 1000, WidthMM: 800, HeightMM: 500, WeightKG: 300},
		},
	}
	plan, err := svc.ApplyOptimization(ctx, "tenant-a", req, s.vehicleID)
	require.NoError(t, err)
	assert.Equal(t, "tenant-a", plan.TenantID)
	assert.Len(t, plan.Items, 2)
	assert.Greater(t, plan.UtilizationPct, 0.0)

	// Another tenant cannot apply onto this tenant's vehicle.
	_, err = svc.ApplyOptimization(ctx, "tenant-b", req, s.vehicleID)
	require.ErrorIs(t, err, loadplan.ErrNotFound)
}

func TestFillRateOptimizerVolumeMath(t *testing.T) {
	res := loadplan.Optimize(loadplan.OptimizeInput{
		Vehicles: []loadplan.VehicleOption{{ID: "v", BayLengthMM: 1000, BayWidthMM: 1000, BayHeightMM: 1000, MaxPayloadKG: 1000}},
		Candidates: []loadplan.Candidate{
			{Reference: "cube", LengthMM: 1000, WidthMM: 1000, HeightMM: 500, WeightKG: 100},
		},
	})
	require.Len(t, res.Vehicles, 1)
	assert.InDelta(t, 0.5, res.Vehicles[0].VolumeM3, 1e-9)
	assert.InDelta(t, 50.0, res.Vehicles[0].VolumePct, 1e-6)
	assert.True(t, math.Abs(res.Vehicles[0].EmptyVolumeM3-0.5) < 1e-9)
}
