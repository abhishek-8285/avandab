package loadplan

import (
	"errors"
	"math"
	"testing"
	"time"
)

func f(v float64) *float64 { return &v }

func testPlan() *Plan {
	return &Plan{
		ID:           "plan-1",
		TenantID:     "tenant-a",
		BayCode:      "BAY-1",
		BayLengthMM:  f(3000),
		BayWidthMM:   f(3000),
		BayHeightMM:  f(2000),
		MaxPayloadKG: f(1000),
	}
}

func TestNormalizeRotation(t *testing.T) {
	for in, want := range map[int]int{0: 0, 90: 90, 180: 180, 270: 270, 360: 0, -90: 270, 450: 90} {
		got, err := NormalizeRotation(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeRotation(%d) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := NormalizeRotation(45); !errors.Is(err, ErrInvalidRotation) {
		t.Fatalf("45 degrees must be rejected, got %v", err)
	}
}

func TestCollisionRejectsOverlapAllowsAdjacent(t *testing.T) {
	p := testPlan()
	first := Item{ID: "a", LengthMM: 1000, WidthMM: 1000, HeightMM: 500}
	if err := p.ValidatePlacement(first); err != nil {
		t.Fatalf("first item: %v", err)
	}
	p.Items = []Item{first}

	overlap := Item{ID: "b", LengthMM: 500, WidthMM: 500, HeightMM: 500, PositionXMM: 500, PositionYMM: 500}
	if err := p.ValidatePlacement(overlap); !errors.Is(err, ErrCollision) {
		t.Fatalf("overlap must collide, got %v", err)
	}

	adjacent := Item{ID: "c", LengthMM: 500, WidthMM: 500, HeightMM: 500, PositionXMM: 1000, PositionYMM: 0}
	if err := p.ValidatePlacement(adjacent); err != nil {
		t.Fatalf("touching edge is not a collision: %v", err)
	}
}

func TestBayBoundsReject(t *testing.T) {
	p := testPlan()
	tooLong := Item{ID: "a", LengthMM: 2000, WidthMM: 500, HeightMM: 500, PositionXMM: 1500}
	if err := p.ValidatePlacement(tooLong); !errors.Is(err, ErrOutOfBounds) {
		t.Fatalf("x overflow must be out of bounds, got %v", err)
	}
	tooHigh := Item{ID: "b", LengthMM: 500, WidthMM: 500, HeightMM: 1500, PositionZMM: 1000}
	if err := p.ValidatePlacement(tooHigh); !errors.Is(err, ErrOutOfBounds) {
		t.Fatalf("z overflow must be out of bounds, got %v", err)
	}
	negative := Item{ID: "c", PositionXMM: -1}
	if err := p.ValidatePlacement(negative); !errors.Is(err, ErrOutOfBounds) {
		t.Fatalf("negative position must be out of bounds, got %v", err)
	}
}

func TestRotationChangesFootprint(t *testing.T) {
	fl, fw := Footprint(2000, 1000, 0)
	if fl != 2000 || fw != 1000 {
		t.Fatalf("rotation 0 footprint = %v x %v", fl, fw)
	}
	fl, fw = Footprint(2000, 1000, 90)
	if fl != 1000 || fw != 2000 {
		t.Fatalf("rotation 90 footprint = %v x %v", fl, fw)
	}
}

func TestStackability(t *testing.T) {
	empty := testPlan()
	unsupported := Item{ID: "top", LengthMM: 500, WidthMM: 500, HeightMM: 300, StackLevel: 1, PositionZMM: 400}
	if err := empty.ValidatePlacement(unsupported); !errors.Is(err, ErrUnsupportedStack) {
		t.Fatalf("level 1 without a base at z=400 must fail, got %v", err)
	}

	p := testPlan()
	base := Item{ID: "base", LengthMM: 1000, WidthMM: 1000, HeightMM: 400}
	p.Items = []Item{base}

	wrongZ := Item{ID: "top", LengthMM: 500, WidthMM: 500, HeightMM: 300, StackLevel: 1, PositionZMM: 500}
	if err := p.ValidatePlacement(wrongZ); !errors.Is(err, ErrUnsupportedStack) {
		t.Fatalf("floating stack must fail, got %v", err)
	}

	overhang := Item{ID: "top", LengthMM: 1200, WidthMM: 500, HeightMM: 300, StackLevel: 1, PositionZMM: 400}
	if err := p.ValidatePlacement(overhang); !errors.Is(err, ErrUnsupportedStack) {
		t.Fatalf("overhang must fail support, got %v", err)
	}

	supported := Item{ID: "top", LengthMM: 500, WidthMM: 500, HeightMM: 300, StackLevel: 1, PositionZMM: 400}
	if err := p.ValidatePlacement(supported); err != nil {
		t.Fatalf("supported stack: %v", err)
	}

	floorOffset := Item{ID: "floating", LengthMM: 100, WidthMM: 100, HeightMM: 100, PositionZMM: 50}
	if err := p.ValidatePlacement(floorOffset); !errors.Is(err, ErrUnsupportedStack) {
		t.Fatalf("level 0 off the floor must fail, got %v", err)
	}
}

func TestUtilizationMath(t *testing.T) {
	p := testPlan() // 3 x 3 x 2 m = 18 m3, 1000 kg
	p.Items = []Item{{ID: "a", LengthMM: 3000, WidthMM: 3000, HeightMM: 1000, WeightKG: 500}}
	u := p.Utilization()
	if math.Abs(u.VolumeM3-9) > 1e-9 {
		t.Fatalf("volume = %v", u.VolumeM3)
	}
	if math.Abs(u.VolumePct-50) > 1e-9 || math.Abs(u.WeightPct-50) > 1e-9 {
		t.Fatalf("pct volume=%v weight=%v", u.VolumePct, u.WeightPct)
	}
	if u.Overload {
		t.Fatal("50% is not an overload")
	}

	p.Items = append(p.Items, Item{ID: "b", WeightKG: 1500})
	u = p.Utilization()
	if !u.Overload || u.RawPct <= 100 {
		t.Fatalf("overload flag: %+v", u)
	}
	if u.StoredPct != 100 {
		t.Fatalf("stored pct must stay clamped at 100, got %v", u.StoredPct)
	}
	p.ApplyUtilization()
	if p.UtilizationPct != 100 || !p.Overload || p.PayloadWeightKG != 2000 {
		t.Fatalf("applied: %+v overload=%v weight=%v", p, p.Overload, p.PayloadWeightKG)
	}
}

func TestBuildSequenceByStopOrderLIFO(t *testing.T) {
	stops := []Stop{
		{Sequence: 1, Type: "pickup", Name: "Origin"},
		{Sequence: 2, Type: "drop", Name: "Drop A"},
		{Sequence: 3, Type: "drop", Name: "Drop B"},
	}
	now := time.Now()
	items := []Item{
		{ID: "manual-low", SourceType: SourceManual, StackLevel: 0, CreatedAt: now},
		{ID: "manual-high", SourceType: SourceManual, StackLevel: 1, CreatedAt: now.Add(time.Minute)},
		{ID: "booking", SourceType: SourceBooking, CreatedAt: now},
		{ID: "sto", SourceType: SourceSTO, CreatedAt: now.Add(-time.Minute)},
	}
	groups := BuildSequence(items, stops)
	if len(groups) != 2 {
		t.Fatalf("want 2 groups, got %d: %+v", len(groups), groups)
	}
	if groups[0].StopSequence != 2 || len(groups[0].Items) != 1 || groups[0].Items[0].ID != "booking" {
		t.Fatalf("booking must unload at first drop: %+v", groups[0])
	}
	final := groups[1]
	if final.StopSequence != 3 || len(final.Items) != 3 {
		t.Fatalf("final group: %+v", final)
	}
	// LIFO: highest stack level first, then newest.
	if final.Items[0].ID != "manual-high" || final.Items[1].ID != "manual-low" {
		t.Fatalf("LIFO order wrong: %+v", final.Items)
	}
	if final.Items[0].UnloadSequence != 3001 || final.Items[1].UnloadSequence != 3002 {
		t.Fatalf("sequence encoding wrong: %+v", final.Items)
	}

	// Recompute keeps an explicit target stop prefix.
	items[0].UnloadSequence = 2005
	groups = BuildSequence(items, stops)
	if groups[0].StopSequence != 2 || len(groups[0].Items) != 2 {
		t.Fatalf("explicit stop prefix must be kept: %+v", groups[0])
	}
}

func TestLifecycleTransitions(t *testing.T) {
	valid := [][2]Status{
		{StatusDraft, StatusPlanning},
		{StatusPlanning, StatusPlanned},
		{StatusPlanned, StatusDispatched},
		{StatusDispatched, StatusInTransit},
		{StatusInTransit, StatusCompleted},
		{StatusPlanned, StatusCancelled},
	}
	for _, pair := range valid {
		if !CanTransition(pair[0], pair[1]) {
			t.Fatalf("%s -> %s should be allowed", pair[0], pair[1])
		}
	}
	if CanTransition(StatusDraft, StatusInTransit) {
		t.Fatal("draft -> in_transit must be rejected")
	}
	if CanTransition(StatusCompleted, StatusCancelled) {
		t.Fatal("completed is terminal")
	}
}
