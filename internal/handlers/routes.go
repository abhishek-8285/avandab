package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/domain"
	"transport-app/internal/middleware"
	routeapp "transport-app/internal/route/application"
	"transport-app/internal/route/optimizer"
	"transport-app/internal/shared"
)

// RouteHandlers handles route management.
type RouteHandlers struct {
	*App
}

func (h *RouteHandlers) Routes(r chi.Router) {
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "read")).Get("/", h.List)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "create")).Get("/new", h.New)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "create")).Post("/new", h.Create)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "read")).Get("/{id}", h.View)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "update")).Get("/{id}/edit", h.Edit)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "update")).Post("/{id}/edit", h.Update)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "delete")).Post("/{id}/delete", h.Delete)
	// Spec 18 Wave A — route optimization
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "read")).Get("/optimize", h.OptimizePage)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "create")).Post("/optimize/jobs", h.Optimize)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "read")).Get("/optimize/jobs", h.OptimizeJobs)
	r.With(middleware.ResourcePermission(h.AuthSrv, "routes", "read")).Get("/optimize/jobs/{jobID}", h.OptimizeJobStatus)
}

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

// OptimizeRequest is the API payload for POST /api/v1/routes/optimize and POST /routes/optimize/jobs
type OptimizeRequest struct {
	Shipments   []optimizer.Shipment  `json:"shipments"`
	Vehicles    []optimizer.Vehicle   `json:"vehicles"`
	Constraints optimizer.Constraints `json:"constraints,omitempty"`
	Provider    string                `json:"provider,omitempty"` // override ROUTING_PROVIDER
	// VehicleID loads class/axles/dimensions/hazmat from the tenant's vehicle
	// master (vehicle_truck_profiles) and applies them to that request vehicle.
	VehicleID string `json:"vehicle_id,omitempty"`
	// VehicleClass overrides the class: fleet-wide when no vehicle_id is set.
	VehicleClass optimizer.VehicleClass `json:"vehicle_class,omitempty"`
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

// Optimize handles POST /routes/optimize/jobs (web) and POST /api/v1/routes/optimize (API).
// It creates a pending job, solves synchronously (mock/OSRM fallback is fast), and returns 202 with job_id.
func (h *RouteHandlers) Optimize(w http.ResponseWriter, r *http.Request) {
	var req OptimizeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
		return
	}
	in := optimizer.OptimizationInput{
		Shipments:   req.Shipments,
		Vehicles:    req.Vehicles,
		Constraints: req.Constraints,
	}

	tenantID := string(shared.MustTenantID(r.Context()))
	svc := routeapp.NewRouteOptimizationService(h.DB)
	var master *routeapp.OptimizationVehicle
	if req.VehicleID != "" {
		veh, err := svc.VehicleForOptimization(r.Context(), tenantID, req.VehicleID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "vehicle not found"})
			return
		}
		master = &veh
	}
	if err := applyTruckSelection(&in, master, req.VehicleClass); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := in.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(in.Shipments) > 50 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "too many shipments: max 50"})
		return
	}

	user, _ := h.getUserFromContext(r)
	createdBy := ""
	if user != nil {
		createdBy = user.UserID
	}

	inputJSON, _ := json.Marshal(in)
	prov := req.Provider
	if prov == "" {
		prov = h.Config.Routing.Provider
	}
	if prov == "" {
		prov = "mock"
	}

	// Insert pending job, then solve synchronously (providers are fast).
	jobID, err := svc.CreateJob(r.Context(), tenantID, string(inputJSON), prov, createdBy)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create job"})
		return
	}

	// Solve synchronously — providers are fast (mock <10ms, OSRM <2s with fallback). Mark processing first.
	_ = svc.MarkProcessing(r.Context(), jobID)

	opt := optimizer.Get(prov)
	// If OSRM self-host URL configured, prefer it
	if prov == "osrm-selfhost" && h.Config.Routing.OSRMURL != "" {
		opt = &optimizer.OSRMClient{BaseURL: h.Config.Routing.OSRMURL}
	}
	result, solveErr := opt.Solve(r.Context(), in)
	if solveErr != nil {
		_ = svc.MarkFailed(r.Context(), jobID, solveErr.Error())
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": solveErr.Error(), "job_id": jobID})
		return
	}
	resJSON, _ := json.Marshal(result)
	_ = svc.MarkCompleted(r.Context(), jobID, string(resJSON))

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"job_id":   jobID,
		"status":   "completed",
		"provider": result.ProviderName,
		"result":   result,
	})
}

// OptimizeJobs lists recent jobs for current tenant (web fragment + JSON).
func (h *RouteHandlers) OptimizeJobs(w http.ResponseWriter, r *http.Request) {
	tenantID := string(shared.MustTenantID(r.Context()))
	jobs, err := routeapp.NewRouteOptimizationService(h.DB).RecentJobs(r.Context(), tenantID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "query failed"})
		return
	}
	if isDatastarRequest(r) {
		h.renderFragment(w, r, "route_optimize_jobs.html", map[string]interface{}{"Jobs": jobs})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"jobs": jobs})
}

// OptimizeJobStatus returns a single job (polling).
func (h *RouteHandlers) OptimizeJobStatus(w http.ResponseWriter, r *http.Request) {
	jobID := chi.URLParam(r, "jobID")
	tenantID := string(shared.MustTenantID(r.Context()))
	job, err := routeapp.NewRouteOptimizationService(h.DB).Job(r.Context(), jobID, tenantID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "job not found"})
		return
	}
	resp := map[string]interface{}{
		"id":         job.ID,
		"status":     job.Status,
		"provider":   job.Provider,
		"created_at": job.CreatedAt,
	}
	if job.ResultJSON.Valid && job.ResultJSON.String != "" {
		var res optimizer.OptimizationOutput
		_ = json.Unmarshal([]byte(job.ResultJSON.String), &res)
		resp["result"] = res
	}
	if job.ErrorMessage.Valid {
		resp["error"] = job.ErrorMessage.String
	}
	if job.CompletedAt.Valid {
		resp["completed_at"] = job.CompletedAt.String
	}
	writeJSON(w, http.StatusOK, resp)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteJSON exposes writeJSON for vertical-slice presentation packages.
func WriteJSON(w http.ResponseWriter, status int, v interface{}) { writeJSON(w, status, v) }

func (h *RouteHandlers) List(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	pp := parsePaginationParams(r)

	list, total, err := h.Services.Routes.ListRoutes(r.Context(), pp.Query, pp.Limit, pp.Offset)
	if err != nil {
		http.Error(w, "Failed to list routes", http.StatusInternalServerError)
		return
	}

	pd := newPaginationData(pp, total, "/routes")

	if isDatastarRequest(r) {
		h.renderFragment(w, r, "route_list_table.html", map[string]interface{}{
			"Routes":     list,
			"Pagination": pd,
			"Query":      pp.Query,
		})
		return
	}

	h.renderPage(w, r, "route_list.html", PageData{
		Title: "Routes",
		User:  session,
		Extra: map[string]interface{}{"Routes": list, "Pagination": pd, "Query": pp.Query},
	})
}

func (h *RouteHandlers) New(w http.ResponseWriter, r *http.Request) {
	session, _ := h.getUserFromContext(r)
	h.renderForm(w, r, "route_edit.html", PageData{Title: "New Route", User: session})
}

func (h *RouteHandlers) Create(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	req := h.parseRouteForm(r)

	_, err := h.Services.Routes.CreateRouteFull(r.Context(), req)
	if err != nil {
		session, _ := h.getUserFromContext(r)
		h.renderForm(w, r, "route_edit.html", PageData{Title: "New Route", User: session, FlashError: err.Error()})
		return
	}

	if isDatastarRequest(r) {
		w.Header().Set("Location", "/routes")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/routes", http.StatusSeeOther)
}

func (h *RouteHandlers) View(w http.ResponseWriter, r *http.Request) {
	id := domain.RouteID(chi.URLParam(r, "id"))
	route, err := h.Services.Routes.GetRoute(r.Context(), id)
	if err != nil {
		http.Error(w, "Route not found", http.StatusNotFound)
		return
	}
	session, _ := h.getUserFromContext(r)
	h.renderPage(w, r, "route_view.html", PageData{Title: "View Route", User: session, Extra: map[string]interface{}{"Route": route}})
}

func (h *RouteHandlers) Edit(w http.ResponseWriter, r *http.Request) {
	id := domain.RouteID(chi.URLParam(r, "id"))
	route, err := h.Services.Routes.GetRoute(r.Context(), id)
	if err != nil {
		http.Error(w, "Route not found", http.StatusNotFound)
		return
	}
	session, _ := h.getUserFromContext(r)
	h.renderForm(w, r, "route_edit.html", PageData{Title: "Edit Route", User: session, Extra: map[string]interface{}{"Route": route}})
}

func (h *RouteHandlers) Update(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	id := domain.RouteID(chi.URLParam(r, "id"))
	req := h.parseRouteForm(r)

	_, err := h.Services.Routes.UpdateRouteFull(r.Context(), id, domain.UpdateRouteRequest{
		Source:              req.Source,
		Destination:         req.Destination,
		Distance:            req.Distance,
		EstimatedHours:      req.EstimatedHours,
		StandardFare:        req.StandardFare,
		ReverseDistance:     req.ReverseDistance,
		ReverseStandardFare: req.ReverseStandardFare,
		Direction:           req.Direction,
		IsActive:            true,
		Remarks:             req.Remarks,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/routes/"+id.String(), http.StatusSeeOther)
}

func (h *RouteHandlers) parseRouteForm(r *http.Request) domain.CreateRouteRequest {
	distance, _ := strconv.ParseFloat(r.PostFormValue("distance"), 64)
	estHours, _ := strconv.ParseFloat(r.PostFormValue("estimated_hours"), 64)
	fare, _ := strconv.ParseFloat(r.PostFormValue("standard_fare"), 64)

	var revDist, revFare *float64
	if v := r.PostFormValue("reverse_distance"); v != "" {
		f, _ := strconv.ParseFloat(v, 64)
		revDist = &f
	}
	if v := r.PostFormValue("reverse_standard_fare"); v != "" {
		f, _ := strconv.ParseFloat(v, 64)
		revFare = &f
	}

	direction := r.PostFormValue("direction")
	if direction == "" {
		direction = "oneway"
	}

	return domain.CreateRouteRequest{
		Source:              r.PostFormValue("source"),
		Destination:         r.PostFormValue("destination"),
		Distance:            distance,
		EstimatedHours:      estHours,
		StandardFare:        fare,
		ReverseDistance:     revDist,
		ReverseStandardFare: revFare,
		Direction:           direction,
		Remarks:             r.PostFormValue("remarks"),
	}
}

func (h *RouteHandlers) Delete(w http.ResponseWriter, r *http.Request) {
	id := domain.RouteID(chi.URLParam(r, "id"))
	if err := h.Services.Routes.DeleteRoute(r.Context(), id); err != nil {
		http.Error(w, "Failed to delete route", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/routes", http.StatusSeeOther)
}
