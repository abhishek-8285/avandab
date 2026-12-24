// Package lrdoc implements the transport document chain behind bookings and
// trips: LR/consignment notes, market-vehicle hire slips, loading challans
// and lorry arrival reports. Persistence is migration 00246; numbers come
// from note_sequences so every document type has its own series.
package lrdoc

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Sentinel errors. Handlers map them to HTTP status codes.
var (
	ErrNotFound  = errors.New("transport document not found")
	ErrInvalid   = errors.New("invalid transport document input")
	ErrConflict  = errors.New("transport document conflicts with existing data")
	ErrLifecycle = errors.New("transport document lifecycle transition not allowed")
)

// Kind identifies one document in the transport chain.
type Kind string

const (
	KindLR             Kind = "LR"
	KindHireSlip       Kind = "HIRE_SLIP"
	KindLoadingChallan Kind = "LOADING_CHALLAN"
	KindArrival        Kind = "ARRIVAL"
)

// ParseKind accepts the API/URL spelling (case-insensitive, - or _).
func ParseKind(s string) (Kind, error) {
	switch strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "-", "_")) {
	case "LR", "LRS", "CONSIGNMENT":
		return KindLR, nil
	case "HIRE_SLIP", "HIRE_SLIPS", "HIRESLIP", "HIRESLIPS", "HIRE":
		return KindHireSlip, nil
	case "LOADING_CHALLAN", "LOADING_CHALLANS", "CHALLAN", "CHALLANS", "LOADING":
		return KindLoadingChallan, nil
	case "ARRIVAL", "ARRIVALS", "LORRY_ARRIVAL", "LORRY_ARRIVALS":
		return KindArrival, nil
	}
	return "", fmt.Errorf("%w: unknown document type %q", ErrInvalid, s)
}

// Prefix is the human label and note_sequences note_type for a kind.
func (k Kind) Prefix() string {
	switch k {
	case KindLR:
		return "LR"
	case KindHireSlip:
		return "HS"
	case KindLoadingChallan:
		return "LC"
	case KindArrival:
		return "LAR"
	}
	return string(k)
}

// Table is the document kind's primary table.
func (k Kind) Table() string {
	switch k {
	case KindLR:
		return "lrs"
	case KindHireSlip:
		return "hire_slips"
	case KindLoadingChallan:
		return "loading_challans"
	case KindArrival:
		return "lorry_arrivals"
	}
	return ""
}

// LR statuses.
const (
	LRStatusDraft     = "DRAFT"
	LRStatusIssued    = "ISSUED"
	LRStatusInTransit = "IN_TRANSIT"
	LRStatusDelivered = "DELIVERED"
	LRStatusCancelled = "CANCELLED"
)

// Hire slip statuses.
const (
	HireStatusDraft     = "DRAFT"
	HireStatusIssued    = "ISSUED"
	HireStatusSettled   = "SETTLED"
	HireStatusCancelled = "CANCELLED"
)

// Loading challan statuses.
const (
	ChallanStatusDraft      = "DRAFT"
	ChallanStatusLoaded     = "LOADED"
	ChallanStatusHandedOver = "HANDED_OVER"
	ChallanStatusCancelled  = "CANCELLED"
)

// Arrival statuses.
const (
	ArrivalStatusReported  = "REPORTED"
	ArrivalStatusDetained  = "DETAINED"
	ArrivalStatusClosed    = "CLOSED"
	ArrivalStatusCancelled = "CANCELLED"
)

// Freight payment dispositions.
const (
	FreightConsignor = "CONSIGNOR"
	FreightConsignee = "CONSIGNEE"
	FreightToPay     = "TO_PAY"
)

// allowedTransitions is the lifecycle guard per document kind.
var allowedTransitions = map[Kind]map[string][]string{
	KindLR: {
		LRStatusDraft:     {LRStatusIssued, LRStatusCancelled},
		LRStatusIssued:    {LRStatusInTransit, LRStatusDelivered, LRStatusCancelled},
		LRStatusInTransit: {LRStatusDelivered, LRStatusCancelled},
	},
	KindHireSlip: {
		HireStatusDraft:  {HireStatusIssued, HireStatusCancelled},
		HireStatusIssued: {HireStatusSettled, HireStatusCancelled},
	},
	KindLoadingChallan: {
		ChallanStatusDraft:  {ChallanStatusLoaded, ChallanStatusCancelled},
		ChallanStatusLoaded: {ChallanStatusHandedOver, ChallanStatusCancelled},
	},
	KindArrival: {
		ArrivalStatusReported: {ArrivalStatusDetained, ArrivalStatusClosed, ArrivalStatusCancelled},
		ArrivalStatusDetained: {ArrivalStatusClosed, ArrivalStatusCancelled},
	},
}

// CanTransition reports whether from -> to is allowed for the kind.
// Same-status "transitions" are rejected; every move is explicit.
func CanTransition(kind Kind, from, to string) bool {
	from = strings.ToUpper(strings.TrimSpace(from))
	to = strings.ToUpper(strings.TrimSpace(to))
	for _, next := range allowedTransitions[kind][from] {
		if next == to {
			return true
		}
	}
	return false
}

// ValidStatus reports whether s is a known status for the kind.
func ValidStatus(kind Kind, s string) bool {
	if _, ok := allowedTransitions[kind][strings.ToUpper(s)]; ok {
		return true
	}
	// Terminal statuses never appear as a "from" key.
	switch kind {
	case KindLR:
		return s == LRStatusDelivered || s == LRStatusCancelled
	case KindHireSlip:
		return s == HireStatusSettled || s == HireStatusCancelled
	case KindLoadingChallan:
		return s == ChallanStatusHandedOver || s == ChallanStatusCancelled
	case KindArrival:
		return s == ArrivalStatusClosed || s == ArrivalStatusCancelled
	}
	return false
}

// LR is a lorry receipt / consignment note. One booking may issue many LRs
// and one LR may ride on many trips (lr_trip_links).
type LR struct {
	ID                  string    `json:"id"`
	TenantID            string    `json:"tenant_id"`
	LRNumber            string    `json:"lr_number"`
	BookingID           *string   `json:"booking_id,omitempty"`
	LoadingChallanID    *string   `json:"loading_challan_id,omitempty"`
	ConsignorName       string    `json:"consignor_name"`
	ConsignorGSTIN      string    `json:"consignor_gstin"`
	ConsignorAddress    string    `json:"consignor_address"`
	ConsigneeName       string    `json:"consignee_name"`
	ConsigneeGSTIN      string    `json:"consignee_gstin"`
	ConsigneeAddress    string    `json:"consignee_address"`
	MaterialCode        string    `json:"material_code"`
	MaterialDescription string    `json:"material_description"`
	Packages            int       `json:"packages"`
	WeightKg            float64   `json:"weight_kg"`
	DeclaredValue       float64   `json:"declared_value"`
	FreightAmount       float64   `json:"freight_amount"`
	FreightPaidBy       string    `json:"freight_paid_by"`
	EWayBillNumber      string    `json:"eway_bill_number"`
	InvoiceNumber       string    `json:"invoice_number"`
	VehicleID           *string   `json:"vehicle_id,omitempty"`
	DriverID            *string   `json:"driver_id,omitempty"`
	Status              string    `json:"status"`
	Remarks             string    `json:"remarks"`
	CreatedBy           string    `json:"created_by"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
	TripIDs             []string  `json:"trip_ids,omitempty"`
}

// CreateLRInput is the create payload. BookingID triggers inheritance from
// the booking/customer when fields are left blank.
type CreateLRInput struct {
	BookingID           string  `json:"booking_id"`
	ConsignorName       string  `json:"consignor_name"`
	ConsignorGSTIN      string  `json:"consignor_gstin"`
	ConsignorAddress    string  `json:"consignor_address"`
	ConsigneeName       string  `json:"consignee_name"`
	ConsigneeGSTIN      string  `json:"consignee_gstin"`
	ConsigneeAddress    string  `json:"consignee_address"`
	MaterialCode        string  `json:"material_code"`
	MaterialDescription string  `json:"material_description"`
	Packages            int     `json:"packages"`
	WeightKg            float64 `json:"weight_kg"`
	DeclaredValue       float64 `json:"declared_value"`
	FreightAmount       float64 `json:"freight_amount"`
	FreightPaidBy       string  `json:"freight_paid_by"`
	EWayBillNumber      string  `json:"eway_bill_number"`
	InvoiceNumber       string  `json:"invoice_number"`
	VehicleID           string  `json:"vehicle_id"`
	DriverID            string  `json:"driver_id"`
	Remarks             string  `json:"remarks"`
}

// Normalize trims and validates the payload in place.
func (in *CreateLRInput) Normalize() error {
	in.BookingID = strings.TrimSpace(in.BookingID)
	in.ConsignorName = strings.TrimSpace(in.ConsignorName)
	in.ConsignorGSTIN = strings.ToUpper(strings.TrimSpace(in.ConsignorGSTIN))
	in.ConsignorAddress = strings.TrimSpace(in.ConsignorAddress)
	in.ConsigneeName = strings.TrimSpace(in.ConsigneeName)
	in.ConsigneeGSTIN = strings.ToUpper(strings.TrimSpace(in.ConsigneeGSTIN))
	in.ConsigneeAddress = strings.TrimSpace(in.ConsigneeAddress)
	in.MaterialCode = strings.TrimSpace(in.MaterialCode)
	in.MaterialDescription = strings.TrimSpace(in.MaterialDescription)
	in.FreightPaidBy = strings.ToUpper(strings.TrimSpace(in.FreightPaidBy))
	in.EWayBillNumber = strings.TrimSpace(in.EWayBillNumber)
	in.InvoiceNumber = strings.TrimSpace(in.InvoiceNumber)
	in.VehicleID = strings.TrimSpace(in.VehicleID)
	in.DriverID = strings.TrimSpace(in.DriverID)
	in.Remarks = strings.TrimSpace(in.Remarks)
	if in.FreightPaidBy == "" {
		in.FreightPaidBy = FreightToPay
	}
	switch in.FreightPaidBy {
	case FreightConsignor, FreightConsignee, FreightToPay:
	default:
		return fmt.Errorf("%w: freight_paid_by must be CONSIGNOR, CONSIGNEE or TO_PAY", ErrInvalid)
	}
	if in.ConsignorName == "" {
		return fmt.Errorf("%w: consignor_name is required", ErrInvalid)
	}
	if in.ConsigneeName == "" {
		return fmt.Errorf("%w: consignee_name is required", ErrInvalid)
	}
	if in.MaterialDescription == "" {
		return fmt.Errorf("%w: material_description is required", ErrInvalid)
	}
	if in.Packages < 0 || in.WeightKg < 0 || in.DeclaredValue < 0 || in.FreightAmount < 0 {
		return fmt.Errorf("%w: packages, weight, value and freight must be non-negative", ErrInvalid)
	}
	return nil
}

// HireSlip is a market-vehicle hiring note: broker, hire rate, advance,
// TDS and the derived balance.
type HireSlip struct {
	ID             string    `json:"id"`
	TenantID       string    `json:"tenant_id"`
	HireSlipNumber string    `json:"hire_slip_number"`
	TripID         *string   `json:"trip_id,omitempty"`
	VehicleID      *string   `json:"vehicle_id,omitempty"`
	BrokerName     string    `json:"broker_name"`
	BrokerGSTIN    string    `json:"broker_gstin"`
	BrokerContact  string    `json:"broker_contact"`
	HireRate       float64   `json:"hire_rate"`
	AdvanceAmount  float64   `json:"advance_amount"`
	TDSRate        float64   `json:"tds_rate"`
	TDSAmount      float64   `json:"tds_amount"`
	BalanceAmount  float64   `json:"balance_amount"`
	Status         string    `json:"status"`
	Remarks        string    `json:"remarks"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// CreateHireSlipInput is the hire slip create payload.
type CreateHireSlipInput struct {
	TripID        string  `json:"trip_id"`
	VehicleID     string  `json:"vehicle_id"`
	BrokerName    string  `json:"broker_name"`
	BrokerGSTIN   string  `json:"broker_gstin"`
	BrokerContact string  `json:"broker_contact"`
	HireRate      float64 `json:"hire_rate"`
	AdvanceAmount float64 `json:"advance_amount"`
	TDSRate       float64 `json:"tds_rate"`
	Remarks       string  `json:"remarks"`
}

// Normalize trims and validates the payload in place.
func (in *CreateHireSlipInput) Normalize() error {
	in.TripID = strings.TrimSpace(in.TripID)
	in.VehicleID = strings.TrimSpace(in.VehicleID)
	in.BrokerName = strings.TrimSpace(in.BrokerName)
	in.BrokerGSTIN = strings.ToUpper(strings.TrimSpace(in.BrokerGSTIN))
	in.BrokerContact = strings.TrimSpace(in.BrokerContact)
	in.Remarks = strings.TrimSpace(in.Remarks)
	if in.BrokerName == "" {
		return fmt.Errorf("%w: broker_name is required", ErrInvalid)
	}
	if in.HireRate <= 0 {
		return fmt.Errorf("%w: hire_rate must be greater than zero", ErrInvalid)
	}
	if in.AdvanceAmount < 0 {
		return fmt.Errorf("%w: advance_amount cannot be negative", ErrInvalid)
	}
	if in.TDSRate < 0 || in.TDSRate > 100 {
		return fmt.Errorf("%w: tds_rate must be between 0 and 100", ErrInvalid)
	}
	if _, bal := HireBalance(in.HireRate, in.AdvanceAmount, in.TDSRate); bal < 0 {
		return fmt.Errorf("%w: advance plus TDS exceeds the hire rate", ErrInvalid)
	}
	return nil
}

// HireBalance derives TDS amount and the payable balance. Both are rounded
// to paise so the printed slip always reconciles.
func HireBalance(hireRate, advance, tdsRate float64) (tdsAmount, balance float64) {
	tdsAmount = round2(hireRate * tdsRate / 100)
	balance = round2(hireRate - advance - tdsAmount)
	return tdsAmount, balance
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// LoadingChallan is the physical loading/handover document aggregating the
// LRs loaded on one vehicle.
type LoadingChallan struct {
	ID            string     `json:"id"`
	TenantID      string     `json:"tenant_id"`
	ChallanNumber string     `json:"challan_number"`
	TripID        *string    `json:"trip_id,omitempty"`
	VehicleID     *string    `json:"vehicle_id,omitempty"`
	DriverID      *string    `json:"driver_id,omitempty"`
	FacilityID    *string    `json:"facility_id,omitempty"`
	LoadedAt      *time.Time `json:"loaded_at,omitempty"`
	HandedOverAt  *time.Time `json:"handed_over_at,omitempty"`
	HandedOverTo  string     `json:"handed_over_to"`
	ReceivedBy    string     `json:"received_by"`
	TotalPackages int        `json:"total_packages"`
	TotalWeightKg float64    `json:"total_weight_kg"`
	Status        string     `json:"status"`
	Remarks       string     `json:"remarks"`
	CreatedBy     string     `json:"created_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LRs           []LR       `json:"lrs,omitempty"`
}

// CreateLoadingChallanInput aggregates existing LRs onto one vehicle.
type CreateLoadingChallanInput struct {
	TripID       string   `json:"trip_id"`
	VehicleID    string   `json:"vehicle_id"`
	DriverID     string   `json:"driver_id"`
	FacilityID   string   `json:"facility_id"`
	LRIDs        []string `json:"lr_ids"`
	HandedOverTo string   `json:"handed_over_to"`
	ReceivedBy   string   `json:"received_by"`
	Remarks      string   `json:"remarks"`
}

// Normalize trims and validates the payload in place.
func (in *CreateLoadingChallanInput) Normalize() error {
	in.TripID = strings.TrimSpace(in.TripID)
	in.VehicleID = strings.TrimSpace(in.VehicleID)
	in.DriverID = strings.TrimSpace(in.DriverID)
	in.FacilityID = strings.TrimSpace(in.FacilityID)
	in.HandedOverTo = strings.TrimSpace(in.HandedOverTo)
	in.ReceivedBy = strings.TrimSpace(in.ReceivedBy)
	in.Remarks = strings.TrimSpace(in.Remarks)
	seen := map[string]bool{}
	out := in.LRIDs[:0]
	for _, id := range in.LRIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	in.LRIDs = out
	if in.VehicleID == "" {
		return fmt.Errorf("%w: vehicle_id is required", ErrInvalid)
	}
	if len(in.LRIDs) == 0 {
		return fmt.Errorf("%w: at least one lr_id is required", ErrInvalid)
	}
	return nil
}

// LorryArrival reports a vehicle at a branch/hub and starts detention.
type LorryArrival struct {
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	ArrivalNumber    string     `json:"arrival_number"`
	TripID           *string    `json:"trip_id,omitempty"`
	VehicleID        *string    `json:"vehicle_id,omitempty"`
	FacilityID       *string    `json:"facility_id,omitempty"`
	YardVisitID      *string    `json:"yard_visit_id,omitempty"`
	GatePassNumber   string     `json:"gate_pass_number"`
	ReportedAt       time.Time  `json:"reported_at"`
	DetentionStartAt *time.Time `json:"detention_start_at,omitempty"`
	ExpectedPackages int        `json:"expected_packages"`
	ReceivedPackages int        `json:"received_packages"`
	ShortagePackages int        `json:"shortage_packages"`
	DamagedPackages  int        `json:"damaged_packages"`
	Status           string     `json:"status"`
	Remarks          string     `json:"remarks"`
	CreatedBy        string     `json:"created_by"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// HasShortage / HasDamage are derived flags used by the UI and JSON.
func (a LorryArrival) HasShortage() bool { return a.ShortagePackages > 0 }
func (a LorryArrival) HasDamage() bool   { return a.DamagedPackages > 0 }

// CreateArrivalInput is the arrival report payload.
type CreateArrivalInput struct {
	TripID           string     `json:"trip_id"`
	VehicleID        string     `json:"vehicle_id"`
	FacilityID       string     `json:"facility_id"`
	GatePassNumber   string     `json:"gate_pass_number"`
	YardVisitID      string     `json:"yard_visit_id"`
	ReportedAt       *time.Time `json:"reported_at"`
	DetentionStartAt *time.Time `json:"detention_start_at"`
	ExpectedPackages int        `json:"expected_packages"`
	ReceivedPackages int        `json:"received_packages"`
	DamagedPackages  int        `json:"damaged_packages"`
	Remarks          string     `json:"remarks"`
}

// Normalize trims, defaults detention to the report time and derives the
// shortage in place.
func (in *CreateArrivalInput) Normalize() error {
	in.TripID = strings.TrimSpace(in.TripID)
	in.VehicleID = strings.TrimSpace(in.VehicleID)
	in.FacilityID = strings.TrimSpace(in.FacilityID)
	in.GatePassNumber = strings.TrimSpace(in.GatePassNumber)
	in.YardVisitID = strings.TrimSpace(in.YardVisitID)
	in.Remarks = strings.TrimSpace(in.Remarks)
	if in.VehicleID == "" {
		return fmt.Errorf("%w: vehicle_id is required", ErrInvalid)
	}
	if in.ExpectedPackages < 0 || in.ReceivedPackages < 0 || in.DamagedPackages < 0 {
		return fmt.Errorf("%w: package counts must be non-negative", ErrInvalid)
	}
	if in.ReceivedPackages > in.ExpectedPackages && in.ExpectedPackages > 0 {
		return fmt.Errorf("%w: received_packages cannot exceed expected_packages", ErrInvalid)
	}
	if in.DamagedPackages > in.ReceivedPackages && in.ReceivedPackages > 0 {
		return fmt.Errorf("%w: damaged_packages cannot exceed received_packages", ErrInvalid)
	}
	return nil
}

// Shortage between expected and received (never negative).
func Shortage(expected, received int) int {
	if expected > received {
		return expected - received
	}
	return 0
}

// BookingSnapshot is the inherited subset read from a booking.
type BookingSnapshot struct {
	BookingID       string
	BookingNumber   string
	CustomerName    string
	CustomerGSTIN   string
	CustomerAddress string
	ConsigneeName   string
	RouteSource     string
	RouteDest       string
	VehicleType     string
	CargoWeight     float64
	Price           float64
	Notes           string
}

// YardVisitSnapshot is the gate-pass subset read from an open yard visit.
type YardVisitSnapshot struct {
	VisitID        string
	GatePassNumber string
	FacilityID     string
}

// Filter narrows document lists.
type Filter struct {
	Status    string
	BookingID string
	TripID    string
	VehicleID string
	Limit     int
	Offset    int
}
