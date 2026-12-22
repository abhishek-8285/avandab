package optimizer

import (
	"context"
	"errors"
	"math"
	"testing"
)

func floatPtr(f float64) *float64 { return &f }
func boolPtr(b bool) *bool        { return &b }

func approx(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("got %.6f, want %.6f", got, want)
	}
}

// Per-class speed limits change duration, and heavier classes cost more per km.
func TestTruckCostModel_CostMathPerClass(t *testing.T) {
	cfg := TruckCostConfig{}
	car, err := NewTruckCostModel(TruckProfile{Class: VehicleClassCar}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	truck, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck3Axle}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	trailer, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTrailer}, cfg)
	if err != nil {
		t.Fatal(err)
	}

	carLeg := car.Leg(100)
	truckLeg := truck.Leg(100)
	trailerLeg := trailer.Leg(100)

	// Speed limits: car fastest, trailer slowest.
	if !(carLeg.DurationMin < truckLeg.DurationMin && truckLeg.DurationMin < trailerLeg.DurationMin) {
		t.Fatalf("expected car < truck < trailer duration, got %.2f / %.2f / %.2f",
			carLeg.DurationMin, truckLeg.DurationMin, trailerLeg.DurationMin)
	}
	// Fuel per km rises with class weight.
	if !(carLeg.FuelCost < truckLeg.FuelCost && truckLeg.FuelCost < trailerLeg.FuelCost) {
		t.Fatalf("expected car < truck < trailer fuel, got %.2f / %.2f / %.2f",
			carLeg.FuelCost, truckLeg.FuelCost, trailerLeg.FuelCost)
	}
	// Distance cost rises with class weight.
	if !(carLeg.DistanceCost < truckLeg.DistanceCost) {
		t.Fatalf("expected car < truck distance cost, got %.2f / %.2f", carLeg.DistanceCost, truckLeg.DistanceCost)
	}

	// Exact math for the 3-axle default: 100 km at 38 km/h.
	approx(t, truckLeg.DurationMin, 100.0/38.0*60.0)
	approx(t, truckLeg.DistanceCost, 100*9.0)
	approx(t, truckLeg.FuelCost, 100.0/100.0*20.0*defaultFuelPricePerL)
	approx(t, truckLeg.TollCost, 100*(1.80+3*0.20))
	approx(t, truckLeg.Total(), truckLeg.DistanceCost+truckLeg.TollCost+truckLeg.FuelCost)
}

// Toll scales with axle count: same class and distance, more axles = higher toll.
func TestTruckCostModel_TollByAxle(t *testing.T) {
	two, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck2Axle}, TruckCostConfig{})
	if err != nil {
		t.Fatal(err)
	}
	four, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck2Axle, Axles: 4}, TruckCostConfig{})
	if err != nil {
		t.Fatal(err)
	}
	twoLeg := two.Leg(50)
	fourLeg := four.Leg(50)
	if fourLeg.TollCost <= twoLeg.TollCost {
		t.Fatalf("4-axle toll %.2f should exceed 2-axle toll %.2f", fourLeg.TollCost, twoLeg.TollCost)
	}
	// Axles only affect toll, not fuel or distance cost.
	approx(t, fourLeg.FuelCost, twoLeg.FuelCost)
	approx(t, fourLeg.DistanceCost, twoLeg.DistanceCost)

	// Toll multiplier is configurable.
	marked, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck2Axle}, TruckCostConfig{TollMultiplier: 2})
	if err != nil {
		t.Fatal(err)
	}
	approx(t, marked.Leg(50).TollCost, 2*twoLeg.TollCost)
}

func TestTruckCostModel_FuelPriceConfigurable(t *testing.T) {
	base, err := NewTruckCostModel(TruckProfile{Class: VehicleClassLCV}, TruckCostConfig{})
	if err != nil {
		t.Fatal(err)
	}
	pricey, err := NewTruckCostModel(TruckProfile{Class: VehicleClassLCV}, TruckCostConfig{FuelPricePerL: 180})
	if err != nil {
		t.Fatal(err)
	}
	approx(t, pricey.Leg(10).FuelCost, 2*base.Leg(10).FuelCost)
}

func TestTruckProfile_Validate(t *testing.T) {
	cases := []TruckProfile{
		{Class: "hovercraft"},
		{Axles: 13},
		{HeightM: -1},
		{HeightM: 7},
		{WeightKG: 100001},
		{LengthM: 31},
	}
	for _, p := range cases {
		if err := p.Validate(); !errors.Is(err, ErrInvalidTruckProfile) {
			t.Fatalf("profile %+v: expected ErrInvalidTruckProfile, got %v", p, err)
		}
	}
	// A valid profile plus a malformed access restriction is rejected by the
	// job-input validation that every provider calls.
	in := OptimizationInput{
		Shipments: []Shipment{{ID: "s1", Latitude: 1, Longitude: 1, Access: &AccessRestrictions{MaxHeightM: floatPtr(-2)}}},
		Vehicles:  []Vehicle{{ID: "v1", Truck: &TruckProfile{Class: VehicleClassTruck2Axle}}},
	}
	if err := in.Validate(); !errors.Is(err, ErrInvalidTruckProfile) {
		t.Fatalf("expected ErrInvalidTruckProfile from input validation, got %v", err)
	}
}

// A known hard limit rejects the vehicle.
func TestTruckCostModel_HardRestrictionRejected(t *testing.T) {
	m, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck3Axle, HeightM: 4.2, WeightKG: 25000}, TruckCostConfig{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = m.StopAccess("s-low-bridge", &AccessRestrictions{MaxHeightM: floatPtr(3.5)})
	if !errors.Is(err, ErrVehicleRestricted) {
		t.Fatalf("expected ErrVehicleRestricted for height, got %v", err)
	}
	_, _, err = m.StopAccess("s-weak-bridge", &AccessRestrictions{MaxWeightKG: floatPtr(10000)})
	if !errors.Is(err, ErrVehicleRestricted) {
		t.Fatalf("expected ErrVehicleRestricted for weight, got %v", err)
	}
	if _, _, err = m.StopAccess("s-no-hazmat", &AccessRestrictions{HazmatAllowed: boolPtr(false)}); err != nil {
		t.Fatalf("non-hazmat vehicle should pass a no-hazmat stop: %v", err)
	}
	hm, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck2Axle, Hazmat: true}, TruckCostConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := hm.StopAccess("s-no-hazmat", &AccessRestrictions{HazmatAllowed: boolPtr(false)}); !errors.Is(err, ErrVehicleRestricted) {
		t.Fatalf("expected hazmat rejection, got %v", err)
	}
}

// A fitting vehicle pays no penalty when the limit is known.
func TestTruckCostModel_KnownLimitFits(t *testing.T) {
	m, err := NewTruckCostModel(TruckProfile{Class: VehicleClassLCV, HeightM: 3.0, WeightKG: 5000}, TruckCostConfig{})
	if err != nil {
		t.Fatal(err)
	}
	penalty, warnings, err := m.StopAccess("s-ok", &AccessRestrictions{
		MaxHeightM: floatPtr(4.5), MaxWeightKG: floatPtr(20000), HazmatAllowed: boolPtr(false),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	approx(t, penalty, 0)
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings, got %v", warnings)
	}
}

// An unknown restriction on an over-threshold vehicle warns and penalises.
func TestTruckCostModel_UnknownRestrictionWarns(t *testing.T) {
	m, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck4Axle, HeightM: 4.5, WeightKG: 30000}, TruckCostConfig{})
	if err != nil {
		t.Fatal(err)
	}
	penalty, warnings, err := m.StopAccess("s-unknown", nil)
	if err != nil {
		t.Fatalf("unknown restriction must warn, not reject: %v", err)
	}
	approx(t, penalty, defaultUnknownHeightPenalty+defaultUnknownWeightPenalty)
	if len(warnings) < 2 {
		t.Fatalf("expected height and weight warnings, got %v", warnings)
	}

	// A known limit on one dimension does not silence the other unknown one.
	penalty, warnings, err = m.StopAccess("s-partial", &AccessRestrictions{MaxHeightM: floatPtr(5.0)})
	if err != nil {
		t.Fatal(err)
	}
	approx(t, penalty, defaultUnknownWeightPenalty)
	if len(warnings) != 1 {
		t.Fatalf("expected one weight warning, got %v", warnings)
	}

	// Configurable penalty.
	cfgM, err := NewTruckCostModel(TruckProfile{Class: VehicleClassTruck4Axle, HeightM: 4.5},
		TruckCostConfig{UnknownHeightPenalty: 7, ConservativeHeightM: 4.0})
	if err != nil {
		t.Fatal(err)
	}
	penalty, _, _ = cfgM.StopAccess("s-unknown", nil)
	if penalty < 7 {
		t.Fatalf("expected configured penalty >= 7, got %v", penalty)
	}
}

func TestAccessRestrictionsFromOSMTags(t *testing.T) {
	a := AccessRestrictionsFromOSMTags(map[string]string{
		"maxheight": "4.2 m",
		"maxweight": "16000",
		"maxlength": "12.5",
		"hazmat":    "no",
	})
	if a.MaxHeightM == nil || *a.MaxHeightM != 4.2 {
		t.Fatalf("maxheight parse failed: %+v", a.MaxHeightM)
	}
	if a.MaxWeightKG == nil || *a.MaxWeightKG != 16000 {
		t.Fatalf("maxweight parse failed: %+v", a.MaxWeightKG)
	}
	if a.MaxLengthM == nil || *a.MaxLengthM != 12.5 {
		t.Fatalf("maxlength parse failed: %+v", a.MaxLengthM)
	}
	if a.HazmatAllowed == nil || *a.HazmatAllowed {
		t.Fatalf("hazmat=no should parse as not allowed: %+v", a.HazmatAllowed)
	}
	// Unparseable values stay unknown (nil), never guessed.
	b := AccessRestrictionsFromOSMTags(map[string]string{"maxheight": "default"})
	if b.MaxHeightM != nil {
		t.Fatal("unparseable maxheight must stay unknown")
	}
}

// The sequence itself changes with vehicle class: the heavy truck prefers the
// far stop with known clearance over the near stop with unknown clearance,
// while the light LCV takes the near stop first.
func TestVRPMinCost_SequenceChangesWithVehicleClass(t *testing.T) {
	depot := [2]float64{19.0, 72.0}
	shipments := []Shipment{
		{ID: "s-near", Latitude: 19.001, Longitude: 72.0},
		{ID: "s-far", Latitude: 19.02, Longitude: 72.0, Access: &AccessRestrictions{MaxHeightM: floatPtr(4.6)}},
	}
	solve := func(p TruckProfile) []string {
		in := OptimizationInput{
			Shipments: shipments,
			Vehicles: []Vehicle{{
				ID: "v1", StartLat: depot[0], StartLng: depot[1], Capacity: 1000,
				Truck: &p,
			}},
		}
		out, err := (&VRPMinCost{}).Solve(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, leg := range out.Routes[0].Legs {
			ids = append(ids, leg.ShipmentID)
		}
		return ids
	}

	lcvOrder := solve(TruckProfile{Class: VehicleClassLCV, HeightM: 2.5})
	truckOrder := solve(TruckProfile{Class: VehicleClassTruck4Axle, HeightM: 4.5})
	if len(lcvOrder) != 2 || len(truckOrder) != 2 {
		t.Fatalf("expected both stops served, got lcv=%v truck=%v", lcvOrder, truckOrder)
	}
	if lcvOrder[0] != "s-near" {
		t.Fatalf("LCV should start with the near stop, got %v", lcvOrder)
	}
	if truckOrder[0] != "s-far" {
		t.Fatalf("heavy truck should start with the known-clearance far stop, got %v", truckOrder)
	}
}

// A vehicle blocked by a known hard restriction is not assigned the stop.
func TestVRPMinCost_HardRestrictionLeavesUnassigned(t *testing.T) {
	in := OptimizationInput{
		Shipments: []Shipment{
			{ID: "s1", Latitude: 19.01, Longitude: 72.0, Access: &AccessRestrictions{MaxWeightKG: floatPtr(5000)}},
		},
		Vehicles: []Vehicle{{
			ID: "v1", StartLat: 19.0, StartLng: 72.0, Capacity: 100,
			Truck: &TruckProfile{Class: VehicleClassTruck3Axle, WeightKG: 25000},
		}},
	}
	out, err := (&VRPMinCost{}).Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Routes[0].Legs) != 0 {
		t.Fatalf("restricted shipment must stay unassigned, got %d legs", len(out.Routes[0].Legs))
	}
	found := false
	for _, w := range out.Warnings {
		if len(w) > 0 {
			found = true
		}
	}
	if !found {
		t.Fatal("expected an unassigned-restriction warning")
	}
}

// The breakdown is attached per route and aggregated on the output, and its
// components add up to the total.
func TestVRPMinCost_CostBreakdown(t *testing.T) {
	in := OptimizationInput{
		Shipments: []Shipment{
			{ID: "s1", Latitude: 19.05, Longitude: 72.1, Access: &AccessRestrictions{MaxHeightM: floatPtr(4.5)}},
			{ID: "s2", Latitude: 19.2, Longitude: 72.2},
		},
		Vehicles: []Vehicle{{
			ID: "v1", StartLat: 19.0, StartLng: 72.0, Capacity: 100,
			Truck: &TruckProfile{Class: VehicleClassTruck2Axle, HeightM: 3.8, Axles: 2},
		}},
	}
	out, err := (&VRPMinCost{}).Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	rc := out.Routes[0].Cost
	if rc == nil {
		t.Fatal("expected a cost breakdown on a truck-profiled route")
	}
	approx(t, rc.TotalCost, rc.DistanceCost+rc.TollCost+rc.FuelCost+rc.PenaltyCost)
	approx(t, rc.DistanceKM, out.Routes[0].TotalKM)
	if out.Cost == nil {
		t.Fatal("expected an aggregate cost on the output")
	}
	approx(t, out.Cost.TotalCost, rc.TotalCost)
	approx(t, out.TotalCost, rc.TotalCost)
}

// No truck profile keeps the legacy behaviour (no breakdown, no warnings).
func TestVRPMinCost_NoProfileKeepsLegacy(t *testing.T) {
	in := OptimizationInput{
		Shipments: []Shipment{{ID: "s1", Latitude: 19.05, Longitude: 72.1}},
		Vehicles:  []Vehicle{{ID: "v1", StartLat: 19.0, StartLng: 72.0, Capacity: 10}},
	}
	out, err := (&VRPMinCost{}).Solve(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if out.Routes[0].Cost != nil || out.Cost != nil {
		t.Fatal("legacy vehicles must not get a truck breakdown")
	}
	if len(out.Warnings) != 0 {
		t.Fatalf("legacy vehicles must not warn, got %v", out.Warnings)
	}
}
