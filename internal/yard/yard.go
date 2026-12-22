// Package yard implements yard management: slot master, gate visits, an
// append-only gate event ledger, live slot occupancy and weighbridge tickets.
//
// The migration (00214_yard_management) is authoritative for persistence:
// partial unique indexes enforce one open visit per vehicle, one occupant per
// slot and one slot per vehicle; weigh ticket CHECKs enforce gross >= tare and
// net == gross - tare within the ticket tolerance. The service layer mirrors
// those rules so users get named errors instead of raw constraint failures.
package yard

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Sentinel errors. Handlers map them to HTTP status codes; repository
// constraint violations are translated into these so callers never parse
// driver error strings.
var (
	ErrNotFound             = errors.New("yard record not found")
	ErrInvalid              = errors.New("invalid yard input")
	ErrConflict             = errors.New("yard record conflicts with existing data")
	ErrVehicleAlreadyInYard = errors.New("vehicle already has an open yard visit")
	ErrVisitNotOpen         = errors.New("yard visit is not open")
	ErrSlotNotAvailable     = errors.New("yard slot is not available")
	ErrSlotOccupied         = errors.New("yard slot already has a live occupant")
	ErrVehicleHasSlot       = errors.New("vehicle already holds a yard slot")
	ErrSlotInUse            = errors.New("yard slot is in use and cannot be deleted")
	ErrWeighTolerance       = errors.New("net weight is outside the gross-tare tolerance")
	ErrWeighIncomplete      = errors.New("weigh ticket requires gross, tare and net weights")
)

// Slot types and statuses, mirroring the migration CHECKs.
const (
	SlotTypeParking     = "PARKING"
	SlotTypeLoading     = "LOADING"
	SlotTypeUnloading   = "UNLOADING"
	SlotTypeStaging     = "STAGING"
	SlotTypeWeighbridge = "WEIGHBRIDGE"
	SlotTypeMaintenance = "MAINTENANCE"
	SlotTypeQuarantine  = "QUARANTINE"

	SlotStatusAvailable   = "AVAILABLE"
	SlotStatusBlocked     = "BLOCKED"
	SlotStatusMaintenance = "MAINTENANCE"
)

// Visit statuses and purposes, mirroring the migration CHECKs.
const (
	VisitStatusOpen      = "OPEN"
	VisitStatusClosed    = "CLOSED"
	VisitStatusCancelled = "CANCELLED"

	VisitPurposeLoading   = "LOADING"
	VisitPurposeUnloading = "UNLOADING"
	VisitPurposeParking   = "PARKING"
	VisitPurposeMaintain  = "MAINTENANCE"
	VisitPurposeWeighing  = "WEIGHING"
	VisitPurposeOther     = "OTHER"
)

// Gate event types. The ledger is append-only: corrections are new events.
const (
	GateEventEntry          = "ENTRY"
	GateEventExit           = "EXIT"
	GateEventDenied         = "DENIED"
	GateEventManualOverride = "MANUAL_OVERRIDE"
)

// Weight units accepted by weigh tickets.
const (
	UOMKG = "KG"
	UOMTO = "TO"
)

var (
	slotTypes      = []string{SlotTypeParking, SlotTypeLoading, SlotTypeUnloading, SlotTypeStaging, SlotTypeWeighbridge, SlotTypeMaintenance, SlotTypeQuarantine}
	slotStatuses   = []string{SlotStatusAvailable, SlotStatusBlocked, SlotStatusMaintenance}
	visitPurposes  = []string{VisitPurposeLoading, VisitPurposeUnloading, VisitPurposeParking, VisitPurposeMaintain, VisitPurposeWeighing, VisitPurposeOther}
	gateEventTypes = []string{GateEventEntry, GateEventExit, GateEventDenied, GateEventManualOverride}
	uoms           = []string{UOMKG, UOMTO}
)

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// IsValidSlotType reports whether t is a slot type from the migration CHECK.
func IsValidSlotType(t string) bool { return contains(slotTypes, t) }

// IsValidSlotStatus reports whether s is a slot status from the migration CHECK.
func IsValidSlotStatus(s string) bool { return contains(slotStatuses, s) }

// IsValidVisitPurpose reports whether p is a visit purpose from the migration CHECK.
func IsValidVisitPurpose(p string) bool { return contains(visitPurposes, p) }

// IsValidGateEventType reports whether t is a gate event type from the migration CHECK.
func IsValidGateEventType(t string) bool { return contains(gateEventTypes, t) }

// IsValidUOM reports whether u is a weigh ticket unit of measure.
func IsValidUOM(u string) bool { return contains(uoms, u) }

// ── Slot master ────────────────────────────────────────────────────────────

// Slot is one parking/loading/weighbridge position in a facility yard.
type Slot struct {
	ID                 string    `json:"id"`
	TenantID           string    `json:"tenant_id"`
	FacilityID         string    `json:"facility_id"`
	SlotCode           string    `json:"slot_code"`
	Zone               string    `json:"zone"`
	SlotType           string    `json:"slot_type"`
	Status             string    `json:"status"`
	MaxVehicleLengthMM *float64  `json:"max_vehicle_length_mm,omitempty"`
	Notes              string    `json:"notes"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// SlotInput is the create payload for a slot.
type SlotInput struct {
	FacilityID         string   `json:"facility_id"`
	SlotCode           string   `json:"slot_code"`
	Zone               string   `json:"zone"`
	SlotType           string   `json:"slot_type"`
	Status             string   `json:"status"`
	MaxVehicleLengthMM *float64 `json:"max_vehicle_length_mm,omitempty"`
	Notes              string   `json:"notes"`
}

// Normalize trims and defaults the input, then validates it.
func (in *SlotInput) Normalize() error {
	in.FacilityID = strings.TrimSpace(in.FacilityID)
	in.SlotCode = strings.TrimSpace(in.SlotCode)
	in.Zone = strings.TrimSpace(in.Zone)
	in.SlotType = strings.ToUpper(strings.TrimSpace(in.SlotType))
	in.Status = strings.ToUpper(strings.TrimSpace(in.Status))
	if in.FacilityID == "" {
		return fmt.Errorf("%w: facility_id is required", ErrInvalid)
	}
	if in.SlotCode == "" {
		return fmt.Errorf("%w: slot_code is required", ErrInvalid)
	}
	if in.SlotType == "" {
		in.SlotType = SlotTypeParking
	}
	if !IsValidSlotType(in.SlotType) {
		return fmt.Errorf("%w: unknown slot_type %q", ErrInvalid, in.SlotType)
	}
	if in.Status == "" {
		in.Status = SlotStatusAvailable
	}
	if !IsValidSlotStatus(in.Status) {
		return fmt.Errorf("%w: unknown slot status %q", ErrInvalid, in.Status)
	}
	if in.MaxVehicleLengthMM != nil && *in.MaxVehicleLengthMM <= 0 {
		return fmt.Errorf("%w: max_vehicle_length_mm must be positive", ErrInvalid)
	}
	return nil
}

// SlotUpdate is the editable part of a slot (a slot never moves facility).
type SlotUpdate struct {
	SlotCode           string   `json:"slot_code"`
	Zone               string   `json:"zone"`
	SlotType           string   `json:"slot_type"`
	Status             string   `json:"status"`
	MaxVehicleLengthMM *float64 `json:"max_vehicle_length_mm,omitempty"`
	Notes              string   `json:"notes"`
}

// Normalize trims and validates an update.
func (in *SlotUpdate) Normalize() error {
	in.SlotCode = strings.TrimSpace(in.SlotCode)
	in.Zone = strings.TrimSpace(in.Zone)
	in.SlotType = strings.ToUpper(strings.TrimSpace(in.SlotType))
	in.Status = strings.ToUpper(strings.TrimSpace(in.Status))
	if in.SlotCode == "" {
		return fmt.Errorf("%w: slot_code is required", ErrInvalid)
	}
	if !IsValidSlotType(in.SlotType) {
		return fmt.Errorf("%w: unknown slot_type %q", ErrInvalid, in.SlotType)
	}
	if !IsValidSlotStatus(in.Status) {
		return fmt.Errorf("%w: unknown slot status %q", ErrInvalid, in.Status)
	}
	if in.MaxVehicleLengthMM != nil && *in.MaxVehicleLengthMM <= 0 {
		return fmt.Errorf("%w: max_vehicle_length_mm must be positive", ErrInvalid)
	}
	return nil
}

// ── Gate visits and events ─────────────────────────────────────────────────

// Visit is one vehicle's stay inside the yard: opened at gate-in, closed at
// gate-out. TurnaroundMinutes is derived from the two timestamps.
type Visit struct {
	ID                string     `json:"id"`
	TenantID          string     `json:"tenant_id"`
	FacilityID        string     `json:"facility_id"`
	VehicleID         string     `json:"vehicle_id"`
	DriverID          *string    `json:"driver_id,omitempty"`
	TripID            *string    `json:"trip_id,omitempty"`
	BookingID         *string    `json:"booking_id,omitempty"`
	Purpose           string     `json:"purpose"`
	Status            string     `json:"status"`
	GatePassNumber    string     `json:"gate_pass_number"`
	EnteredAt         time.Time  `json:"entered_at"`
	ExitedAt          *time.Time `json:"exited_at,omitempty"`
	TurnaroundMinutes *int64     `json:"turnaround_minutes,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// GateInInput opens a visit at the gate.
type GateInInput struct {
	FacilityID     string `json:"facility_id"`
	VehicleID      string `json:"vehicle_id"`
	DriverID       string `json:"driver_id,omitempty"`
	TripID         string `json:"trip_id,omitempty"`
	BookingID      string `json:"booking_id,omitempty"`
	Purpose        string `json:"purpose,omitempty"`
	GatePassNumber string `json:"gate_pass_number,omitempty"`
	GateCode       string `json:"gate_code,omitempty"`
	Notes          string `json:"notes,omitempty"`
}

// Normalize trims and validates a gate-in payload.
func (in *GateInInput) Normalize() error {
	in.FacilityID = strings.TrimSpace(in.FacilityID)
	in.VehicleID = strings.TrimSpace(in.VehicleID)
	in.DriverID = strings.TrimSpace(in.DriverID)
	in.TripID = strings.TrimSpace(in.TripID)
	in.BookingID = strings.TrimSpace(in.BookingID)
	in.Purpose = strings.ToUpper(strings.TrimSpace(in.Purpose))
	in.GatePassNumber = strings.TrimSpace(in.GatePassNumber)
	in.GateCode = strings.TrimSpace(in.GateCode)
	in.Notes = strings.TrimSpace(in.Notes)
	if in.FacilityID == "" {
		return fmt.Errorf("%w: facility_id is required", ErrInvalid)
	}
	if in.VehicleID == "" {
		return fmt.Errorf("%w: vehicle_id is required", ErrInvalid)
	}
	if in.Purpose == "" {
		in.Purpose = VisitPurposeOther
	}
	if !IsValidVisitPurpose(in.Purpose) {
		return fmt.Errorf("%w: unknown purpose %q", ErrInvalid, in.Purpose)
	}
	return nil
}

// GateEvent is one row of the append-only gate ledger.
type GateEvent struct {
	ID             string    `json:"id"`
	TenantID       string    `json:"tenant_id"`
	FacilityID     string    `json:"facility_id"`
	VisitID        *string   `json:"visit_id,omitempty"`
	VehicleID      *string   `json:"vehicle_id,omitempty"`
	DriverID       *string   `json:"driver_id,omitempty"`
	EventType      string    `json:"event_type"`
	GateCode       string    `json:"gate_code"`
	GatePassNumber string    `json:"gate_pass_number"`
	OccurredAt     time.Time `json:"occurred_at"`
	RecordedBy     *string   `json:"recorded_by,omitempty"`
	Notes          string    `json:"notes"`
	CreatedAt      time.Time `json:"created_at"`
}

// VisitFilter narrows a visit list.
type VisitFilter struct {
	FacilityID string
	Status     string
	Limit      int
	Offset     int
}

// SlotFilter narrows a slot list.
type SlotFilter struct {
	FacilityID string
	Status     string
	SlotType   string
}

// WeighFilter narrows a weigh ticket list.
type WeighFilter struct {
	FacilityID string
	VehicleID  string
	VisitID    string
	Limit      int
	Offset     int
}

// ── Slot occupancy ─────────────────────────────────────────────────────────

// SlotAssignment is a live or released occupancy of one slot by one vehicle.
type SlotAssignment struct {
	ID         string     `json:"id"`
	TenantID   string     `json:"tenant_id"`
	SlotID     string     `json:"slot_id"`
	VisitID    *string    `json:"visit_id,omitempty"`
	VehicleID  string     `json:"vehicle_id"`
	AssignedAt time.Time  `json:"assigned_at"`
	ReleasedAt *time.Time `json:"released_at,omitempty"`
	AssignedBy *string    `json:"assigned_by,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// ── Weighbridge ────────────────────────────────────────────────────────────

// WeighTicket is one weighbridge measurement. NetWeightKg must match
// Gross-Tare within ToleranceKg (also enforced by the DB CHECK).
type WeighTicket struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	FacilityID    *string   `json:"facility_id,omitempty"`
	VisitID       *string   `json:"visit_id,omitempty"`
	VehicleID     *string   `json:"vehicle_id,omitempty"`
	TripID        *string   `json:"trip_id,omitempty"`
	TicketNumber  string    `json:"ticket_number"`
	ExternalRef   *string   `json:"external_ref,omitempty"`
	GrossWeightKg float64   `json:"gross_weight_kg"`
	TareWeightKg  float64   `json:"tare_weight_kg"`
	NetWeightKg   float64   `json:"net_weight_kg"`
	ToleranceKg   float64   `json:"tolerance_kg"`
	UOM           string    `json:"uom"`
	WeighedAt     time.Time `json:"weighed_at"`
	WeighedBy     *string   `json:"weighed_by,omitempty"`
	Notes         string    `json:"notes"`
	CreatedAt     time.Time `json:"created_at"`
}

// WeighTicketInput is the capture/import payload. Gross is required; Tare
// defaults to 0, Net defaults to Gross-Tare and Tolerance to 0.
type WeighTicketInput struct {
	FacilityID    string   `json:"facility_id,omitempty"`
	VisitID       string   `json:"visit_id,omitempty"`
	VehicleID     string   `json:"vehicle_id,omitempty"`
	TripID        string   `json:"trip_id,omitempty"`
	TicketNumber  string   `json:"ticket_number,omitempty"`
	ExternalRef   string   `json:"external_ref,omitempty"`
	GrossWeightKg *float64 `json:"gross_weight_kg"`
	TareWeightKg  *float64 `json:"tare_weight_kg,omitempty"`
	NetWeightKg   *float64 `json:"net_weight_kg,omitempty"`
	ToleranceKg   *float64 `json:"tolerance_kg,omitempty"`
	UOM           string   `json:"uom,omitempty"`
	Notes         string   `json:"notes,omitempty"`
}

// CompleteWeighInput finalizes a ticket: all three weights are mandatory.
type CompleteWeighInput struct {
	GrossWeightKg *float64 `json:"gross_weight_kg"`
	TareWeightKg  *float64 `json:"tare_weight_kg"`
	NetWeightKg   *float64 `json:"net_weight_kg"`
	ToleranceKg   *float64 `json:"tolerance_kg,omitempty"`
	Notes         string   `json:"notes,omitempty"`
}

// validateWeights mirrors the weigh_tickets CHECKs from migration 00214.
func validateWeights(gross, tare, net, tolerance float64) error {
	if math.IsNaN(gross) || math.IsInf(gross, 0) || gross <= 0 {
		return fmt.Errorf("%w: gross_weight_kg must be positive", ErrInvalid)
	}
	if math.IsNaN(tare) || math.IsInf(tare, 0) || tare < 0 {
		return fmt.Errorf("%w: tare_weight_kg cannot be negative", ErrInvalid)
	}
	if tare > gross {
		return fmt.Errorf("%w: tare_weight_kg cannot exceed gross_weight_kg", ErrInvalid)
	}
	if math.IsNaN(net) || math.IsInf(net, 0) || net < 0 {
		return fmt.Errorf("%w: net_weight_kg cannot be negative", ErrInvalid)
	}
	if math.IsNaN(tolerance) || math.IsInf(tolerance, 0) || tolerance < 0 {
		return fmt.Errorf("%w: tolerance_kg cannot be negative", ErrInvalid)
	}
	if diff := math.Abs(net - (gross - tare)); diff > tolerance {
		return fmt.Errorf("%w: net %.3f differs from gross-tare %.3f by %.3f (tolerance %.3f)",
			ErrWeighTolerance, net, gross-tare, diff, tolerance)
	}
	return nil
}

// TurnaroundMinutes is the floor of the gate-to-gate stay in minutes. A
// negative span (clock skew) clamps to zero rather than reporting a negative
// turnaround.
func TurnaroundMinutes(entered, exited time.Time) int64 {
	d := exited.Sub(entered)
	if d <= 0 {
		return 0
	}
	return int64(d / time.Minute)
}

// Ptr returns a pointer to s, or nil for an empty string. Used to keep the
// nullable FK columns NULL instead of empty-string.
func Ptr(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}
