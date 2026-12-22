package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	routeapp "transport-app/internal/route/application"
	"transport-app/internal/route/optimizer"
	"transport-app/internal/shared"
)

// OptimizePage renders the route optimization UI (Spec 18).
func (h *RouteHandlers) OptimizePage(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	tenantID := string(shared.TenantIDFromContext(r.Context()))

	vehs := routeapp.NewRouteOptimizationService(h.DB).VehiclesForOptimization(r.Context(), tenantID)

	h.renderPage(w, r, "route_optimize.html", PageData{
		Title: "Route Optimization",
		User:  session,
		Extra: map[string]interface{}{
			"RoutingProvider": h.Config.Routing.Provider,
			"Vehicles":        vehs,
		},
	})
}

// applyTruckSelection merges the optional vehicle-master lookup and class
// override into the request vehicles. A vehicle_id pins one vehicle (or the
// single vehicle when ids are omitted); a bare class is a fleet-wide default
// for vehicles that carry no profile yet.
func applyTruckSelection(in *optimizer.OptimizationInput, master *routeapp.OptimizationVehicle, class optimizer.VehicleClass) error {
	if master == nil && class == "" {
		return nil
	}
	if len(in.Vehicles) == 0 {
		return errors.New("vehicles with start coordinates are required to apply a truck profile")
	}
	profile := optimizer.TruckProfile{Class: class}
	if master != nil {
		profile = master.TruckProfile()
		if class != "" {
			profile.Class = class
		}
	}
	if err := profile.Validate(); err != nil {
		return err
	}
	if master == nil {
		for i := range in.Vehicles {
			if in.Vehicles[i].Truck == nil {
				p := profile
				in.Vehicles[i].Truck = &p
			}
		}
		return nil
	}
	for i := range in.Vehicles {
		if in.Vehicles[i].ID == master.ID {
			p := profile
			in.Vehicles[i].Truck = &p
			return nil
		}
	}
	if len(in.Vehicles) == 1 && in.Vehicles[0].ID == "" {
		p := profile
		in.Vehicles[0].Truck = &p
		in.Vehicles[0].ID = master.ID
		return nil
	}
	return fmt.Errorf("vehicle_id %q does not match any request vehicle", master.ID)
}
func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteJSON exposes writeJSON for vertical-slice presentation packages.
func WriteJSON(w http.ResponseWriter, status int, v interface{}) { writeJSON(w, status, v) }
