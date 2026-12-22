// Package masterimport implements the master-data import pipeline: mapping
// templates, CSV staging, row validation, and idempotent commit into masters.
//
// The migration (00211_ai_master_import) is authoritative for persistence.
// Mapping suggestions are deterministic header matching ("smart mapping"),
// not an LLM: no agent/LLM call is made anywhere in this package.
package masterimport

import (
	"context"
	"errors"
	"time"
)

// EntityType names a master that can be imported.
type EntityType string

const (
	EntityVehicle     EntityType = "vehicle"
	EntityDriver      EntityType = "driver"
	EntityCustomer    EntityType = "customer"
	EntityRoute       EntityType = "route"
	EntityFreightRate EntityType = "freight_rate"
)

// EntityTypes is the stable display order used by forms.
var EntityTypes = []EntityType{EntityVehicle, EntityDriver, EntityCustomer, EntityRoute, EntityFreightRate}

// Valid reports whether e is a supported entity.
func (e EntityType) Valid() bool {
	for _, x := range EntityTypes {
		if x == e {
			return true
		}
	}
	return false
}

// Label is the human name shown in the UI.
func (e EntityType) Label() string {
	switch e {
	case EntityVehicle:
		return "Vehicles"
	case EntityDriver:
		return "Drivers"
	case EntityCustomer:
		return "Customers"
	case EntityRoute:
		return "Routes"
	case EntityFreightRate:
		return "Freight rates"
	}
	return string(e)
}

// Resource is the existing RBAC resource that guards this master.
func (e EntityType) Resource() string {
	switch e {
	case EntityVehicle:
		return "vehicles"
	case EntityDriver:
		return "drivers"
	case EntityCustomer:
		return "customers"
	case EntityRoute:
		return "routes"
	case EntityFreightRate:
		return "freight_audit"
	}
	return ""
}

// FieldKind drives validation and form input type.
type FieldKind string

const (
	KindText  FieldKind = "text"
	KindInt   FieldKind = "int"
	KindFloat FieldKind = "float"
	KindDate  FieldKind = "date"
	KindEnum  FieldKind = "enum"
)

// Field describes one importable column of a master.
type Field struct {
	Name     string
	Label    string
	Kind     FieldKind
	Required bool
	Allowed  []string
	Upper    bool // canonical enum spelling is upper case (freight billing basis)
	Aliases  []string
	Default  string
}

var vehicleFields = []Field{
	{Name: "registration_number", Label: "Registration number", Kind: KindText, Required: true, Aliases: []string{"registration", "registration no", "reg no", "rc number", "plate", "vehicle registration", "vehicle reg no"}},
	{Name: "vehicle_number", Label: "Vehicle number", Kind: KindText, Aliases: []string{"vehicle no", "fleet number", "unit number"}},
	{Name: "vehicle_type", Label: "Vehicle type", Kind: KindEnum, Allowed: []string{"truck", "mini_truck", "bus", "van", "pickup", "tempo"}, Default: "truck", Aliases: []string{"type", "vehicle category"}},
	{Name: "capacity", Label: "Capacity (kg)", Kind: KindInt, Default: "0", Aliases: []string{"capacity kg", "tonnage", "payload"}},
	{Name: "fuel_type", Label: "Fuel type", Kind: KindEnum, Allowed: []string{"diesel", "petrol", "gas", "electric", "cng"}, Default: "diesel", Aliases: []string{"fuel"}},
	{Name: "insurance_expiry", Label: "Insurance expiry", Kind: KindDate, Required: true, Aliases: []string{"insurance", "insurance valid till", "insurance date"}},
	{Name: "fitness_expiry", Label: "Fitness expiry", Kind: KindDate, Required: true, Aliases: []string{"fitness", "fitness valid till", "fitness date"}},
	{Name: "permit_expiry", Label: "Permit expiry", Kind: KindDate, Required: true, Aliases: []string{"permit", "permit valid till", "permit date"}},
	{Name: "mileage", Label: "Current mileage (kmpl)", Kind: KindFloat, Aliases: []string{"current mileage", "kmpl", "odometer"}},
}

var driverFields = []Field{
	{Name: "first_name", Label: "First name", Kind: KindText, Required: true, Aliases: []string{"firstname", "given name"}},
	{Name: "last_name", Label: "Last name", Kind: KindText, Required: true, Aliases: []string{"lastname", "surname", "family name"}},
	{Name: "phone", Label: "Phone", Kind: KindText, Required: true, Aliases: []string{"mobile", "mobile number", "contact", "contact number"}},
	{Name: "license_number", Label: "License number", Kind: KindText, Required: true, Aliases: []string{"licence number", "license no", "dl number", "dl no"}},
	{Name: "license_expiry", Label: "License expiry", Kind: KindDate, Required: true, Aliases: []string{"licence expiry", "dl expiry", "license valid till"}},
	{Name: "email", Label: "Email", Kind: KindText},
	{Name: "address", Label: "Address", Kind: KindText},
	{Name: "experience_years", Label: "Experience (years)", Kind: KindInt, Aliases: []string{"experience", "experience years"}},
	{Name: "emergency_contact_name", Label: "Emergency contact name", Kind: KindText},
	{Name: "emergency_contact_phone", Label: "Emergency contact phone", Kind: KindText},
	{Name: "notes", Label: "Notes", Kind: KindText},
}

var customerFields = []Field{
	{Name: "name", Label: "Name", Kind: KindText, Required: true, Aliases: []string{"customer name", "company name", "party name"}},
	{Name: "phone", Label: "Phone", Kind: KindText, Required: true, Aliases: []string{"mobile", "mobile number", "contact", "contact number"}},
	{Name: "email", Label: "Email", Kind: KindText},
	{Name: "gst", Label: "GSTIN", Kind: KindText, Aliases: []string{"gstin", "gst number", "tax id"}},
	{Name: "address", Label: "Address", Kind: KindText},
	{Name: "billing_address", Label: "Billing address", Kind: KindText},
	{Name: "customer_code", Label: "Customer code", Kind: KindText, Aliases: []string{"code", "customer id"}},
	{Name: "type", Label: "Type", Kind: KindEnum, Allowed: []string{"company", "customer", "supplier", "facilitator", "contact"}, Default: "customer"},
	{Name: "status", Label: "Status", Kind: KindEnum, Allowed: []string{"active", "inactive"}, Default: "active"},
	{Name: "payment_terms_days", Label: "Payment terms (days)", Kind: KindInt, Aliases: []string{"payment terms", "credit days"}},
}

var routeFields = []Field{
	{Name: "source", Label: "Source", Kind: KindText, Required: true, Aliases: []string{"origin", "from", "from city"}},
	{Name: "destination", Label: "Destination", Kind: KindText, Required: true, Aliases: []string{"to", "to city", "dest"}},
	{Name: "distance", Label: "Distance (km)", Kind: KindFloat, Required: true, Aliases: []string{"distance km", "km", "miles"}},
	{Name: "estimated_hours", Label: "Estimated hours", Kind: KindFloat, Required: true, Aliases: []string{"hours", "duration", "transit hours"}},
	{Name: "standard_fare", Label: "Standard fare", Kind: KindFloat, Required: true, Aliases: []string{"fare", "base fare", "rate"}},
	{Name: "reverse_distance", Label: "Reverse distance (km)", Kind: KindFloat},
	{Name: "reverse_standard_fare", Label: "Reverse standard fare", Kind: KindFloat},
	{Name: "direction", Label: "Direction", Kind: KindEnum, Allowed: []string{"oneway", "bidirectional"}, Default: "oneway"},
	{Name: "remarks", Label: "Remarks", Kind: KindText},
}

var freightRateFields = []Field{
	{Name: "contract_number", Label: "Contract number", Kind: KindText, Required: true, Aliases: []string{"contract", "contract no", "contract id"}},
	{Name: "name", Label: "Rate card name", Kind: KindText, Required: true, Aliases: []string{"rate card", "rate card name", "title"}},
	{Name: "vehicle_type", Label: "Vehicle type", Kind: KindText, Aliases: []string{"vehicle category"}},
	{Name: "billing_basis", Label: "Billing basis", Kind: KindEnum, Allowed: []string{"PER_KM", "PER_KG", "PER_TON", "PER_TON_KM", "FLAT"}, Upper: true, Default: "PER_KM", Aliases: []string{"basis", "billing type"}},
	{Name: "rate", Label: "Rate", Kind: KindFloat, Required: true, Aliases: []string{"freight rate", "amount"}},
	{Name: "min_charge", Label: "Minimum charge", Kind: KindFloat, Aliases: []string{"minimum charge", "min amount"}},
	{Name: "free_detention_hours", Label: "Free detention hours", Kind: KindFloat, Aliases: []string{"free hours", "detention free hours"}},
	{Name: "detention_rate_per_hour", Label: "Detention rate/hour", Kind: KindFloat, Aliases: []string{"detention rate"}},
	{Name: "effective_from", Label: "Effective from", Kind: KindDate},
	{Name: "effective_to", Label: "Effective to", Kind: KindDate},
}

// Fields returns the importable columns of an entity.
func Fields(e EntityType) []Field {
	switch e {
	case EntityVehicle:
		return vehicleFields
	case EntityDriver:
		return driverFields
	case EntityCustomer:
		return customerFields
	case EntityRoute:
		return routeFields
	case EntityFreightRate:
		return freightRateFields
	}
	return nil
}

// FieldByName finds one field in the entity catalog.
func FieldByName(e EntityType, name string) (Field, bool) {
	for _, f := range Fields(e) {
		if f.Name == name {
			return f, true
		}
	}
	return Field{}, false
}

// Options holds per-template import behavior stored in options_json.
type Options struct {
	DateFormat string `json:"date_format,omitempty"`
	DedupeKey  string `json:"dedupe_key,omitempty"`
	UpdateMode string `json:"update_mode,omitempty"` // skip | update
}

// Normalized fills defaults.
func (o Options) Normalized() Options {
	if o.DateFormat == "" {
		o.DateFormat = "YYYY-MM-DD"
	}
	if o.UpdateMode == "" {
		o.UpdateMode = "skip"
	}
	return o
}

// Validate checks template options against the entity catalog.
func (o Options) Validate(e EntityType) error {
	n := o.Normalized()
	if _, ok := DateLayouts[n.DateFormat]; !ok {
		return errors.New("unsupported date format")
	}
	if n.UpdateMode != "skip" && n.UpdateMode != "update" {
		return errors.New("update mode must be skip or update")
	}
	if n.DedupeKey != "" {
		if _, ok := FieldByName(e, n.DedupeKey); !ok {
			return errors.New("dedupe key is not a field of this entity")
		}
		if !contains(DedupeFields(e), n.DedupeKey) {
			return errors.New("dedupe key is not a natural-key column of this entity")
		}
	}
	return nil
}

// DateLayouts maps the UI format names to Go layouts.
var DateLayouts = map[string]string{
	"YYYY-MM-DD":  "2006-01-02",
	"DD/MM/YYYY":  "02/01/2006",
	"DD-MM-YYYY":  "02-01-2006",
	"MM/DD/YYYY":  "01/02/2006",
	"YYYY/MM/DD":  "2006/01/02",
	"DD-MMM-YYYY": "02-Jan-2006",
}

// Template is a saved header->field mapping plus options.
type Template struct {
	ID         string
	TenantID   string
	Name       string
	EntityType EntityType
	FileFormat string
	ColumnMap  map[string]string
	Options    Options
	Version    int
	IsActive   bool
	CreatedBy  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Job statuses. The migration's CHECK is authoritative; there is no separate
// "ready" status: a job in validating with valid_rows > 0 is ready to commit.
const (
	StatusQueued     = "queued"
	StatusParsing    = "parsing"
	StatusValidating = "validating"
	StatusImporting  = "importing"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
)

// Job is one uploaded file being mapped, validated and committed.
type Job struct {
	ID           string
	TenantID     string
	TemplateID   string
	EntityType   EntityType
	SourceFile   string
	Status       string
	TotalRows    int
	ValidRows    int
	ErrorRows    int
	ImportedRows int
	ErrorMessage string
	StartedAt    *time.Time
	FinishedAt   *time.Time
	CreatedBy    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Ready reports whether the job can be committed.
func (j *Job) Ready() bool { return j.Status == StatusValidating && j.ValidRows > 0 }

// Row statuses from the migration CHECK.
const (
	RowPending  = "pending"
	RowValid    = "valid"
	RowInvalid  = "invalid"
	RowImported = "imported"
	RowSkipped  = "skipped"
)

// ValidationError is one per-field problem on a staged row.
type ValidationError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Error lets a ValidationError travel as an error value.
func (e ValidationError) Error() string { return e.Field + ": " + e.Message }

// Row is one staged spreadsheet record.
type Row struct {
	ID         string
	TenantID   string
	JobID      string
	RowNumber  int
	Status     string
	Raw        map[string]string
	Normalized map[string]string
	Errors     []ValidationError
	EntityID   string
	CreatedAt  time.Time
}

// MasterWriter is the seam to the existing master domain services. The import
// package never writes master tables itself.
type MasterWriter interface {
	Create(ctx context.Context, entity EntityType, fields map[string]string) (string, error)
	Update(ctx context.Context, entity EntityType, id string, fields map[string]string) error
}

// Repository errors surfaced to the application layer.
var (
	ErrNotFound    = errors.New("import record not found")
	ErrInvalid     = errors.New("invalid import input")
	ErrState       = errors.New("import job is not in a state that allows this action")
	ErrCancelled   = errors.New("import job was cancelled")
	ErrUnsupported = errors.New("unsupported import format")
)
