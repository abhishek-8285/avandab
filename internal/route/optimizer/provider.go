package optimizer

import (
	"context"
	"fmt"
	"time"
)

// Optimizer is the VRP contract. Every routing backend implements this.
// The API/handler layer never branches on provider — it calls optimizer.Solve.
type Optimizer interface {
	// Name returns canonical id: "mock" | "osrm-public" | "osrm-selfhost" | "osrm"
	Name() string
	// Solve computes routes. Must be deterministic for same input.
	Solve(ctx context.Context, input OptimizationInput) (OptimizationOutput, error)
}

// Shipment is a delivery/request to route.
type Shipment struct {
	ID              string   `json:"id"`
	Latitude        float64  `json:"latitude"`
	Longitude       float64  `json:"longitude"`
	Demand          float64  `json:"demand,omitempty"`            // capacity units
	TimeWindowStart *string  `json:"time_window_start,omitempty"` // RFC3339
	TimeWindowEnd   *string  `json:"time_window_end,omitempty"`
	Skills          []string `json:"skills,omitempty"`
	// Access holds known height/weight/length/hazmat limits at the stop
	// (OSM maxheight/maxweight tags when a provider or site master supplies
	// them). Nil means unknown -> the cost model warns and penalises when the
	// vehicle exceeds its conservative envelope.
	Access *AccessRestrictions `json:"access,omitempty"`
}

// Vehicle is a routing vehicle.
type Vehicle struct {
	ID       string   `json:"id"`
	StartLat float64  `json:"start_lat"`
	StartLng float64  `json:"start_lng"`
	EndLat   *float64 `json:"end_lat,omitempty"`
	EndLng   *float64 `json:"end_lng,omitempty"`
	Capacity float64  `json:"capacity,omitempty"`
	Skills   []string `json:"skills,omitempty"`
	// Truck enables class-aware speed, toll, fuel and restriction costing.
	// Nil keeps the legacy 40 km/h car-style estimate.
	Truck *TruckProfile `json:"truck,omitempty"`
}

// Constraints holds VRP constraints.
type Constraints struct {
	MaxShipmentsPerVehicle *int            `json:"max_shipments_per_vehicle,omitempty"`
	MaxRouteDurationMin    *int            `json:"max_route_duration_min,omitempty"`
	TerrainAvoid           []string        `json:"terrain_avoid,omitempty"`
	TruckCost              TruckCostConfig `json:"truck_cost,omitempty"`
}

// OptimizationInput is the job input stored as input_json.
type OptimizationInput struct {
	Shipments   []Shipment  `json:"shipments"`
	Vehicles    []Vehicle   `json:"vehicles"`
	Constraints Constraints `json:"constraints,omitempty"`
}

// RouteLeg is one leg of an optimized route.
type RouteLeg struct {
	ShipmentID  string  `json:"shipment_id"`
	DistanceKM  float64 `json:"distance_km"`
	DurationMin float64 `json:"duration_min"`
	Sequence    int     `json:"sequence"`
}

// OptimizedRoute is one vehicle's planned sequence.
type OptimizedRoute struct {
	VehicleID string     `json:"vehicle_id"`
	Legs      []RouteLeg `json:"legs"`
	Geometry  string     `json:"geometry,omitempty"`
	TotalKM   float64    `json:"total_km"`
	TotalMin  float64    `json:"total_min"`
	// Cost is the truck cost breakdown (distance, toll, fuel, penalties) for
	// this route; nil for vehicles without a truck profile.
	Cost *RouteCost `json:"cost,omitempty"`
}

// OptimizationOutput is stored as result_json.
type OptimizationOutput struct {
	Routes       []OptimizedRoute `json:"routes"`
	TotalCost    float64          `json:"total_cost"`
	TotalKM      float64          `json:"total_km"`
	SolveTimeMS  int64            `json:"solve_time_ms"`
	ProviderName string           `json:"provider_name"`
	CreatedAt    time.Time        `json:"created_at"`
	// Cost aggregates truck cost across profiled routes; Warnings carries
	// unknown-restriction and unassigned-due-to-restriction messages.
	Cost     *RouteCost `json:"cost,omitempty"`
	Warnings []string   `json:"warnings,omitempty"`
}

// Validate checks input invariants before solving.
func (in OptimizationInput) Validate() error {
	if len(in.Shipments) == 0 {
		return ErrNoShipments
	}
	if len(in.Shipments) > 50 {
		return ErrTooManyShipments
	}
	if len(in.Vehicles) == 0 {
		return ErrNoVehicles
	}
	for i := range in.Vehicles {
		if in.Vehicles[i].Truck == nil {
			continue
		}
		if err := in.Vehicles[i].Truck.Validate(); err != nil {
			return fmt.Errorf("vehicle %s: %w", in.Vehicles[i].ID, err)
		}
	}
	for i := range in.Shipments {
		if err := in.Shipments[i].Access.Validate(); err != nil {
			return fmt.Errorf("shipment %s: %w", in.Shipments[i].ID, err)
		}
	}
	return nil
}
