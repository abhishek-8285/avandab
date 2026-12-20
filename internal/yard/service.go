package yard

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"transport-app/internal/shared/ports"
)

// Service is the yard application layer. It enforces the invariants the
// migration's indexes and CHECKs protect, returning named errors instead of
// raw constraint failures, and keeps the append-only gate ledger in step with
// visit transitions.
type Service struct {
	repo *Repository
	ids  ports.IDGenerator
	now  func() time.Time
}

// NewService wires the store and an id generator.
func NewService(repo *Repository, ids ports.IDGenerator) *Service {
	return &Service{repo: repo, ids: ids, now: func() time.Time { return time.Now().UTC() }}
}

func (s *Service) newID(prefix string) string { return prefix + s.ids.GenerateUUID() }

func requireTenant(tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("%w: tenant is required", ErrInvalid)
	}
	return nil
}

func (s *Service) requireRef(ctx context.Context, tenantID, kind, id string) error {
	ok, err := s.repo.RefExists(ctx, tenantID, kind, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s %q", ErrNotFound, kind, id)
	}
	return nil
}

func (s *Service) userPtr(userID string) *string { return Ptr(userID) }

// ── slot master ────────────────────────────────────────────────────────────

// CreateSlot registers a slot at a facility of the tenant.
func (s *Service) CreateSlot(ctx context.Context, tenantID string, in SlotInput) (*Slot, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	if err := s.requireRef(ctx, tenantID, "facility", in.FacilityID); err != nil {
		return nil, err
	}
	now := s.now()
	slot := &Slot{
		ID:                 s.newID("ys-"),
		TenantID:           tenantID,
		FacilityID:         in.FacilityID,
		SlotCode:           in.SlotCode,
		Zone:               in.Zone,
		SlotType:           in.SlotType,
		Status:             in.Status,
		MaxVehicleLengthMM: in.MaxVehicleLengthMM,
		Notes:              in.Notes,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := s.repo.CreateSlot(ctx, slot); err != nil {
		return nil, err
	}
	return slot, nil
}

// UpdateSlot edits a slot's code, zone, type, status, length limit and notes.
func (s *Service) UpdateSlot(ctx context.Context, tenantID, id string, in SlotUpdate) (*Slot, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	slot, err := s.repo.GetSlot(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	slot.SlotCode = in.SlotCode
	slot.Zone = in.Zone
	slot.SlotType = in.SlotType
	slot.Status = in.Status
	slot.MaxVehicleLengthMM = in.MaxVehicleLengthMM
	slot.Notes = in.Notes
	slot.UpdatedAt = s.now()
	ok, err := s.repo.UpdateSlot(ctx, slot)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	return slot, nil
}

// SetSlotStatus flips a slot between AVAILABLE, BLOCKED and MAINTENANCE while
// keeping its other attributes.
func (s *Service) SetSlotStatus(ctx context.Context, tenantID, id, status string) (*Slot, error) {
	status = strings.ToUpper(strings.TrimSpace(status))
	if !IsValidSlotStatus(status) {
		return nil, fmt.Errorf("%w: unknown slot status %q", ErrInvalid, status)
	}
	slot, err := s.repo.GetSlot(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	slot.Status = status
	slot.UpdatedAt = s.now()
	ok, err := s.repo.UpdateSlot(ctx, slot)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	return slot, nil
}

// DeleteSlot removes a slot only when it was never assigned; history is kept
// by refusing the delete (block the slot instead).
func (s *Service) DeleteSlot(ctx context.Context, tenantID, id string) error {
	if err := requireTenant(tenantID); err != nil {
		return err
	}
	if _, err := s.repo.GetSlot(ctx, tenantID, id); err != nil {
		return err
	}
	n, err := s.repo.CountSlotAssignments(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: slot has assignment history, set status BLOCKED instead", ErrSlotInUse)
	}
	ok, err := s.repo.DeleteSlot(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// GetSlot is tenant-scoped; another tenant's id is ErrNotFound.
func (s *Service) GetSlot(ctx context.Context, tenantID, id string) (*Slot, error) {
	return s.repo.GetSlot(ctx, tenantID, id)
}

// ListSlots lists the tenant's slots.
func (s *Service) ListSlots(ctx context.Context, tenantID string, f SlotFilter) ([]Slot, error) {
	return s.repo.ListSlots(ctx, tenantID, f)
}

// ── gate operations ────────────────────────────────────────────────────────

// GateIn opens a visit and appends the ENTRY event. A vehicle can only have
// one open visit (partial unique index), enforced again under a race.
func (s *Service) GateIn(ctx context.Context, tenantID, userID string, in GateInInput) (*Visit, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	if err := s.requireRef(ctx, tenantID, "facility", in.FacilityID); err != nil {
		return nil, err
	}
	if err := s.requireRef(ctx, tenantID, "vehicle", in.VehicleID); err != nil {
		return nil, err
	}
	for _, ref := range []struct{ kind, id string }{
		{"driver", in.DriverID}, {"trip", in.TripID}, {"booking", in.BookingID},
	} {
		if ref.id == "" {
			continue
		}
		if err := s.requireRef(ctx, tenantID, ref.kind, ref.id); err != nil {
			return nil, err
		}
	}

	open, err := s.repo.GetOpenVisitByVehicle(ctx, tenantID, in.VehicleID)
	if err != nil {
		return nil, err
	}
	if open != nil {
		return nil, fmt.Errorf("%w: vehicle is in visit %s", ErrVehicleAlreadyInYard, open.ID)
	}

	now := s.now()
	visit := &Visit{
		ID:             s.newID("yv-"),
		TenantID:       tenantID,
		FacilityID:     in.FacilityID,
		VehicleID:      in.VehicleID,
		DriverID:       Ptr(in.DriverID),
		TripID:         Ptr(in.TripID),
		BookingID:      Ptr(in.BookingID),
		Purpose:        in.Purpose,
		Status:         VisitStatusOpen,
		GatePassNumber: in.GatePassNumber,
		EnteredAt:      now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	event := &GateEvent{
		ID:             s.newID("yge-"),
		TenantID:       tenantID,
		FacilityID:     in.FacilityID,
		VisitID:        &visit.ID,
		VehicleID:      &visit.VehicleID,
		DriverID:       visit.DriverID,
		EventType:      GateEventEntry,
		GateCode:       in.GateCode,
		GatePassNumber: in.GatePassNumber,
		OccurredAt:     now,
		RecordedBy:     s.userPtr(userID),
		Notes:          in.Notes,
		CreatedAt:      now,
	}
	if err := s.repo.CreateVisitWithEvent(ctx, visit, event); err != nil {
		return nil, err
	}
	return visit, nil
}

// GateOut closes an open visit, frees its slot and appends the EXIT event.
// The returned visit carries the computed turnaround minutes.
func (s *Service) GateOut(ctx context.Context, tenantID, userID, visitID, gateCode, notes string) (*Visit, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	visit, err := s.repo.GetVisit(ctx, tenantID, visitID)
	if err != nil {
		return nil, err
	}
	if visit.Status != VisitStatusOpen {
		return nil, fmt.Errorf("%w: visit is %s", ErrVisitNotOpen, visit.Status)
	}
	now := s.now()
	event := &GateEvent{
		ID:             s.newID("yge-"),
		TenantID:       tenantID,
		FacilityID:     visit.FacilityID,
		VisitID:        &visit.ID,
		VehicleID:      &visit.VehicleID,
		DriverID:       visit.DriverID,
		EventType:      GateEventExit,
		GateCode:       strings.TrimSpace(gateCode),
		GatePassNumber: visit.GatePassNumber,
		OccurredAt:     now,
		RecordedBy:     s.userPtr(userID),
		Notes:          strings.TrimSpace(notes),
		CreatedAt:      now,
	}
	ok, err := s.repo.CloseVisitWithEvent(ctx, tenantID, visitID, now, event)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrVisitNotOpen
	}
	return s.repo.GetVisit(ctx, tenantID, visitID)
}

// GetVisit is tenant-scoped; another tenant's id is ErrNotFound.
func (s *Service) GetVisit(ctx context.Context, tenantID, id string) (*Visit, error) {
	return s.repo.GetVisit(ctx, tenantID, id)
}

// ListVisits lists gate visits newest first.
func (s *Service) ListVisits(ctx context.Context, tenantID string, f VisitFilter) ([]Visit, error) {
	return s.repo.ListVisits(ctx, tenantID, f)
}

// ── slot occupancy ─────────────────────────────────────────────────────────

// AssignSlot parks an OPEN visit's vehicle in an AVAILABLE slot. One occupant
// per slot and one slot per vehicle are checked here and enforced by the
// partial unique indexes under a race.
func (s *Service) AssignSlot(ctx context.Context, tenantID, userID, slotID, visitID string) (*SlotAssignment, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	slot, err := s.repo.GetSlot(ctx, tenantID, slotID)
	if err != nil {
		return nil, err
	}
	visit, err := s.repo.GetVisit(ctx, tenantID, visitID)
	if err != nil {
		return nil, err
	}
	if visit.Status != VisitStatusOpen {
		return nil, fmt.Errorf("%w: visit is %s", ErrVisitNotOpen, visit.Status)
	}
	if slot.FacilityID != visit.FacilityID {
		return nil, fmt.Errorf("%w: slot and visit belong to different facilities", ErrInvalid)
	}
	if slot.Status != SlotStatusAvailable {
		return nil, fmt.Errorf("%w: slot is %s", ErrSlotNotAvailable, slot.Status)
	}
	bySlot, err := s.repo.GetLiveAssignmentBySlot(ctx, tenantID, slotID)
	if err != nil {
		return nil, err
	}
	if bySlot != nil {
		return nil, fmt.Errorf("%w: slot %s", ErrSlotOccupied, slot.SlotCode)
	}
	byVehicle, err := s.repo.GetLiveAssignmentByVehicle(ctx, tenantID, visit.VehicleID)
	if err != nil {
		return nil, err
	}
	if byVehicle != nil {
		return nil, fmt.Errorf("%w: vehicle already occupies slot %s", ErrVehicleHasSlot, byVehicle.SlotID)
	}

	now := s.now()
	a := &SlotAssignment{
		ID:         s.newID("ysa-"),
		TenantID:   tenantID,
		SlotID:     slotID,
		VisitID:    &visit.ID,
		VehicleID:  visit.VehicleID,
		AssignedAt: now,
		AssignedBy: s.userPtr(userID),
		CreatedAt:  now,
	}
	if err := s.repo.CreateAssignment(ctx, a); err != nil {
		return nil, err
	}
	return a, nil
}

// ReleaseSlot frees a live assignment (idempotent for an already released one).
func (s *Service) ReleaseSlot(ctx context.Context, tenantID, assignmentID string) (*SlotAssignment, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	a, err := s.repo.GetAssignment(ctx, tenantID, assignmentID)
	if err != nil {
		return nil, err
	}
	if a.ReleasedAt != nil {
		return a, nil
	}
	now := s.now()
	ok, err := s.repo.ReleaseAssignment(ctx, tenantID, assignmentID, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	a.ReleasedAt = &now
	return a, nil
}

// ── weighbridge ────────────────────────────────────────────────────────────

func (s *Service) resolveWeights(in WeighTicketInput) (gross, tare, net, tolerance float64, err error) {
	if in.GrossWeightKg == nil {
		return 0, 0, 0, 0, fmt.Errorf("%w: gross_weight_kg is required", ErrInvalid)
	}
	gross = *in.GrossWeightKg
	if in.TareWeightKg != nil {
		tare = *in.TareWeightKg
	}
	if in.ToleranceKg != nil {
		tolerance = *in.ToleranceKg
	}
	net = gross - tare
	if in.NetWeightKg != nil {
		net = *in.NetWeightKg
	}
	return gross, tare, net, tolerance, validateWeights(gross, tare, net, tolerance)
}

// CreateWeighTicket captures a weighing. Net defaults to gross-tare and the
// tolerance CHECK is applied before insert.
func (s *Service) CreateWeighTicket(ctx context.Context, tenantID, userID string, in WeighTicketInput) (*WeighTicket, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	gross, tare, net, tolerance, err := s.resolveWeights(in)
	if err != nil {
		return nil, err
	}
	for _, ref := range []struct{ kind, id string }{
		{"facility", strings.TrimSpace(in.FacilityID)},
		{"visit", strings.TrimSpace(in.VisitID)},
		{"vehicle", strings.TrimSpace(in.VehicleID)},
		{"trip", strings.TrimSpace(in.TripID)},
	} {
		if ref.id == "" {
			continue
		}
		if err := s.requireRef(ctx, tenantID, ref.kind, ref.id); err != nil {
			return nil, err
		}
	}
	uom := strings.ToUpper(strings.TrimSpace(in.UOM))
	if uom == "" {
		uom = UOMKG
	}
	if !IsValidUOM(uom) {
		return nil, fmt.Errorf("%w: unknown uom %q", ErrInvalid, uom)
	}
	externalRef := strings.TrimSpace(in.ExternalRef)
	if externalRef != "" {
		existing, err := s.repo.GetWeighTicketByExternalRef(ctx, tenantID, externalRef)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return nil, fmt.Errorf("%w: external_ref %q already imported as %s", ErrConflict, externalRef, existing.TicketNumber)
		}
	}
	ticketNumber := strings.TrimSpace(in.TicketNumber)
	if ticketNumber == "" {
		ticketNumber = "WT-" + strings.ToUpper(strings.ReplaceAll(s.ids.GenerateUUID(), "-", ""))[:12]
	}
	now := s.now()
	t := &WeighTicket{
		ID:            s.newID("ywt-"),
		TenantID:      tenantID,
		FacilityID:    Ptr(in.FacilityID),
		VisitID:       Ptr(in.VisitID),
		VehicleID:     Ptr(in.VehicleID),
		TripID:        Ptr(in.TripID),
		TicketNumber:  ticketNumber,
		ExternalRef:   Ptr(externalRef),
		GrossWeightKg: gross,
		TareWeightKg:  tare,
		NetWeightKg:   net,
		ToleranceKg:   tolerance,
		UOM:           uom,
		WeighedAt:     now,
		WeighedBy:     s.userPtr(userID),
		Notes:         strings.TrimSpace(in.Notes),
		CreatedAt:     now,
	}
	if err := s.repo.CreateWeighTicket(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

// ImportWeighTicket is idempotent on (tenant, external_ref): a repeated import
// returns the original ticket with created=false instead of a duplicate.
func (s *Service) ImportWeighTicket(ctx context.Context, tenantID, userID string, in WeighTicketInput) (*WeighTicket, bool, error) {
	if strings.TrimSpace(in.ExternalRef) == "" {
		return nil, false, fmt.Errorf("%w: external_ref is required for import", ErrInvalid)
	}
	if err := requireTenant(tenantID); err != nil {
		return nil, false, err
	}
	existing, err := s.repo.GetWeighTicketByExternalRef(ctx, tenantID, strings.TrimSpace(in.ExternalRef))
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		return existing, false, nil
	}
	ticket, err := s.CreateWeighTicket(ctx, tenantID, userID, in)
	if err != nil {
		// A concurrent import may have won the unique index; return its row.
		if errors.Is(err, ErrConflict) {
			if again, readErr := s.repo.GetWeighTicketByExternalRef(ctx, tenantID, strings.TrimSpace(in.ExternalRef)); readErr == nil && again != nil {
				return again, false, nil
			}
		}
		return nil, false, err
	}
	return ticket, true, nil
}

// CompleteWeighTicket finalizes a ticket after the second weighing: gross,
// tare and net are all mandatory, and net must match gross-tare within the
// tolerance.
func (s *Service) CompleteWeighTicket(ctx context.Context, tenantID, id string, in CompleteWeighInput) (*WeighTicket, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	t, err := s.repo.GetWeighTicket(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if in.GrossWeightKg == nil || in.TareWeightKg == nil || in.NetWeightKg == nil {
		return nil, fmt.Errorf("%w: gross, tare and net are required", ErrWeighIncomplete)
	}
	tolerance := t.ToleranceKg
	if in.ToleranceKg != nil {
		tolerance = *in.ToleranceKg
	}
	gross, tare, net := *in.GrossWeightKg, *in.TareWeightKg, *in.NetWeightKg
	if err := validateWeights(gross, tare, net, tolerance); err != nil {
		return nil, err
	}
	notes := t.Notes
	if strings.TrimSpace(in.Notes) != "" {
		notes = strings.TrimSpace(in.Notes)
	}
	ok, err := s.repo.UpdateWeighTicketWeights(ctx, tenantID, id, gross, tare, net, tolerance, notes)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	t.GrossWeightKg, t.TareWeightKg, t.NetWeightKg, t.ToleranceKg, t.Notes = gross, tare, net, tolerance, notes
	return t, nil
}

// GetWeighTicket is tenant-scoped; another tenant's id is ErrNotFound.
func (s *Service) GetWeighTicket(ctx context.Context, tenantID, id string) (*WeighTicket, error) {
	return s.repo.GetWeighTicket(ctx, tenantID, id)
}

// ListWeighTickets lists weighbridge tickets newest first.
func (s *Service) ListWeighTickets(ctx context.Context, tenantID string, f WeighFilter) ([]WeighTicket, error) {
	return s.repo.ListWeighTickets(ctx, tenantID, f)
}

// ── board read model ───────────────────────────────────────────────────────

// BoardStats are the board KPI tiles.
type BoardStats struct {
	OpenVisits       int   `json:"open_visits"`
	SlotsAvailable   int   `json:"slots_available"`
	SlotsOccupied    int   `json:"slots_occupied"`
	GateEntriesToday int64 `json:"gate_entries_today"`
}

// Board is everything the yard screen renders in one snapshot.
type Board struct {
	FacilityID   string         `json:"facility_id"`
	Facilities   []Lookup       `json:"facilities"`
	Vehicles     []Lookup       `json:"vehicles"`
	Drivers      []Lookup       `json:"drivers"`
	Visits       []VisitRow     `json:"visits"`
	RecentVisits []VisitRow     `json:"recent_visits"`
	Slots        []SlotRow      `json:"slots"`
	Events       []GateEventRow `json:"events"`
	WeighTickets []WeighTicket  `json:"weigh_tickets"`
	Stats        BoardStats     `json:"stats"`
}

// Board assembles the live yard board, optionally scoped to one facility.
func (s *Service) Board(ctx context.Context, tenantID, facilityID string) (*Board, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	facilityID = strings.TrimSpace(facilityID)
	b := &Board{FacilityID: facilityID}
	var err error
	if b.Visits, err = s.repo.ListVisitRows(ctx, tenantID, facilityID, VisitStatusOpen, 200); err != nil {
		return nil, err
	}
	if b.RecentVisits, err = s.repo.ListVisitRows(ctx, tenantID, facilityID, VisitStatusClosed, 10); err != nil {
		return nil, err
	}
	// The query is oldest-first (right for the live queue); departures read
	// newest-first.
	for i, j := 0, len(b.RecentVisits)-1; i < j; i, j = i+1, j-1 {
		b.RecentVisits[i], b.RecentVisits[j] = b.RecentVisits[j], b.RecentVisits[i]
	}
	if b.Slots, err = s.repo.ListSlotRows(ctx, tenantID, facilityID); err != nil {
		return nil, err
	}
	if b.Events, err = s.repo.ListGateEventRows(ctx, tenantID, facilityID, 50); err != nil {
		return nil, err
	}
	if b.WeighTickets, err = s.repo.ListWeighTickets(ctx, tenantID, WeighFilter{FacilityID: facilityID, Limit: 20}); err != nil {
		return nil, err
	}
	if b.Facilities, err = s.repo.ListFacilityLookups(ctx, tenantID); err != nil {
		return nil, err
	}
	if b.Vehicles, err = s.repo.ListVehicleLookups(ctx, tenantID); err != nil {
		return nil, err
	}
	if b.Drivers, err = s.repo.ListDriverLookups(ctx, tenantID); err != nil {
		return nil, err
	}
	now := s.now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if b.Stats.GateEntriesToday, err = s.repo.CountGateEntriesSince(ctx, tenantID, facilityID, midnight); err != nil {
		return nil, err
	}
	b.Stats.OpenVisits = len(b.Visits)
	for _, slot := range b.Slots {
		if slot.AssignmentID != nil {
			b.Stats.SlotsOccupied++
		} else if slot.Status == SlotStatusAvailable {
			b.Stats.SlotsAvailable++
		}
	}
	return b, nil
}
