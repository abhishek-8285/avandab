package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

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
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/", h.ListTrailers)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "create")).Post("/", h.CreateTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/{id}", h.GetTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Put("/{id}", h.UpdateTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "delete")).Delete("/{id}", h.DeleteTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/couple", h.CoupleTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "update")).Post("/{id}/uncouple", h.UncoupleTrailer)
		r.With(middleware.RequirePermission(h.authSrv, "vehicles", "read")).Get("/{id}/couplings", h.ListTrailerCouplings)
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

func (h *AssetOpsAPIHandler) ListTrailers(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	rows, total, err := h.svc.ListAssets(r.Context(), shared.TenantIDFromContext(r.Context()), assetops.AssetClassTrailer, limit, offset)
	if err != nil {
		writeAssetError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"trailers": rows, "total": total})
}

func (h *AssetOpsAPIHandler) CreateTrailer(w http.ResponseWriter, r *http.Request) {
	var req assetRegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	cmd, err := req.command(shared.TenantIDFromContext(r.Context()), assetops.AssetClassTrailer)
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

func (h *AssetOpsAPIHandler) GetTrailer(w http.ResponseWriter, r *http.Request) {
	detail, err := h.svc.GetAsset(r.Context(), shared.TenantIDFromContext(r.Context()), assetops.AssetClassTrailer, chi.URLParam(r, "id"))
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

func (h *AssetOpsAPIHandler) UpdateTrailer(w http.ResponseWriter, r *http.Request) {
	h.updateAsset(w, r, assetops.AssetClassTrailer)
}

func (h *AssetOpsAPIHandler) DeleteTrailer(w http.ResponseWriter, r *http.Request) {
	err := h.svc.DeleteAsset(r.Context(), shared.TenantIDFromContext(r.Context()), assetops.AssetClassTrailer, chi.URLParam(r, "id"))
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
