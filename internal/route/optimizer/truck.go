package optimizer

// Truck-aware costing layered over the VRP solver.
//
// This is a cost/penalty model, not certified truck routing: OSRM's public
// car profile does not return OSM maxheight/maxweight tags or truck-specific
// edge costs, so the model uses class speed/fuel/toll factors plus explicit
// access restrictions supplied with the request (customer sites, known low
// bridges) and applies a documented conservative penalty when a restriction
// is unknown but the vehicle exceeds a configured threshold.
//
// All money values are indicative operating estimates (INR), not tariffs.

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// VehicleClass drives speed, toll, fuel and axle defaults.
type VehicleClass string

const (
	VehicleClassCar        VehicleClass = "car"
	VehicleClassLCV        VehicleClass = "lcv" // tempo, pickup, van, mini truck
	VehicleClassTruck2Axle VehicleClass = "truck_2axle"
	VehicleClassTruck3Axle VehicleClass = "truck_3axle"
	VehicleClassTruck4Axle VehicleClass = "truck_4axle"
	VehicleClassTrailer    VehicleClass = "trailer" // 5+ axles
	VehicleClassBus        VehicleClass = "bus"
)

// Valid reports whether the class has a known operating profile.
func (c VehicleClass) Valid() bool {
	_, ok := TruckClassSpecs[c]
	return ok
}

// TruckClassSpec is the per-class operating profile. The numbers are
// configurable defaults for an Indian road-freight cost estimate:
// SpeedKMH is the average loaded speed limit, and the cost factors are
// per-kilometre operating, toll and fuel estimates.
type TruckClassSpec struct {
	SpeedKMH          float64
	DistanceCostPerKM float64 // driver, wear, maintenance
	TollPerKM         float64 // base plaza cost per km
	TollPerAxlePerKM  float64 // extra toll per axle per km
	FuelLPer100KM     float64
	DefaultAxles      int
}

// TruckClassSpecs is the default class table. Callers can override the whole
// cost config (fuel price, toll multiplier) through TruckCostConfig.
var TruckClassSpecs = map[VehicleClass]TruckClassSpec{
	VehicleClassCar:        {SpeedKMH: 55, DistanceCostPerKM: 4, TollPerKM: 0.90, FuelLPer100KM: 6, DefaultAxles: 2},
	VehicleClassLCV:        {SpeedKMH: 45, DistanceCostPerKM: 6, TollPerKM: 1.20, TollPerAxlePerKM: 0.15, FuelLPer100KM: 10, DefaultAxles: 2},
	VehicleClassTruck2Axle: {SpeedKMH: 40, DistanceCostPerKM: 8, TollPerKM: 1.60, TollPerAxlePerKM: 0.20, FuelLPer100KM: 16, DefaultAxles: 2},
	VehicleClassTruck3Axle: {SpeedKMH: 38, DistanceCostPerKM: 9, TollPerKM: 1.80, TollPerAxlePerKM: 0.20, FuelLPer100KM: 20, DefaultAxles: 3},
	VehicleClassTruck4Axle: {SpeedKMH: 36, DistanceCostPerKM: 10, TollPerKM: 2.00, TollPerAxlePerKM: 0.20, FuelLPer100KM: 24, DefaultAxles: 4},
	VehicleClassTrailer:    {SpeedKMH: 34, DistanceCostPerKM: 12, TollPerKM: 2.30, TollPerAxlePerKM: 0.20, FuelLPer100KM: 30, DefaultAxles: 5},
	VehicleClassBus:        {SpeedKMH: 45, DistanceCostPerKM: 9, TollPerKM: 1.70, TollPerAxlePerKM: 0.15, FuelLPer100KM: 20, DefaultAxles: 2},
}

// ClassForVehicleType maps the vehicles master's vehicle_type to a class.
func ClassForVehicleType(vehicleType string) VehicleClass {
	switch strings.ToLower(strings.TrimSpace(vehicleType)) {
	case "truck":
		return VehicleClassTruck2Axle
	case "mini_truck", "tempo", "pickup", "van":
		return VehicleClassLCV
	case "bus":
		return VehicleClassBus
	default:
		return VehicleClassTruck2Axle
	}
}

// TruckProfile is the physical/operational profile of a routing vehicle.
type TruckProfile struct {
	Class    VehicleClass `json:"class,omitempty"`
	Axles    int          `json:"axles,omitempty"`
	HeightM  float64      `json:"height_m,omitempty"`
	WeightKG float64      `json:"weight_kg,omitempty"`
	LengthM  float64      `json:"length_m,omitempty"`
	Hazmat   bool         `json:"hazmat,omitempty"`
}

// Validate rejects impossible profiles (negative/absurd dimensions), so a
// malformed fleet record never silently drives the cost model.
func (p TruckProfile) Validate() error {
	if p.Class != "" && !p.Class.Valid() {
		return fmt.Errorf("%w: unknown vehicle class %q", ErrInvalidTruckProfile, p.Class)
	}
	if p.Axles < 0 || p.Axles > 12 {
		return fmt.Errorf("%w: axle count %d outside 0..12", ErrInvalidTruckProfile, p.Axles)
	}
	if p.HeightM < 0 || p.HeightM > 6 {
		return fmt.Errorf("%w: height %.2fm outside 0..6m", ErrInvalidTruckProfile, p.HeightM)
	}
	if p.WeightKG < 0 || p.WeightKG > 100000 {
		return fmt.Errorf("%w: weight %.0fkg outside 0..100000kg", ErrInvalidTruckProfile, p.WeightKG)
	}
	if p.LengthM < 0 || p.LengthM > 30 {
		return fmt.Errorf("%w: length %.2fm outside 0..30m", ErrInvalidTruckProfile, p.LengthM)
	}
	return nil
}

// WithDefaults fills the class from axles/weight when absent and the axle
// count from the class table. It does not validate; call Validate first.
func (p TruckProfile) WithDefaults() TruckProfile {
	if p.Class == "" {
		switch {
		case p.Axles >= 5:
			p.Class = VehicleClassTrailer
		case p.Axles == 4:
			p.Class = VehicleClassTruck4Axle
		case p.Axles == 3:
			p.Class = VehicleClassTruck3Axle
		case p.WeightKG > 0 && p.WeightKG <= 3500:
			p.Class = VehicleClassLCV
		default:
			p.Class = VehicleClassTruck2Axle
		}
	}
	if spec, ok := TruckClassSpecs[p.Class]; ok && p.Axles <= 0 {
		p.Axles = spec.DefaultAxles
	}
	return p
}

// AccessRestrictions are the known limits of a stop or road segment. They
// mirror OSM maxheight/maxweight/maxlength/hazmat tags. OSRM does not return
// those tags, so values arrive with the request (site master) or through
// AccessRestrictionsFromOSMTags when a provider does expose them.
type AccessRestrictions struct {
	MaxHeightM    *float64 `json:"max_height_m,omitempty"`   // OSM maxheight
	MaxWeightKG   *float64 `json:"max_weight_kg,omitempty"`  // OSM maxweight
	MaxLengthM    *float64 `json:"max_length_m,omitempty"`   // OSM maxlength
	HazmatAllowed *bool    `json:"hazmat_allowed,omitempty"` // OSM hazmat
}

// Validate rejects negative limits.
func (a *AccessRestrictions) Validate() error {
	if a == nil {
		return nil
	}
	if a.MaxHeightM != nil && *a.MaxHeightM < 0 {
		return fmt.Errorf("%w: negative max height", ErrInvalidTruckProfile)
	}
	if a.MaxWeightKG != nil && *a.MaxWeightKG < 0 {
		return fmt.Errorf("%w: negative max weight", ErrInvalidTruckProfile)
	}
	if a.MaxLengthM != nil && *a.MaxLengthM < 0 {
		return fmt.Errorf("%w: negative max length", ErrInvalidTruckProfile)
	}
	return nil
}

// AccessRestrictionsFromOSMTags parses the subset of OSM tags this model
// understands. Unparseable values are left unknown (nil) so the caller warns
// instead of guessing. Metric values only ("4.5", "4.5 m", "16000 kg").
func AccessRestrictionsFromOSMTags(tags map[string]string) AccessRestrictions {
	var a AccessRestrictions
	if v, ok := tags["maxheight"]; ok {
		if f, err := parseOSMMeters(v); err == nil {
			a.MaxHeightM = &f
		}
	}
	if v, ok := tags["maxweight"]; ok {
		if f, err := parseOSMMeters(v); err == nil {
			a.MaxWeightKG = &f
		}
	}
	if v, ok := tags["maxlength"]; ok {
		if f, err := parseOSMMeters(v); err == nil {
			a.MaxLengthM = &f
		}
	}
	if v, ok := tags["hazmat"]; ok {
		allowed := strings.ToLower(strings.TrimSpace(v)) != "no"
		a.HazmatAllowed = &allowed
	}
	return a
}

func parseOSMMeters(raw string) (float64, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimSuffix(s, "meters")
	s = strings.TrimSuffix(s, "meter")
	s = strings.TrimSuffix(s, "m")
	s = strings.TrimSuffix(s, "kg")
	s = strings.TrimSpace(s)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("unparseable OSM metric %q", raw)
	}
	return f, nil
}

// TruckCostConfig tunes the estimate. Zero values fall back to the defaults
// documented on WithDefaults.
type TruckCostConfig struct {
	FuelPricePerL        float64 `json:"fuel_price_per_l,omitempty"`
	TollMultiplier       float64 `json:"toll_multiplier,omitempty"`
	ConservativeHeightM  float64 `json:"conservative_height_m,omitempty"`
	ConservativeWeightKG float64 `json:"conservative_weight_kg,omitempty"`
	UnknownHeightPenalty float64 `json:"unknown_height_penalty,omitempty"`
	UnknownWeightPenalty float64 `json:"unknown_weight_penalty,omitempty"`
	HazmatUnknownPenalty float64 `json:"hazmat_unknown_penalty,omitempty"`
}

// Cost defaults: ₹90/L diesel, no toll markup, and the conservative envelope
// (4.0 m / 16 t) above which an unknown restriction is treated as risky.
const (
	defaultFuelPricePerL        = 90.0
	defaultTollMultiplier       = 1.0
	defaultConservativeHeightM  = 4.0
	defaultConservativeWeightKG = 16000.0
	defaultUnknownHeightPenalty = 150.0
	defaultUnknownWeightPenalty = 150.0
	defaultHazmatUnknownPenalty = 200.0
)

// WithDefaults fills zero-valued knobs.
func (c TruckCostConfig) WithDefaults() TruckCostConfig {
	if c.FuelPricePerL <= 0 {
		c.FuelPricePerL = defaultFuelPricePerL
	}
	if c.TollMultiplier <= 0 {
		c.TollMultiplier = defaultTollMultiplier
	}
	if c.ConservativeHeightM <= 0 {
		c.ConservativeHeightM = defaultConservativeHeightM
	}
	if c.ConservativeWeightKG <= 0 {
		c.ConservativeWeightKG = defaultConservativeWeightKG
	}
	if c.UnknownHeightPenalty <= 0 {
		c.UnknownHeightPenalty = defaultUnknownHeightPenalty
	}
	if c.UnknownWeightPenalty <= 0 {
		c.UnknownWeightPenalty = defaultUnknownWeightPenalty
	}
	if c.HazmatUnknownPenalty <= 0 {
		c.HazmatUnknownPenalty = defaultHazmatUnknownPenalty
	}
	return c
}

// LegCost is the cost of one edge.
type LegCost struct {
	DistanceKM   float64
	DurationMin  float64
	DistanceCost float64
	TollCost     float64
	FuelCost     float64
}

// Total is the monetary cost of the edge.
func (l LegCost) Total() float64 { return l.DistanceCost + l.TollCost + l.FuelCost }

// RouteCost is the breakdown returned alongside a route sequence.
type RouteCost struct {
	VehicleClass VehicleClass `json:"vehicle_class,omitempty"`
	DistanceKM   float64      `json:"distance_km"`
	DistanceCost float64      `json:"distance_cost"`
	TollCost     float64      `json:"toll_cost"`
	FuelCost     float64      `json:"fuel_cost"`
	PenaltyCost  float64      `json:"penalty_cost"`
	TotalCost    float64      `json:"total_cost"`
	Warnings     []string     `json:"warnings,omitempty"`
}

// Add accumulates another breakdown (used for the output-level total).
func (c *RouteCost) Add(o RouteCost) {
	c.DistanceKM += o.DistanceKM
	c.DistanceCost += o.DistanceCost
	c.TollCost += o.TollCost
	c.FuelCost += o.FuelCost
	c.PenaltyCost += o.PenaltyCost
	c.TotalCost += o.TotalCost
	c.Warnings = append(c.Warnings, o.Warnings...)
}

// TruckCostModel is the validated per-vehicle estimator.
type TruckCostModel struct {
	Profile TruckProfile
	Spec    TruckClassSpec
	Config  TruckCostConfig
}

// NewTruckCostModel validates the profile and resolves defaults.
func NewTruckCostModel(p TruckProfile, cfg TruckCostConfig) (TruckCostModel, error) {
	if err := p.Validate(); err != nil {
		return TruckCostModel{}, err
	}
	p = p.WithDefaults()
	spec, ok := TruckClassSpecs[p.Class]
	if !ok {
		return TruckCostModel{}, fmt.Errorf("%w: no spec for class %q", ErrInvalidTruckProfile, p.Class)
	}
	return TruckCostModel{Profile: p, Spec: spec, Config: cfg.WithDefaults()}, nil
}

// Leg costs one edge for this vehicle.
func (m TruckCostModel) Leg(km float64) LegCost {
	if km < 0 {
		km = 0
	}
	axles := float64(m.Profile.Axles)
	tollPerKM := (m.Spec.TollPerKM + axles*m.Spec.TollPerAxlePerKM) * m.Config.TollMultiplier
	fuelPerKM := m.Spec.FuelLPer100KM / 100 * m.Config.FuelPricePerL
	return LegCost{
		DistanceKM:   km,
		DurationMin:  km / m.Spec.SpeedKMH * 60,
		DistanceCost: km * m.Spec.DistanceCostPerKM,
		TollCost:     km * tollPerKM,
		FuelCost:     km * fuelPerKM,
	}
}

// PerKM is the all-in monetary cost of one kilometre, used to scale the
// fleet-consolidation bias so it stays comparable across cost units.
func (m TruckCostModel) PerKM() float64 {
	return m.Leg(1).Total()
}

// StopAccess evaluates the stop's known restrictions against the vehicle.
// A known hard violation returns an error wrapping ErrVehicleRestricted; an
// unknown restriction on a dimension the vehicle exceeds returns a
// conservative penalty plus a warning.
func (m TruckCostModel) StopAccess(stopID string, a *AccessRestrictions) (penalty float64, warnings []string, err error) {
	p := m.Profile
	if a == nil {
		a = &AccessRestrictions{}
	}
	if a.MaxHeightM != nil {
		switch {
		case p.HeightM <= 0:
			warnings = append(warnings, fmt.Sprintf("stop %s: maxheight %.2fm known but vehicle height unknown", stopID, *a.MaxHeightM))
		case p.HeightM > *a.MaxHeightM:
			return 0, warnings, fmt.Errorf("%w: stop %s maxheight %.2fm < vehicle %.2fm", ErrVehicleRestricted, stopID, *a.MaxHeightM, p.HeightM)
		}
	}
	if a.MaxWeightKG != nil {
		switch {
		case p.WeightKG <= 0:
			warnings = append(warnings, fmt.Sprintf("stop %s: maxweight %.0fkg known but vehicle weight unknown", stopID, *a.MaxWeightKG))
		case p.WeightKG > *a.MaxWeightKG:
			return 0, warnings, fmt.Errorf("%w: stop %s maxweight %.0fkg < vehicle %.0fkg", ErrVehicleRestricted, stopID, *a.MaxWeightKG, p.WeightKG)
		}
	}
	if a.MaxLengthM != nil {
		switch {
		case p.LengthM <= 0:
			warnings = append(warnings, fmt.Sprintf("stop %s: maxlength %.2fm known but vehicle length unknown", stopID, *a.MaxLengthM))
		case p.LengthM > *a.MaxLengthM:
			return 0, warnings, fmt.Errorf("%w: stop %s maxlength %.2fm < vehicle %.2fm", ErrVehicleRestricted, stopID, *a.MaxLengthM, p.LengthM)
		}
	}
	if a.HazmatAllowed != nil && p.Hazmat && !*a.HazmatAllowed {
		return 0, warnings, fmt.Errorf("%w: stop %s does not allow hazmat", ErrVehicleRestricted, stopID)
	}

	// Unknown dimensions: apply the documented conservative penalty only when
	// the vehicle exceeds the configured envelope.
	if a.MaxHeightM == nil && p.HeightM > m.Config.ConservativeHeightM {
		penalty += m.Config.UnknownHeightPenalty
		warnings = append(warnings, fmt.Sprintf("stop %s: no height restriction data; vehicle %.2fm exceeds conservative %.2fm", stopID, p.HeightM, m.Config.ConservativeHeightM))
	}
	if a.MaxWeightKG == nil && p.WeightKG > m.Config.ConservativeWeightKG {
		penalty += m.Config.UnknownWeightPenalty
		warnings = append(warnings, fmt.Sprintf("stop %s: no weight restriction data; vehicle %.0fkg exceeds conservative %.0fkg", stopID, p.WeightKG, m.Config.ConservativeWeightKG))
	}
	if a.HazmatAllowed == nil && p.Hazmat {
		penalty += m.Config.HazmatUnknownPenalty
		warnings = append(warnings, fmt.Sprintf("stop %s: hazmat allowed unknown; hazmat vehicle penalised", stopID))
	}
	return penalty, warnings, nil
}

// RouteCost computes the breakdown for a solved route from its legs.
func (m TruckCostModel) RouteCost(legs []RouteLeg, shipments map[string]Shipment) RouteCost {
	rc := RouteCost{VehicleClass: m.Profile.Class}
	for _, leg := range legs {
		lc := m.Leg(leg.DistanceKM)
		rc.DistanceKM += lc.DistanceKM
		rc.DistanceCost += lc.DistanceCost
		rc.TollCost += lc.TollCost
		rc.FuelCost += lc.FuelCost
		if s, ok := shipments[leg.ShipmentID]; ok {
			pen, warns, err := m.StopAccess(s.ID, s.Access)
			if err != nil {
				// Hard restrictions are filtered before assignment; if one
				// leaks through, surface it instead of hiding it.
				rc.Warnings = append(rc.Warnings, err.Error())
				continue
			}
			rc.PenaltyCost += pen
			rc.Warnings = append(rc.Warnings, warns...)
		}
	}
	rc.TotalCost = rc.DistanceCost + rc.TollCost + rc.FuelCost + rc.PenaltyCost
	return rc
}

// edgeCost derives distance, duration and monetary cost for one edge. A nil
// model preserves the legacy car-style 40 km/h behaviour.
func edgeCost(m *TruckCostModel, km float64) (distanceKM, durationMin, cost float64) {
	if m == nil {
		return km, km / defaultSpeedKMH * 60, km
	}
	lc := m.Leg(km)
	return lc.DistanceKM, lc.DurationMin, lc.Total()
}

// perKMBias keeps the fleet-consolidation bias comparable across cost units.
func perKMBias(m *TruckCostModel) float64 {
	if m == nil {
		return 1
	}
	return m.PerKM()
}

// costModelsFor builds one validated model per vehicle (nil when the vehicle
// has no truck profile, preserving the legacy car-ish 40 km/h behaviour).
func costModelsFor(in OptimizationInput) ([]*TruckCostModel, error) {
	models := make([]*TruckCostModel, len(in.Vehicles))
	for i := range in.Vehicles {
		if in.Vehicles[i].Truck == nil {
			continue
		}
		m, err := NewTruckCostModel(*in.Vehicles[i].Truck, in.Constraints.TruckCost)
		if err != nil {
			return nil, fmt.Errorf("vehicle %s: %w", in.Vehicles[i].ID, err)
		}
		models[i] = &m
	}
	return models, nil
}

// ApplyTruckCosts attaches a cost breakdown to every truck-profiled route and
// aggregates the output total. Non-profiled routes keep their legacy cost.
// It also reports unassigned shipments that no truck can serve.
func ApplyTruckCosts(out *OptimizationOutput, in OptimizationInput) {
	shipments := make(map[string]Shipment, len(in.Shipments))
	for _, s := range in.Shipments {
		shipments[s.ID] = s
	}
	models, err := costModelsFor(in)
	if err != nil {
		return // Validate already rejected malformed profiles; never guess.
	}
	byVehicle := make(map[string]*TruckCostModel, len(in.Vehicles))
	for i, v := range in.Vehicles {
		byVehicle[v.ID] = models[i]
	}

	total := RouteCost{}
	assigned := map[string]bool{}
	totalCost := 0.0
	for i := range out.Routes {
		r := &out.Routes[i]
		for _, leg := range r.Legs {
			assigned[leg.ShipmentID] = true
		}
		m := byVehicle[r.VehicleID]
		if m == nil {
			totalCost += r.TotalKM + r.TotalMin
			continue
		}
		rc := m.RouteCost(r.Legs, shipments)
		r.Cost = &rc
		total.Add(rc)
		totalCost += rc.TotalCost
		out.Warnings = append(out.Warnings, rc.Warnings...)
	}
	if total.TotalCost > 0 || total.DistanceKM > 0 {
		out.Cost = &total
		out.TotalCost = totalCost
	}

	// Explain unassigned shipments only when a known hard restriction is why.
	for _, s := range in.Shipments {
		if assigned[s.ID] {
			continue
		}
		for i := range in.Vehicles {
			if models[i] == nil {
				continue
			}
			if _, _, err := models[i].StopAccess(s.ID, s.Access); err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("shipment %s unassigned: %s", s.ID, err.Error()))
				break
			}
		}
	}
}
