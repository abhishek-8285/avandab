// Package orderintake implements multi-source order intake: API JSON, CSV
// upload and an inbound email webhook are standardized into one canonical
// order envelope, staged per tenant with raw + normalized payloads, and
// converted into bookings through the existing booking service.
package orderintake

import (
	"errors"
	"strings"
	"time"
)

// Intake channels. The migration CHECK is authoritative.
const (
	ChannelAPI   = "api"
	ChannelCSV   = "csv"
	ChannelEmail = "email"
)

// Channels is the stable display order.
var Channels = []string{ChannelAPI, ChannelCSV, ChannelEmail}

// ValidChannel reports whether c is a supported intake source.
func ValidChannel(c string) bool {
	for _, x := range Channels {
		if x == c {
			return true
		}
	}
	return false
}

// Staging lifecycle. received -> validated|rejected; validated -> converted.
const (
	StatusReceived  = "received"
	StatusValidated = "validated"
	StatusRejected  = "rejected"
	StatusConverted = "converted"
)

// Statuses is the stable display order.
var Statuses = []string{StatusReceived, StatusValidated, StatusRejected, StatusConverted}

// Priorities accepted by the canonical envelope.
var Priorities = []string{"low", "normal", "high", "urgent"}

// FieldKind drives normalization of one canonical field.
type FieldKind string

const (
	KindText   FieldKind = "text"
	KindNumber FieldKind = "number"
	KindDate   FieldKind = "date"
	KindEnum   FieldKind = "enum"
)

// Field is one canonical order field a mapping template may target.
type Field struct {
	Name     string
	Label    string
	Kind     FieldKind
	Required bool
}

// Fields is the canonical envelope catalog. customer is special: it is
// required unless customer_id is supplied.
var Fields = []Field{
	{Name: "external_reference", Label: "External reference", Kind: KindText},
	{Name: "customer", Label: "Customer", Kind: KindText},
	{Name: "customer_id", Label: "Customer ID", Kind: KindText},
	{Name: "consignor", Label: "Consignor", Kind: KindText},
	{Name: "consignee", Label: "Consignee", Kind: KindText},
	{Name: "pickup_address", Label: "Pickup address", Kind: KindText, Required: true},
	{Name: "drop_address", Label: "Drop address", Kind: KindText, Required: true},
	{Name: "cargo_description", Label: "Cargo description", Kind: KindText, Required: true},
	{Name: "weight_kg", Label: "Weight (kg)", Kind: KindNumber},
	{Name: "quantity", Label: "Quantity", Kind: KindNumber},
	{Name: "declared_value", Label: "Declared value", Kind: KindNumber},
	{Name: "requested_pickup_date", Label: "Requested pickup date", Kind: KindDate, Required: true},
	{Name: "requested_delivery_date", Label: "Requested delivery date", Kind: KindDate},
	{Name: "priority", Label: "Priority", Kind: KindEnum},
	{Name: "route_id", Label: "Route ID", Kind: KindText},
	{Name: "vehicle_type", Label: "Vehicle type", Kind: KindText},
	{Name: "notes", Label: "Notes", Kind: KindText},
}

// FieldByName finds one canonical field.
func FieldByName(name string) (Field, bool) {
	for _, f := range Fields {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

// Envelope is the standardized order after mapping and validation.
type Envelope struct {
	ExternalReference     string   `json:"external_reference,omitempty"`
	Customer              string   `json:"customer,omitempty"`
	CustomerID            string   `json:"customer_id,omitempty"`
	Consignor             string   `json:"consignor,omitempty"`
	Consignee             string   `json:"consignee,omitempty"`
	PickupAddress         string   `json:"pickup_address,omitempty"`
	DropAddress           string   `json:"drop_address,omitempty"`
	CargoDescription      string   `json:"cargo_description,omitempty"`
	WeightKG              *float64 `json:"weight_kg,omitempty"`
	Quantity              *int64   `json:"quantity,omitempty"`
	DeclaredValue         *float64 `json:"declared_value,omitempty"`
	RequestedPickupDate   string   `json:"requested_pickup_date,omitempty"`
	RequestedDeliveryDate string   `json:"requested_delivery_date,omitempty"`
	Priority              string   `json:"priority,omitempty"`
	RouteID               string   `json:"route_id,omitempty"`
	VehicleType           string   `json:"vehicle_type,omitempty"`
	Notes                 string   `json:"notes,omitempty"`
}

// FieldError is one typed validation or conversion error.
type FieldError struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error lets a FieldError travel as an error value.
func (e FieldError) Error() string { return e.Field + ": " + e.Message }

// ValidationErrors is the full error set for one staged row.
type ValidationErrors []FieldError

// Error summarizes every field problem.
func (v ValidationErrors) Error() string {
	parts := make([]string, 0, len(v))
	for _, e := range v {
		parts = append(parts, e.Error())
	}
	return strings.Join(parts, "; ")
}

// StagingOrder is one raw intake payload plus its standardized row. It is
// always tenant-owned.
type StagingOrder struct {
	ID                string            `json:"id"`
	TenantID          string            `json:"tenant_id"`
	Channel           string            `json:"channel"`
	ExternalReference string            `json:"external_reference,omitempty"`
	IdempotencyKey    string            `json:"idempotency_key"`
	ContentHash       string            `json:"content_hash"`
	RawPayload        map[string]any    `json:"raw_payload"`
	Mapping           Mapping           `json:"mapping,omitempty"`
	Normalized        *Envelope         `json:"normalized,omitempty"`
	Status            string            `json:"status"`
	Errors            []FieldError      `json:"errors,omitempty"`
	BookingID         string            `json:"booking_id,omitempty"`
	RejectReason      string            `json:"reject_reason,omitempty"`
	SourceMeta        map[string]string `json:"source_meta,omitempty"`
	CreatedBy         string            `json:"created_by,omitempty"`
	ReceivedAt        time.Time         `json:"received_at"`
	ValidatedAt       *time.Time        `json:"validated_at,omitempty"`
	ConvertedAt       *time.Time        `json:"converted_at,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
}

// CanConvert reports whether the row may be turned into a booking.
func (o *StagingOrder) CanConvert() bool { return o.Status == StatusValidated }

// CanReject reports whether the row may still be rejected by an operator.
func (o *StagingOrder) CanReject() bool {
	return o.Status == StatusReceived || o.Status == StatusValidated
}

// ErrorSummary renders the validation errors for the inbox table.
func (o *StagingOrder) ErrorSummary() string {
	if len(o.Errors) == 0 {
		return ""
	}
	return ValidationErrors(o.Errors).Error()
}

// Repository/service errors surfaced to handlers.
var (
	ErrNotFound   = errors.New("order intake record not found")
	ErrInvalid    = errors.New("invalid order intake input")
	ErrState      = errors.New("order intake row is not in a state that allows this action")
	ErrUnresolved = errors.New("order references could not be resolved")
)
