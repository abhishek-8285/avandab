package application

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"transport-app/internal/shared"
	"transport-app/internal/shared/ports"
	"transport-app/internal/vehicle/domain/aggregate"
	"transport-app/internal/vehicle/domain/assetops"
)

// AssetOpsService owns trailer coupling and machinery runtime operations. It
// reuses the vehicle master use cases for registry CRUD and the satellite
// repository for asset-class state.
type AssetOpsService struct {
	repo   assetops.Repository
	create *CreateVehicleUseCase
	update *UpdateVehicleUseCase
	del    *DeleteVehicleUseCase
	get    *GetVehicleUseCase
	idGen  ports.IDGenerator
	clock  ports.Clock
}

// NewAssetOpsService wires the asset-ops service.
func NewAssetOpsService(
	repo assetops.Repository,
	create *CreateVehicleUseCase,
	update *UpdateVehicleUseCase,
	del *DeleteVehicleUseCase,
	get *GetVehicleUseCase,
	idGen ports.IDGenerator,
	clock ports.Clock,
) *AssetOpsService {
	return &AssetOpsService{repo: repo, create: create, update: update, del: del, get: get, idGen: idGen, clock: clock}
}

// RegisterAssetCommand creates a vehicle master row and classifies it.
type RegisterAssetCommand struct {
	TenantID           shared.TenantID
	Class              assetops.AssetClass
	Subtype            string
	RegistrationNumber string
	VehicleNumber      string
	VehicleType        aggregate.VehicleType
	Capacity           int64
	FuelType           aggregate.FuelType
	InsuranceExpiry    time.Time
	FitnessExpiry      time.Time
	PermitExpiry       time.Time
	CurrentMileage     *float64
	Odometer           float64
}

// AssetDetail is a vehicle master row plus its asset-class profile.
type AssetDetail struct {
	Vehicle      VehicleResponseDTO
	AssetClass   assetops.AssetClass
	AssetSubtype string
	EngineHours  float64
}

func validateClass(class assetops.AssetClass, subtype string) error {
	if !assetops.ValidAssetClass(class) {
		return fmt.Errorf("invalid asset class %q (want prime_mover, trailer or machinery)", class)
	}
	if class == assetops.AssetClassMachinery {
		if subtype == "" {
			return fmt.Errorf("%w: subtype is required for machinery", assetops.ErrInvalidSubtype)
		}
		return assetops.GuardMachinery(class, subtype)
	}
	return nil
}

// RegisterAsset creates the vehicle and its asset-class satellite row.
func (s *AssetOpsService) RegisterAsset(ctx context.Context, cmd RegisterAssetCommand) (string, error) {
	if err := validateClass(cmd.Class, cmd.Subtype); err != nil {
		return "", err
	}
	id, err := s.create.Execute(ctx, CreateVehicleCommand{
		TenantID:           cmd.TenantID,
		RegistrationNumber: cmd.RegistrationNumber,
		VehicleNumber:      cmd.VehicleNumber,
		VehicleType:        cmd.VehicleType,
		Capacity:           cmd.Capacity,
		FuelType:           cmd.FuelType,
		InsuranceExpiry:    cmd.InsuranceExpiry,
		FitnessExpiry:      cmd.FitnessExpiry,
		PermitExpiry:       cmd.PermitExpiry,
		CurrentMileage:     cmd.CurrentMileage,
		Odometer:           cmd.Odometer,
	})
	if err != nil {
		return "", err
	}
	err = s.repo.UpsertProfile(ctx, assetops.Profile{
		VehicleID:    string(id),
		TenantID:     string(cmd.TenantID),
		AssetClass:   cmd.Class,
		AssetSubtype: cmd.Subtype,
	})
	if err != nil {
		// Best effort: never leave an unclassified half asset behind.
		_ = s.del.Execute(ctx, id, cmd.TenantID)
		return "", fmt.Errorf("classify asset: %w", err)
	}
	return string(id), nil
}

// ListAssets returns registry rows for one class.
func (s *AssetOpsService) ListAssets(ctx context.Context, tenantID shared.TenantID, class assetops.AssetClass, limit, offset int) ([]assetops.AssetSummary, int64, error) {
	if !assetops.ValidAssetClass(class) {
		return nil, 0, fmt.Errorf("invalid asset class %q", class)
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	return s.repo.ListByClass(ctx, string(tenantID), class, limit, offset)
}

// GetAsset loads a vehicle and requires it to belong to class.
func (s *AssetOpsService) GetAsset(ctx context.Context, tenantID shared.TenantID, class assetops.AssetClass, id string) (AssetDetail, error) {
	v, err := s.get.Execute(ctx, GetVehicleQuery{ID: aggregate.VehicleID(id), TenantID: tenantID})
	if err != nil {
		return AssetDetail{}, err
	}
	p, err := s.repo.GetProfile(ctx, string(tenantID), id)
	if err == sql.ErrNoRows {
		// Existing fleet rows default to prime mover at the app level; a
		// trailer/machinery request against them is a class mismatch, not 404.
		if class == assetops.AssetClassPrimeMover {
			return AssetDetail{Vehicle: v, AssetClass: assetops.AssetClassPrimeMover}, nil
		}
		return AssetDetail{}, fmt.Errorf("%w: asset_class=prime_mover", classErr(class))
	} else if err != nil {
		return AssetDetail{}, err
	}
	if p.AssetClass != class {
		return AssetDetail{}, fmt.Errorf("%w: asset_class=%s", classErr(class), p.AssetClass)
	}
	return AssetDetail{Vehicle: v, AssetClass: p.AssetClass, AssetSubtype: p.AssetSubtype, EngineHours: p.EngineHours}, nil
}

func classErr(class assetops.AssetClass) error {
	switch class {
	case assetops.AssetClassTrailer:
		return assetops.ErrNotTrailer
	case assetops.AssetClassMachinery:
		return assetops.ErrNotMachinery
	default:
		return assetops.ErrNotPrimeMover
	}
}

// UpdateAsset updates the vehicle master and, when subtype is non-nil, the
// asset-class satellite.
func (s *AssetOpsService) UpdateAsset(ctx context.Context, cmd UpdateVehicleCommand, class assetops.AssetClass, subtype *string) error {
	detail, err := s.GetAsset(ctx, cmd.TenantID, class, string(cmd.ID))
	if err != nil {
		return err
	}
	if subtype != nil {
		sub := *subtype
		if class == assetops.AssetClassMachinery {
			if err := assetops.GuardMachinery(class, sub); err != nil {
				return err
			}
		}
	}
	if err := s.update.Execute(ctx, cmd); err != nil {
		return err
	}
	if subtype != nil {
		return s.repo.UpsertProfile(ctx, assetops.Profile{
			VehicleID:    detail.Vehicle.ID,
			TenantID:     string(cmd.TenantID),
			AssetClass:   class,
			AssetSubtype: *subtype,
			EngineHours:  detail.EngineHours,
		})
	}
	return nil
}

// DeleteAsset removes a classified vehicle. Coupling history keeps the
// trailer row alive (FK history must not dangle).
func (s *AssetOpsService) DeleteAsset(ctx context.Context, tenantID shared.TenantID, class assetops.AssetClass, id string) error {
	if _, err := s.GetAsset(ctx, tenantID, class, id); err != nil {
		return err
	}
	if class == assetops.AssetClassTrailer {
		rows, err := s.repo.ListCouplings(ctx, string(tenantID), id, 1)
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			return assetops.ErrAssetInUse
		}
	}
	return s.del.Execute(ctx, aggregate.VehicleID(id), tenantID)
}

// CoupleTrailerCommand links a trailer to a prime mover.
type CoupleTrailerCommand struct {
	TenantID             shared.TenantID
	TrailerID            string
	PrimeMoverID         string
	PrimeMoverOdometerKM *float64
	TrailerOdometerKM    *float64
	Remarks              string
}

// CoupleTrailer creates the active coupling. The partial unique indexes are
// the last line of defence; the service checks first for friendly errors.
func (s *AssetOpsService) CoupleTrailer(ctx context.Context, cmd CoupleTrailerCommand) (assetops.Coupling, error) {
	if cmd.TrailerID == "" || cmd.PrimeMoverID == "" {
		return assetops.Coupling{}, errors.New("trailer_id and prime_mover_id are required")
	}
	if cmd.TrailerID == cmd.PrimeMoverID {
		return assetops.Coupling{}, assetops.ErrSameAsset
	}
	tenant := string(cmd.TenantID)

	// Tenant-scoped existence check first: cross-tenant ids must look missing.
	if _, err := s.repo.VehicleOdometer(ctx, tenant, cmd.TrailerID); err != nil {
		return assetops.Coupling{}, err
	}
	if _, err := s.repo.VehicleOdometer(ctx, tenant, cmd.PrimeMoverID); err != nil {
		return assetops.Coupling{}, err
	}

	trailerProfile, err := s.repo.GetProfile(ctx, tenant, cmd.TrailerID)
	if err == sql.ErrNoRows {
		return assetops.Coupling{}, assetops.ErrNotTrailer
	} else if err != nil {
		return assetops.Coupling{}, err
	}
	if err := assetops.GuardTrailer(trailerProfile.AssetClass); err != nil {
		return assetops.Coupling{}, err
	}
	// Missing profile on the tractor side means the app-level default.
	if p, err := s.repo.GetProfile(ctx, tenant, cmd.PrimeMoverID); err == nil {
		if err := assetops.GuardPrimeMover(p.AssetClass); err != nil {
			return assetops.Coupling{}, err
		}
	} else if err != sql.ErrNoRows {
		return assetops.Coupling{}, err
	}

	trailerActive, err := s.repo.ActiveCouplingByTrailer(ctx, tenant, cmd.TrailerID)
	if err != nil {
		return assetops.Coupling{}, err
	}
	if trailerActive != nil {
		return assetops.Coupling{}, fmt.Errorf("%w: trailer %s", assetops.ErrAlreadyCoupled, cmd.TrailerID)
	}
	tractorActive, err := s.repo.ActiveCouplingByTractor(ctx, tenant, cmd.PrimeMoverID)
	if err != nil {
		return assetops.Coupling{}, err
	}
	if tractorActive != nil {
		return assetops.Coupling{}, fmt.Errorf("%w: prime mover %s", assetops.ErrAlreadyCoupled, cmd.PrimeMoverID)
	}

	primeOdo := cmd.PrimeMoverOdometerKM
	if primeOdo == nil {
		v, err := s.repo.VehicleOdometer(ctx, tenant, cmd.PrimeMoverID)
		if err != nil {
			return assetops.Coupling{}, err
		}
		primeOdo = &v
	}
	trailerOdo := cmd.TrailerOdometerKM
	if trailerOdo == nil {
		v, err := s.repo.VehicleOdometer(ctx, tenant, cmd.TrailerID)
		if err != nil {
			return assetops.Coupling{}, err
		}
		trailerOdo = &v
	}
	if *primeOdo < 0 || *trailerOdo < 0 {
		return assetops.Coupling{}, assetops.ErrNegativeReading
	}

	c := assetops.Coupling{
		ID:                   s.idGen.GenerateUUID(),
		TenantID:             tenant,
		TrailerID:            cmd.TrailerID,
		PrimeMoverID:         cmd.PrimeMoverID,
		Status:               "coupled",
		CoupledAt:            s.clock.Now(),
		PrimeMoverOdometerKM: primeOdo,
		TrailerOdometerKM:    trailerOdo,
		Remarks:              cmd.Remarks,
	}
	if err := s.repo.InsertCoupling(ctx, c); err != nil {
		return assetops.Coupling{}, fmt.Errorf("couple trailer: %w", err)
	}
	return c, nil
}

// UncoupleTrailerCommand closes the active coupling and accumulates distance.
type UncoupleTrailerCommand struct {
	TenantID     shared.TenantID
	TrailerID    string
	PrimeMoverID string   // optional; must match the active coupling when set
	OdometerKM   *float64 // prime mover reading at uncouple; defaults to vehicles.odometer
}

// UncoupleTrailer returns the trailer's new odometer.
func (s *AssetOpsService) UncoupleTrailer(ctx context.Context, cmd UncoupleTrailerCommand) (float64, error) {
	tenant := string(cmd.TenantID)
	active, err := s.repo.ActiveCouplingByTrailer(ctx, tenant, cmd.TrailerID)
	if err != nil {
		return 0, err
	}
	if active == nil {
		return 0, assetops.ErrNotCoupled
	}
	if cmd.PrimeMoverID != "" && cmd.PrimeMoverID != active.PrimeMoverID {
		return 0, fmt.Errorf("%w: trailer is coupled to %s", assetops.ErrNotCoupled, active.PrimeMoverID)
	}

	tractorNow := cmd.OdometerKM
	if tractorNow == nil {
		v, err := s.repo.VehicleOdometer(ctx, tenant, active.PrimeMoverID)
		if err != nil {
			return 0, err
		}
		tractorNow = &v
	}
	trailerStart := 0.0
	if active.TrailerOdometerKM != nil {
		trailerStart = *active.TrailerOdometerKM
	}
	tractorStart := *tractorNow
	if active.PrimeMoverOdometerKM != nil {
		tractorStart = *active.PrimeMoverOdometerKM
	}

	newTrailerOdo, err := assetops.OdometerOnUncouple(trailerStart, tractorStart, *tractorNow)
	if err != nil {
		return 0, err
	}
	if err := s.repo.Uncouple(ctx, tenant, active.ID, s.clock.Now(), *tractorNow, newTrailerOdo); err != nil {
		return 0, err
	}
	return newTrailerOdo, nil
}

// AssetProfile returns the satellite row without a class guard. sql.ErrNoRows
// means the vehicle has no explicit classification yet.
func (s *AssetOpsService) AssetProfile(ctx context.Context, tenantID shared.TenantID, id string) (assetops.Profile, error) {
	return s.repo.GetProfile(ctx, string(tenantID), id)
}

// ActiveCoupling returns the trailer's current coupling, if any.
func (s *AssetOpsService) ActiveCoupling(ctx context.Context, tenantID shared.TenantID, trailerID string) (*assetops.Coupling, error) {
	return s.repo.ActiveCouplingByTrailer(ctx, string(tenantID), trailerID)
}

// ActiveSite returns the machinery's current site posting, if any.
func (s *AssetOpsService) ActiveSite(ctx context.Context, tenantID shared.TenantID, machineID string) (*assetops.SiteAssignment, error) {
	return s.repo.ActiveSite(ctx, string(tenantID), machineID)
}

// OpenSession returns the machinery's open engine session, if any.
func (s *AssetOpsService) OpenSession(ctx context.Context, tenantID shared.TenantID, machineID string) (*assetops.EngineSession, error) {
	return s.repo.OpenSession(ctx, string(tenantID), machineID)
}

// ListCouplings returns coupling history for a trailer.
func (s *AssetOpsService) ListCouplings(ctx context.Context, tenantID shared.TenantID, trailerID string, limit int) ([]assetops.Coupling, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	return s.repo.ListCouplings(ctx, string(tenantID), trailerID, limit)
}

// AssignSiteCommand posts a machine to a site/facility.
type AssignSiteCommand struct {
	TenantID   shared.TenantID
	MachineID  string
	FacilityID string
	SiteLabel  string
	Notes      string
	AssignedBy string
}

// AssignSite closes the previous posting and opens a new one atomically, so a
// machine always has at most one active site.
func (s *AssetOpsService) AssignSite(ctx context.Context, cmd AssignSiteCommand) (assetops.SiteAssignment, error) {
	detail, err := s.GetAsset(ctx, cmd.TenantID, assetops.AssetClassMachinery, cmd.MachineID)
	if err != nil {
		return assetops.SiteAssignment{}, err
	}
	if err := assetops.GuardMachinery(detail.AssetClass, detail.AssetSubtype); err != nil {
		return assetops.SiteAssignment{}, err
	}
	a := assetops.SiteAssignment{
		ID:         s.idGen.GenerateUUID(),
		TenantID:   string(cmd.TenantID),
		MachineID:  cmd.MachineID,
		FacilityID: cmd.FacilityID,
		SiteLabel:  cmd.SiteLabel,
		ActiveFrom: s.clock.Now(),
		AssignedBy: cmd.AssignedBy,
		Notes:      cmd.Notes,
	}
	if err := s.repo.AssignSite(ctx, a); err != nil {
		return assetops.SiteAssignment{}, err
	}
	return a, nil
}

// StartEngineSessionCommand opens a runtime session for a machine.
type StartEngineSessionCommand struct {
	TenantID   shared.TenantID
	MachineID  string
	DriverID   string
	FacilityID string
	Source     string
	At         time.Time
}

// StartEngineSession enforces one open session per machine.
func (s *AssetOpsService) StartEngineSession(ctx context.Context, cmd StartEngineSessionCommand) (assetops.EngineSession, error) {
	detail, err := s.GetAsset(ctx, cmd.TenantID, assetops.AssetClassMachinery, cmd.MachineID)
	if err != nil {
		return assetops.EngineSession{}, err
	}
	if err := assetops.GuardMachinery(detail.AssetClass, detail.AssetSubtype); err != nil {
		return assetops.EngineSession{}, err
	}
	open, err := s.repo.OpenSession(ctx, string(cmd.TenantID), cmd.MachineID)
	if err != nil {
		return assetops.EngineSession{}, err
	}
	if open != nil {
		return assetops.EngineSession{}, assetops.ErrSessionOpen
	}
	at := cmd.At
	if at.IsZero() {
		at = s.clock.Now()
	}
	source := cmd.Source
	if source == "" {
		source = "manual"
	}
	session := assetops.EngineSession{
		ID:         s.idGen.GenerateUUID(),
		TenantID:   string(cmd.TenantID),
		MachineID:  cmd.MachineID,
		DriverID:   cmd.DriverID,
		FacilityID: cmd.FacilityID,
		EngineOnAt: at,
		Source:     source,
	}
	if err := s.repo.InsertSession(ctx, session); err != nil {
		return assetops.EngineSession{}, err
	}
	return session, nil
}

// CloseEngineSessionCommand records the meter reading at engine off.
type CloseEngineSessionCommand struct {
	TenantID           shared.TenantID
	MachineID          string
	EngineHoursReading float64
	IdleHours          float64
	FuelConsumedLitres float64
	At                 time.Time
}

// MaintenanceDue is one hour-based plan projection.
type MaintenanceDue struct {
	PlanID       string
	PlanNumber   string
	ServiceType  string
	NextDueHours float64
	CurrentHours float64
	Due          bool
}

// EngineSessionResult reports the deltas booked on close.
type EngineSessionResult struct {
	EngineHoursDelta float64
	IdleHours        float64
	FuelLitres       float64
	EngineHoursMeter float64
	MaintenanceDue   []MaintenanceDue
}

// CloseEngineSession computes the hour delta from the machine meter, validates
// idle/fuel, books the session and updates the meter in one transaction.
func (s *AssetOpsService) CloseEngineSession(ctx context.Context, cmd CloseEngineSessionCommand) (EngineSessionResult, error) {
	detail, err := s.GetAsset(ctx, cmd.TenantID, assetops.AssetClassMachinery, cmd.MachineID)
	if err != nil {
		return EngineSessionResult{}, err
	}
	if err := assetops.GuardMachinery(detail.AssetClass, detail.AssetSubtype); err != nil {
		return EngineSessionResult{}, err
	}
	open, err := s.repo.OpenSession(ctx, string(cmd.TenantID), cmd.MachineID)
	if err != nil {
		return EngineSessionResult{}, err
	}
	if open == nil {
		return EngineSessionResult{}, assetops.ErrNoOpenSession
	}
	delta, err := assetops.EngineDelta(detail.EngineHours, cmd.EngineHoursReading)
	if err != nil {
		return EngineSessionResult{}, err
	}
	if err := assetops.ValidateSessionMetrics(delta, cmd.IdleHours, cmd.FuelConsumedLitres); err != nil {
		return EngineSessionResult{}, err
	}
	at := cmd.At
	if at.IsZero() {
		at = s.clock.Now()
	}
	if err := s.repo.CloseSession(ctx, string(cmd.TenantID), open.ID, cmd.MachineID, at, delta, cmd.IdleHours, cmd.FuelConsumedLitres, cmd.EngineHoursReading); err != nil {
		return EngineSessionResult{}, err
	}
	result := EngineSessionResult{
		EngineHoursDelta: delta,
		IdleHours:        cmd.IdleHours,
		FuelLitres:       cmd.FuelConsumedLitres,
		EngineHoursMeter: cmd.EngineHoursReading,
	}
	result.MaintenanceDue, err = s.MaintenanceDue(ctx, cmd.TenantID, cmd.MachineID, cmd.EngineHoursReading)
	if err != nil {
		return result, err
	}
	return result, nil
}

// SetEngineHours updates the machine meter (telemetry/manual) and re-projects
// hour-based maintenance. Regressions are rejected.
func (s *AssetOpsService) SetEngineHours(ctx context.Context, tenantID shared.TenantID, machineID string, reading float64) ([]MaintenanceDue, error) {
	detail, err := s.GetAsset(ctx, tenantID, assetops.AssetClassMachinery, machineID)
	if err != nil {
		return nil, err
	}
	if err := assetops.GuardMachinery(detail.AssetClass, detail.AssetSubtype); err != nil {
		return nil, err
	}
	if _, err := assetops.EngineDelta(detail.EngineHours, reading); err != nil {
		return nil, err
	}
	if err := s.repo.UpsertProfile(ctx, assetops.Profile{
		VehicleID:    machineID,
		TenantID:     string(tenantID),
		AssetClass:   detail.AssetClass,
		AssetSubtype: detail.AssetSubtype,
		EngineHours:  reading,
	}); err != nil {
		return nil, err
	}
	return s.MaintenanceDue(ctx, tenantID, machineID, reading)
}

// MaintenanceDue projects every active hour-based plan for a machine and
// persists the projected next due on the existing maintenance plan rows.
func (s *AssetOpsService) MaintenanceDue(ctx context.Context, tenantID shared.TenantID, machineID string, currentHours float64) ([]MaintenanceDue, error) {
	plans, err := s.repo.HourPlans(ctx, string(tenantID), machineID)
	if err != nil {
		return nil, err
	}
	out := make([]MaintenanceDue, 0, len(plans))
	for _, p := range plans {
		last := 0.0
		if p.LastScheduledHours != nil {
			last = *p.LastScheduledHours
		}
		next, due := assetops.NextHourDue(p.CycleIntervalHours, last, currentHours, p.CallHorizonPercent)
		if next > 0 {
			if err := s.repo.UpdatePlanNextDue(ctx, string(tenantID), p.ID, next); err != nil {
				return nil, err
			}
		}
		out = append(out, MaintenanceDue{
			PlanID: p.ID, PlanNumber: p.PlanNumber, ServiceType: p.ServiceType,
			NextDueHours: next, CurrentHours: currentHours, Due: due,
		})
	}
	return out, nil
}

// ListEngineSessions returns runtime history for a machine.
func (s *AssetOpsService) ListEngineSessions(ctx context.Context, tenantID shared.TenantID, machineID string, limit int) ([]assetops.EngineSession, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	return s.repo.ListSessions(ctx, string(tenantID), machineID, limit)
}
