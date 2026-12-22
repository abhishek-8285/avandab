package lrdoc

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Service applies the document chain rules: numbering, inheritance from the
// previous document, aggregation and lifecycle guards. Persistence stays in
// Repository so handlers never see SQL.
type Service struct {
	repo Repository
	now  func() time.Time
}

// NewService builds the service.
func NewService(repo Repository) *Service {
	return &Service{repo: repo, now: time.Now}
}

// WithClock overrides the clock (tests).
func (s *Service) WithClock(now func() time.Time) *Service {
	s.now = now
	return s
}

// FinancialYear returns the Indian fiscal year label (Apr-Mar) for t.
func FinancialYear(t time.Time) string {
	y := t.Year()
	if t.Month() < time.April {
		y--
	}
	return fmt.Sprintf("%d-%02d", y, (y+1)%100)
}

func (s *Service) nextNumber(ctx context.Context, tenantID string, kind Kind) (string, error) {
	at := s.now()
	fy := FinancialYear(at)
	prefix := kind.Prefix() + "/" + fy + "/"
	n, err := s.repo.NextNumber(ctx, tenantID, string(kind), fy, prefix)
	if err != nil {
		return "", fmt.Errorf("allocate %s number: %w", kind, err)
	}
	return fmt.Sprintf("%s%04d", prefix, n), nil
}

func requireTenant(tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("%w: tenant is required", ErrInvalid)
	}
	return nil
}

func (s *Service) requireRelated(ctx context.Context, tenantID, entity, id string) error {
	if id == "" {
		return nil
	}
	ok, err := s.repo.RelatedExists(ctx, tenantID, entity, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s %s", ErrNotFound, entity, id)
	}
	return nil
}

// ── LR ─────────────────────────────────────────────────────────────────────

// CreateLR issues an LR. With BookingID set, blank fields inherit from the
// booking, its customer and pickup/drop facilities before validation.
func (s *Service) CreateLR(ctx context.Context, tenantID string, in CreateLRInput, createdBy string) (*LR, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	in.BookingID = strings.TrimSpace(in.BookingID)
	if in.BookingID != "" {
		snap, err := s.repo.BookingSnapshot(ctx, tenantID, in.BookingID)
		if err != nil {
			return nil, err
		}
		inheritLR(&in, snap)
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "vehicles", in.VehicleID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "drivers", in.DriverID); err != nil {
		return nil, err
	}
	number, err := s.nextNumber(ctx, tenantID, KindLR)
	if err != nil {
		return nil, err
	}
	lr := &LR{
		ID: uuid.NewString(), TenantID: tenantID, LRNumber: number,
		ConsignorName: in.ConsignorName, ConsignorGSTIN: in.ConsignorGSTIN, ConsignorAddress: in.ConsignorAddress,
		ConsigneeName: in.ConsigneeName, ConsigneeGSTIN: in.ConsigneeGSTIN, ConsigneeAddress: in.ConsigneeAddress,
		MaterialCode: in.MaterialCode, MaterialDescription: in.MaterialDescription,
		Packages: in.Packages, WeightKg: in.WeightKg, DeclaredValue: in.DeclaredValue,
		FreightAmount: in.FreightAmount, FreightPaidBy: in.FreightPaidBy,
		EWayBillNumber: in.EWayBillNumber, InvoiceNumber: in.InvoiceNumber,
		Status: LRStatusDraft, Remarks: in.Remarks, CreatedBy: createdBy,
	}
	if in.BookingID != "" {
		id := in.BookingID
		lr.BookingID = &id
	}
	if in.VehicleID != "" {
		id := in.VehicleID
		lr.VehicleID = &id
	}
	if in.DriverID != "" {
		id := in.DriverID
		lr.DriverID = &id
	}
	if err := s.repo.CreateLR(ctx, lr); err != nil {
		return nil, err
	}
	return s.repo.GetLR(ctx, tenantID, lr.ID)
}

// inheritLR fills blanks from the booking snapshot. Never overwrites input.
func inheritLR(in *CreateLRInput, b *BookingSnapshot) {
	if in.ConsignorName == "" {
		in.ConsignorName = b.CustomerName
	}
	if in.ConsignorGSTIN == "" {
		in.ConsignorGSTIN = b.CustomerGSTIN
	}
	if in.ConsignorAddress == "" {
		in.ConsignorAddress = b.CustomerAddress
	}
	if in.ConsigneeName == "" {
		in.ConsigneeName = b.ConsigneeName
	}
	if in.ConsigneeAddress == "" {
		in.ConsigneeAddress = b.RouteDest
	}
	if in.MaterialDescription == "" {
		if b.Notes != "" {
			in.MaterialDescription = b.Notes
		} else {
			in.MaterialDescription = "General cargo"
		}
	}
	if in.Packages == 0 {
		in.Packages = 1
	}
	if in.WeightKg == 0 {
		in.WeightKg = b.CargoWeight
	}
	if in.FreightAmount == 0 {
		in.FreightAmount = b.Price
	}
}

// GetLR returns one tenant-scoped LR (404 for another tenant's id).
func (s *Service) GetLR(ctx context.Context, tenantID, id string) (*LR, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	return s.repo.GetLR(ctx, tenantID, id)
}

// ListLRs lists LRs with filters.
func (s *Service) ListLRs(ctx context.Context, tenantID string, f Filter) ([]LR, int, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, 0, err
	}
	return s.repo.ListLRs(ctx, tenantID, f)
}

// LinkLRTrip attaches an LR to a trip (many-to-many both ways).
func (s *Service) LinkLRTrip(ctx context.Context, tenantID, lrID, tripID, userID string) error {
	if err := requireTenant(tenantID); err != nil {
		return err
	}
	if strings.TrimSpace(lrID) == "" || strings.TrimSpace(tripID) == "" {
		return fmt.Errorf("%w: lr_id and trip_id are required", ErrInvalid)
	}
	return s.repo.LinkLRTrip(ctx, tenantID, lrID, tripID, userID)
}

// ── Hire slip ──────────────────────────────────────────────────────────────

// CreateHireSlip issues a market-vehicle hire slip. TDS and balance are
// derived, never trusted from the client.
func (s *Service) CreateHireSlip(ctx context.Context, tenantID string, in CreateHireSlipInput, createdBy string) (*HireSlip, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "trips", in.TripID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "vehicles", in.VehicleID); err != nil {
		return nil, err
	}
	number, err := s.nextNumber(ctx, tenantID, KindHireSlip)
	if err != nil {
		return nil, err
	}
	tds, balance := HireBalance(in.HireRate, in.AdvanceAmount, in.TDSRate)
	h := &HireSlip{
		ID: uuid.NewString(), TenantID: tenantID, HireSlipNumber: number,
		BrokerName: in.BrokerName, BrokerGSTIN: in.BrokerGSTIN, BrokerContact: in.BrokerContact,
		HireRate: in.HireRate, AdvanceAmount: in.AdvanceAmount,
		TDSRate: in.TDSRate, TDSAmount: tds, BalanceAmount: balance,
		Status: HireStatusDraft, Remarks: in.Remarks, CreatedBy: createdBy,
	}
	if in.TripID != "" {
		id := in.TripID
		h.TripID = &id
	}
	if in.VehicleID != "" {
		id := in.VehicleID
		h.VehicleID = &id
	}
	if err := s.repo.CreateHireSlip(ctx, h); err != nil {
		return nil, err
	}
	return s.repo.GetHireSlip(ctx, tenantID, h.ID)
}

// GetHireSlip returns one tenant-scoped hire slip.
func (s *Service) GetHireSlip(ctx context.Context, tenantID, id string) (*HireSlip, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	return s.repo.GetHireSlip(ctx, tenantID, id)
}

// ListHireSlips lists hire slips with filters.
func (s *Service) ListHireSlips(ctx context.Context, tenantID string, f Filter) ([]HireSlip, int, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, 0, err
	}
	return s.repo.ListHireSlips(ctx, tenantID, f)
}

// ── Loading challan ────────────────────────────────────────────────────────

// CreateLoadingChallan aggregates ISSUED LRs onto one vehicle. Totals come
// from the LRs themselves, not the request.
func (s *Service) CreateLoadingChallan(ctx context.Context, tenantID string, in CreateLoadingChallanInput, createdBy string) (*LoadingChallan, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "trips", in.TripID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "vehicles", in.VehicleID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "drivers", in.DriverID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "facilities", in.FacilityID); err != nil {
		return nil, err
	}
	lrs, err := s.repo.GetLRsByIDs(ctx, tenantID, in.LRIDs)
	if err != nil {
		return nil, err
	}
	if len(lrs) != len(in.LRIDs) {
		return nil, fmt.Errorf("%w: one or more LRs not found for this tenant", ErrNotFound)
	}
	var packages int
	var weight float64
	for _, lr := range lrs {
		if lr.LoadingChallanID != nil {
			return nil, fmt.Errorf("%w: LR %s is already on a challan", ErrConflict, lr.LRNumber)
		}
		if lr.Status != LRStatusIssued {
			return nil, fmt.Errorf("%w: LR %s is %s, only ISSUED LRs can be loaded", ErrLifecycle, lr.LRNumber, lr.Status)
		}
		packages += lr.Packages
		weight += lr.WeightKg
	}
	number, err := s.nextNumber(ctx, tenantID, KindLoadingChallan)
	if err != nil {
		return nil, err
	}
	now := s.now()
	c := &LoadingChallan{
		ID: uuid.NewString(), TenantID: tenantID, ChallanNumber: number,
		LoadedAt: &now, HandedOverTo: in.HandedOverTo, ReceivedBy: in.ReceivedBy,
		TotalPackages: packages, TotalWeightKg: weight,
		Status: ChallanStatusLoaded, Remarks: in.Remarks, CreatedBy: createdBy,
	}
	if in.TripID != "" {
		id := in.TripID
		c.TripID = &id
	}
	if in.VehicleID != "" {
		id := in.VehicleID
		c.VehicleID = &id
	}
	if in.DriverID != "" {
		id := in.DriverID
		c.DriverID = &id
	}
	if in.FacilityID != "" {
		id := in.FacilityID
		c.FacilityID = &id
	}
	if err := s.repo.CreateLoadingChallan(ctx, c, in.LRIDs); err != nil {
		return nil, err
	}
	return s.repo.GetLoadingChallan(ctx, tenantID, c.ID)
}

// GetLoadingChallan returns one tenant-scoped challan with its LRs.
func (s *Service) GetLoadingChallan(ctx context.Context, tenantID, id string) (*LoadingChallan, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	return s.repo.GetLoadingChallan(ctx, tenantID, id)
}

// ListLoadingChallans lists challans with filters.
func (s *Service) ListLoadingChallans(ctx context.Context, tenantID string, f Filter) ([]LoadingChallan, int, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, 0, err
	}
	return s.repo.ListLoadingChallans(ctx, tenantID, f)
}

// HandoverChallan records the physical handover (LOADED -> HANDED_OVER).
func (s *Service) HandoverChallan(ctx context.Context, tenantID, id, handedOverTo, receivedBy string) (*LoadingChallan, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	c, err := s.repo.GetLoadingChallan(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if !CanTransition(KindLoadingChallan, c.Status, ChallanStatusHandedOver) {
		return nil, fmt.Errorf("%w: challan is %s", ErrLifecycle, c.Status)
	}
	return s.repo.HandoverChallan(ctx, tenantID, id, strings.TrimSpace(handedOverTo), strings.TrimSpace(receivedBy))
}

// ── Lorry arrival ─────────────────────────────────────────────────────────

// CreateArrival reports a vehicle at a branch/hub and starts detention.
// An open yard visit supplies the gate pass number when the caller omits it.
func (s *Service) CreateArrival(ctx context.Context, tenantID string, in CreateArrivalInput, createdBy string) (*LorryArrival, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "trips", in.TripID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "vehicles", in.VehicleID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "facilities", in.FacilityID); err != nil {
		return nil, err
	}
	if err := s.requireRelated(ctx, tenantID, "yard_visits", in.YardVisitID); err != nil {
		return nil, err
	}
	if in.TripID != "" && in.YardVisitID == "" {
		visit, err := s.repo.OpenYardVisitForTrip(ctx, tenantID, in.TripID)
		if err != nil {
			return nil, err
		}
		if visit != nil {
			in.YardVisitID = visit.VisitID
			if in.GatePassNumber == "" {
				in.GatePassNumber = visit.GatePassNumber
			}
			if in.FacilityID == "" {
				in.FacilityID = visit.FacilityID
			}
		}
	}
	number, err := s.nextNumber(ctx, tenantID, KindArrival)
	if err != nil {
		return nil, err
	}
	reported := s.now()
	if in.ReportedAt != nil {
		reported = *in.ReportedAt
	}
	if in.DetentionStartAt == nil {
		d := reported
		in.DetentionStartAt = &d
	}
	a := &LorryArrival{
		ID: uuid.NewString(), TenantID: tenantID, ArrivalNumber: number,
		GatePassNumber: in.GatePassNumber, ReportedAt: reported,
		DetentionStartAt: in.DetentionStartAt,
		ExpectedPackages: in.ExpectedPackages, ReceivedPackages: in.ReceivedPackages,
		ShortagePackages: Shortage(in.ExpectedPackages, in.ReceivedPackages),
		DamagedPackages:  in.DamagedPackages,
		Status:           ArrivalStatusReported, Remarks: in.Remarks, CreatedBy: createdBy,
	}
	if in.TripID != "" {
		id := in.TripID
		a.TripID = &id
	}
	if in.VehicleID != "" {
		id := in.VehicleID
		a.VehicleID = &id
	}
	if in.FacilityID != "" {
		id := in.FacilityID
		a.FacilityID = &id
	}
	if in.YardVisitID != "" {
		id := in.YardVisitID
		a.YardVisitID = &id
	}
	if err := s.repo.CreateArrival(ctx, a); err != nil {
		return nil, err
	}
	return s.repo.GetArrival(ctx, tenantID, a.ID)
}

// GetArrival returns one tenant-scoped arrival.
func (s *Service) GetArrival(ctx context.Context, tenantID, id string) (*LorryArrival, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	return s.repo.GetArrival(ctx, tenantID, id)
}

// ListArrivals lists arrivals with filters.
func (s *Service) ListArrivals(ctx context.Context, tenantID string, f Filter) ([]LorryArrival, int, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, 0, err
	}
	return s.repo.ListArrivals(ctx, tenantID, f)
}

// ── Lifecycle ─────────────────────────────────────────────────────────────

// Transition applies the lifecycle guard and persists the new status.
func (s *Service) Transition(ctx context.Context, tenantID string, kind Kind, id, to string) (string, error) {
	if err := requireTenant(tenantID); err != nil {
		return "", err
	}
	to = strings.ToUpper(strings.TrimSpace(to))
	if !ValidStatus(kind, to) {
		return "", fmt.Errorf("%w: unknown %s status %q", ErrInvalid, kind, to)
	}
	from, err := s.currentStatus(ctx, tenantID, kind, id)
	if err != nil {
		return "", err
	}
	// Handover carries its own metadata, so the generic status move cannot
	// fake a HANDED_OVER without handed_over_to/received_by.
	if kind == KindLoadingChallan && to == ChallanStatusHandedOver {
		return "", fmt.Errorf("%w: use the challan handover action", ErrLifecycle)
	}
	// An LR already loaded on a challan cannot be cancelled underneath it.
	if kind == KindLR && to == LRStatusCancelled {
		lr, err := s.repo.GetLR(ctx, tenantID, id)
		if err != nil {
			return "", err
		}
		if lr.LoadingChallanID != nil {
			return "", fmt.Errorf("%w: LR is attached to loading challan %s", ErrLifecycle, *lr.LoadingChallanID)
		}
	}
	if !CanTransition(kind, from, to) {
		return "", fmt.Errorf("%w: %s %s -> %s", ErrLifecycle, kind, from, to)
	}
	if err := s.repo.UpdateStatus(ctx, tenantID, kind, id, to); err != nil {
		return "", err
	}
	if kind == KindLoadingChallan && to == ChallanStatusCancelled {
		if err := s.repo.DetachChallanLRs(ctx, tenantID, id); err != nil {
			return "", err
		}
	}
	return to, nil
}

func (s *Service) currentStatus(ctx context.Context, tenantID string, kind Kind, id string) (string, error) {
	switch kind {
	case KindLR:
		d, err := s.repo.GetLR(ctx, tenantID, id)
		if err != nil {
			return "", err
		}
		return d.Status, nil
	case KindHireSlip:
		d, err := s.repo.GetHireSlip(ctx, tenantID, id)
		if err != nil {
			return "", err
		}
		return d.Status, nil
	case KindLoadingChallan:
		d, err := s.repo.GetLoadingChallan(ctx, tenantID, id)
		if err != nil {
			return "", err
		}
		return d.Status, nil
	case KindArrival:
		d, err := s.repo.GetArrival(ctx, tenantID, id)
		if err != nil {
			return "", err
		}
		return d.Status, nil
	}
	return "", fmt.Errorf("%w: unknown document type", ErrInvalid)
}
