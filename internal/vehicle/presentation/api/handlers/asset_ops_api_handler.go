package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"transport-app/internal/auth"
	"transport-app/internal/middleware"
	"transport-app/internal/shared"
	"transport-app/internal/vehicle/application"
	"transport-app/internal/vehicle/domain/aggregate"
	"transport-app/internal/vehicle/domain/assetops"
)

// AssetOpsAPIHandler exposes trailer and machinery operations. Registry CRUD
// reuses the vehicle use cases; coupling/runtime state lives in the 00217/00218
// satellites.
type AssetOpsAPIHandler struct {
	svc     *application.AssetOpsService
	authSrv auth.AuthorizationService
}

// NewAssetOpsAPIHandler constructs the handler.
func NewAssetOpsAPIHandler(svc *application.AssetOpsService, authSrv auth.AuthorizationService) *AssetOpsAPIHandler {
	return &AssetOpsAPIHandler{svc: svc, authSrv: authSrv}
}

// Register mounts trailer and machinery routes under the vehicles RBAC.
func (h *AssetOpsAPIHandler) Register(r chi.Router) {
	r.Route("/api/v1/trailers", func(r chi.Router) {
		h.registryRoutes(r, assetops.AssetClassTrailer, "trailers")
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/couple", h.CoupleTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/uncouple", h.UncoupleTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/{id}/couplings", h.ListTrailerCouplings)
	})
	r.Route("/api/v1/machinery", func(r chi.Router) {
		h.registryRoutes(r, assetops.AssetClassMachinery, "machinery")
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/site-assignment", h.AssignSite)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/{id}/site-assignment", h.GetActiveSite)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/engine-sessions/start", h.StartEngineSession)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/engine-sessions/close", h.CloseEngineSession)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/{id}/engine-sessions", h.ListEngineSessions)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/engine-hours", h.SetEngineHours)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/{id}/maintenance-due", h.MaintenanceDue)
	})
}

func (h *AssetOpsAPIHandler) registryRoutes(r chi.Router, class assetops.AssetClass, key string) {
	r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/", func(w http.ResponseWriter, req *http.Request) {
		h.listAssets(w, req, class, key)
	})
	r.With(middleware.RequirePermission(h.authSrv, "vehicles", "create")).Post("/", func(w http.ResponseWriter, req *http.Request) {
		h.createAsset(w, req, class)
	})
	r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/{id}", func(w http.ResponseWriter, req *http.Request) {
		h.getAsset(w, req, class)
	})
	r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Put("/{id}", func(w http.ResponseWriter, req *http.Request) {
		h.updateAsset(w, req, class)
	})
	r.With(middleware.RequirePermission(h.authSrv, "vehicles", "delete")).Delete("/{id}", func(w http.ResponseWriter, req *http.Request) {
		h.deleteAsset(w, req, class)
	})
}

// assetRegisterRequest is the vehicle-master subset needed to register an
// asset of a given class.
type assetRegisterRequest struct {
	RegistrationNumber string   `json:"registration_number"`
	VehicleNumber      string   `json:"vehicle_number"`
	VehicleType        string   `json:"vehicle_type"`
	Capacity           *int64   `json:"capacity"`
	FuelType           string   `json:"fuel_type"`
	InsuranceExpiry    string   `json:"insurance_expiry"`
	FitnessExpiry      string   `json:"fitness_expiry"`
	PermitExpiry       string   `json:"permit_expiry"`
	CurrentMileage     *float64 `json:"current_mileage"`
	Odometer           *float64 `json:"odometer"`
	AssetSubtype       string   `json:"asset_subtype"`
}

func (req assetRegisterRequest) command(tenant shared.TenantID, class assetops.AssetClass) (application.RegisterAssetCommand, error) {
	ins, err := parseAPIDate(req.InsuranceExpiry, "insurance_expiry")
	if err != nil {
		return application.RegisterAssetCommand{}, err
	}
	fit, err := parseAPIDate(req.FitnessExpiry, "fitness_expiry")
	if err != nil {
		return application.RegisterAssetCommand{}, err
	}
	per, err := parseAPIDate(req.PermitExpiry, "permit_expiry")
	if err != nil {
		return application.RegisterAssetCommand{}, err
	}
	capacity := int64(0)
	if req.Capacity != nil {
		capacity = *req.Capacity
	}
	odo := 0.0
	if req.Odometer != nil {
		odo = *req.Odometer
	}
	return application.RegisterAssetCommand{
		TenantID:           tenant,
		Class:              class,
		Subtype:            req.AssetSubtype,
		RegistrationNumber: req.RegistrationNumber,
		VehicleNumber:      req.VehicleNumber,
		VehicleType:        aggregate.VehicleType(req.VehicleType),
		Capacity:           capacity,
		FuelType:           aggregate.FuelType(req.FuelType),
		InsuranceExpiry:    ins,
		FitnessExpiry:      fit,
		PermitExpiry:       per,
		CurrentMileage:     req.CurrentMileage,
		Odometer:           odo,
	}, nil
}

// writeAssetError maps domain/sql errors to HTTP without leaking cross-tenant
// existence: a scoped miss is always 404.
func writeAssetError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeAPIError(w, http.StatusNotFound, "asset not found")
	case errors.Is(err, assetops.ErrNotTrailer), errors.Is(err, assetops.ErrNotMachinery),
		errors.Is(err, assetops.ErrNotPrimeMover), errors.Is(err, assetops.ErrInvalidSubtype):
		writeAPIError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, assetops.ErrSameAsset), errors.Is(err, assetops.ErrNegativeReading),
		errors.Is(err, assetops.ErrOdometerReversed), errors.Is(err, assetops.ErrHoursReversed),
		errors.Is(err, assetops.ErrIdleExceedsHours):
		writeAPIError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, assetops.ErrAlreadyCoupled), errors.Is(err, assetops.ErrNotCoupled),
		errors.Is(err, assetops.ErrSessionOpen), errors.Is(err, assetops.ErrNoOpenSession),
		errors.Is(err, assetops.ErrAssetInUse), errors.Is(err, assetops.ErrSiteActive):
		writeAPIError(w, http.StatusConflict, err.Error())
	default:
		writeAPIError(w, http.StatusInternalServerError, "asset operation failed")
	}
}

func (h *AssetOpsAPIHandler) listAssets(w http.ResponseWriter, r *http.Request, class assetops.AssetClass, key string) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	rows, total, err := h.svc.ListAssets(r.Context(), shared.TenantIDFromContext(r.Context()), class, limit, offset)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{key: rows, "total": total})
}

func (h *AssetOpsAPIHandler) createAsset(w http.ResponseWriter, r *http.Request, class assetops.AssetClass) {
	var req assetRegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	cmd, err := req.command(shared.TenantIDFromContext(r.Context()), class)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := h.svc.RegisterAsset(r.Context(), cmd)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (h *AssetOpsAPIHandler) getAsset(w http.ResponseWriter, r *http.Request, class assetops.AssetClass) {
	detail, err := h.svc.GetAsset(r.Context(), shared.TenantIDFromContext(r.Context()), class, chi.URLParam(r, "id"))
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// assetUpdateRequest is the mutable subset of the registry row.
type assetUpdateRequest struct {
	RegistrationNumber string   `json:"registration_number"`
	VehicleNumber      string   `json:"vehicle_number"`
	Status             string   `json:"status"`
	CurrentMileage     *float64 `json:"current_mileage"`
	Odometer           *float64 `json:"odometer"`
	AssetSubtype       *string  `json:"asset_subtype"`
}

func (h *AssetOpsAPIHandler) updateAsset(w http.ResponseWriter, r *http.Request, class assetops.AssetClass) {
	var req assetUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	tenant := shared.TenantIDFromContext(r.Context())
	id := chi.URLParam(r, "id")
	detail, err := h.svc.GetAsset(r.Context(), tenant, class, id)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	v := detail.Vehicle
	reg, num, status := v.RegistrationNumber, v.VehicleNumber, v.Status
	if req.RegistrationNumber != "" {
		reg = req.RegistrationNumber
	}
	if req.VehicleNumber != "" {
		num = req.VehicleNumber
	}
	if req.Status != "" {
		status = req.Status
	}
	mileage := v.CurrentMileage
	if req.CurrentMileage != nil {
		mileage = req.CurrentMileage
	}
	odo := v.Odometer
	if req.Odometer != nil {
		odo = *req.Odometer
	}
	err = h.svc.UpdateAsset(r.Context(), application.UpdateVehicleCommand{
		ID:                 aggregate.VehicleID(id),
		TenantID:           tenant,
		RegistrationNumber: reg,
		VehicleNumber:      num,
		VehicleType:        aggregate.VehicleType(v.VehicleType),
		Capacity:           v.Capacity,
		FuelType:           aggregate.FuelType(v.FuelType),
		InsuranceExpiry:    v.InsuranceExpiry,
		FitnessExpiry:      v.FitnessExpiry,
		PermitExpiry:       v.PermitExpiry,
		Status:             aggregate.VehicleStatus(status),
		CurrentMileage:     mileage,
		StandardKmpl:       v.StandardKmpl,
		Blocked:            v.Blocked || aggregate.VehicleStatus(status) == aggregate.VehicleBlocked,
		BlockedReason:      v.BlockedReason,
		RCExpiry:           v.RCExpiry,
		PUCExpiry:          v.PUCExpiry,
		Odometer:           odo,
		Profile:            v.Profile,
	}, class, req.AssetSubtype)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

func (h *AssetOpsAPIHandler) deleteAsset(w http.ResponseWriter, r *http.Request, class assetops.AssetClass) {
	err := h.svc.DeleteAsset(r.Context(), shared.TenantIDFromContext(r.Context()), class, chi.URLParam(r, "id"))
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *AssetOpsAPIHandler) CoupleTrailer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PrimeMoverID         string   `json:"prime_mover_id"`
		PrimeMoverOdometerKM *float64 `json:"prime_mover_odometer_km"`
		TrailerOdometerKM    *float64 `json:"trailer_odometer_km"`
		Remarks              string   `json:"remarks"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	c, err := h.svc.CoupleTrailer(r.Context(), application.CoupleTrailerCommand{
		TenantID:             shared.TenantIDFromContext(r.Context()),
		TrailerID:            chi.URLParam(r, "id"),
		PrimeMoverID:         req.PrimeMoverID,
		PrimeMoverOdometerKM: req.PrimeMoverOdometerKM,
		TrailerOdometerKM:    req.TrailerOdometerKM,
		Remarks:              req.Remarks,
	})
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (h *AssetOpsAPIHandler) UncoupleTrailer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PrimeMoverID string   `json:"prime_mover_id"`
		OdometerKM   *float64 `json:"odometer_km"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	odo, err := h.svc.UncoupleTrailer(r.Context(), application.UncoupleTrailerCommand{
		TenantID:     shared.TenantIDFromContext(r.Context()),
		TrailerID:    chi.URLParam(r, "id"),
		PrimeMoverID: req.PrimeMoverID,
		OdometerKM:   req.OdometerKM,
	})
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]float64{"trailer_odometer_km": odo})
}

func (h *AssetOpsAPIHandler) ListTrailerCouplings(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := h.svc.ListCouplings(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"), limit)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *AssetOpsAPIHandler) AssignSite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FacilityID string `json:"facility_id"`
		SiteLabel  string `json:"site_label"`
		Notes      string `json:"notes"`
		AssignedBy string `json:"assigned_by"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	a, err := h.svc.AssignSite(r.Context(), application.AssignSiteCommand{
		TenantID:   shared.TenantIDFromContext(r.Context()),
		MachineID:  chi.URLParam(r, "id"),
		FacilityID: req.FacilityID,
		SiteLabel:  req.SiteLabel,
		Notes:      req.Notes,
		AssignedBy: req.AssignedBy,
	})
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

func (h *AssetOpsAPIHandler) GetActiveSite(w http.ResponseWriter, r *http.Request) {
	a, err := h.svc.ActiveSite(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"))
	if err != nil {
		writeAssetError(w, err)
		return
	}
	if a == nil {
		writeAPIError(w, http.StatusNotFound, "no active site assignment")
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (h *AssetOpsAPIHandler) StartEngineSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DriverID   string `json:"driver_id"`
		FacilityID string `json:"facility_id"`
		Source     string `json:"source"`
		EngineOnAt string `json:"engine_on_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	var at time.Time
	if req.EngineOnAt != "" {
		t, err := time.Parse(time.RFC3339, req.EngineOnAt)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "engine_on_at must be RFC3339")
			return
		}
		at = t
	}
	s, err := h.svc.StartEngineSession(r.Context(), application.StartEngineSessionCommand{
		TenantID:   shared.TenantIDFromContext(r.Context()),
		MachineID:  chi.URLParam(r, "id"),
		DriverID:   req.DriverID,
		FacilityID: req.FacilityID,
		Source:     req.Source,
		At:         at,
	})
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, s)
}

func (h *AssetOpsAPIHandler) CloseEngineSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EngineHoursReading float64 `json:"engine_hours_reading"`
		IdleHours          float64 `json:"idle_hours"`
		FuelConsumedLitres float64 `json:"fuel_consumed_litres"`
		EngineOffAt        string  `json:"engine_off_at"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	var at time.Time
	if req.EngineOffAt != "" {
		t, err := time.Parse(time.RFC3339, req.EngineOffAt)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "engine_off_at must be RFC3339")
			return
		}
		at = t
	}
	res, err := h.svc.CloseEngineSession(r.Context(), application.CloseEngineSessionCommand{
		TenantID:           shared.TenantIDFromContext(r.Context()),
		MachineID:          chi.URLParam(r, "id"),
		EngineHoursReading: req.EngineHoursReading,
		IdleHours:          req.IdleHours,
		FuelConsumedLitres: req.FuelConsumedLitres,
		At:                 at,
	})
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *AssetOpsAPIHandler) ListEngineSessions(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := h.svc.ListEngineSessions(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"), limit)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *AssetOpsAPIHandler) SetEngineHours(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EngineHours float64 `json:"engine_hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	due, err := h.svc.SetEngineHours(r.Context(), shared.TenantIDFromContext(r.Context()), chi.URLParam(r, "id"), req.EngineHours)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"engine_hours": req.EngineHours, "maintenance_due": due})
}

func (h *AssetOpsAPIHandler) MaintenanceDue(w http.ResponseWriter, r *http.Request) {
	tenant := shared.TenantIDFromContext(r.Context())
	id := chi.URLParam(r, "id")
	hours, err := strconv.ParseFloat(r.URL.Query().Get("hours"), 64)
	if err != nil || r.URL.Query().Get("hours") == "" {
		p, perr := h.svc.AssetProfile(r.Context(), tenant, id)
		if perr != nil {
			writeAssetError(w, perr)
			return
		}
		hours = p.EngineHours
	}
	due, err := h.svc.MaintenanceDue(r.Context(), tenant, id, hours)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"engine_hours": hours, "plans": due})
}
