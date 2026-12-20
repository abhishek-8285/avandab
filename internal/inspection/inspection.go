// Package inspection implements paperless pre/post-trip vehicle inspections:
// versioned templates, inspection runs with snapshotted items, photo evidence
// and e-signatures (migration 00219).
package inspection

import (
	"errors"
	"time"
)

// Domain errors. Callers map them to HTTP statuses.
var (
	ErrNotFound      = errors.New("inspection: not found")
	ErrTemplateInUse = errors.New("inspection: template already used by an inspection; create a new version")
	ErrInvalidState  = errors.New("inspection: invalid state for this operation")
	ErrValidation    = errors.New("inspection: validation failed")
)

// Option is a selectable master row (vehicle, driver) for the inspection forms.
type Option struct {
	ID    string
	Label string
}

// Asset classes, inspection types, item types, severities and statuses mirror
// the CHECK constraints of migration 00219.
var (
	assetClasses = map[string]bool{
		"prime_mover": true, "trailer": true, "equipment": true,
		"bus": true, "car": true, "other": true,
	}
	inspectionTypes = map[string]bool{
		"pre_trip": true, "post_trip": true, "periodic": true,
		"safety": true, "incident": true, "other": true,
	}
	itemTypes = map[string]bool{
		"pass_fail": true, "yes_no": true, "numeric": true,
		"text": true, "photo": true, "signature": true,
	}
	failSeverities = map[string]bool{
		"low": true, "medium": true, "high": true, "critical": true,
	}
	mediaTypes = map[string]bool{
		"photo": true, "video": true, "signature": true,
		"document": true, "audio": true,
	}
)

// Template is a versioned inspection checklist. A template referenced by any
// inspection is immutable; edits become a new version.
type Template struct {
	ID             string         `json:"id"`
	TenantID       string         `json:"tenant_id"`
	Name           string         `json:"name"`
	AssetClass     string         `json:"asset_class"`
	InspectionType string         `json:"inspection_type"`
	Version        int            `json:"version"`
	Active         bool           `json:"active"`
	Description    string         `json:"description"`
	CreatedBy      string         `json:"created_by,omitempty"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	Items          []TemplateItem `json:"items,omitempty"`
}

// TemplateItem is one checklist line. Flags are copied into the run's
// validation at submit time (the template cannot change once used).
type TemplateItem struct {
	ID            string    `json:"id"`
	TenantID      string    `json:"tenant_id"`
	TemplateID    string    `json:"template_id"`
	Seq           int       `json:"seq"`
	Label         string    `json:"label"`
	ItemType      string    `json:"item_type"`
	Mandatory     bool      `json:"mandatory"`
	PhotoRequired bool      `json:"photo_required"`
	FailSeverity  string    `json:"fail_severity"`
	HelpText      string    `json:"help_text"`
	CreatedAt     time.Time `json:"created_at"`
}

// Inspection is one run of a template against a vehicle (draft → submitted →
// approved/rejected).
type Inspection struct {
	ID                    string           `json:"id"`
	TenantID              string           `json:"tenant_id"`
	TemplateID            string           `json:"template_id"`
	TemplateName          string           `json:"template_name,omitempty"`
	VehicleID             string           `json:"vehicle_id"`
	DriverID              *string          `json:"driver_id,omitempty"`
	TripID                *string          `json:"trip_id,omitempty"`
	Status                string           `json:"status"`
	Result                *string          `json:"result,omitempty"`
	OdometerKM            *float64         `json:"odometer_km,omitempty"`
	EngineHours           *float64         `json:"engine_hours,omitempty"`
	GPSLat                *float64         `json:"gps_lat,omitempty"`
	GPSLng                *float64         `json:"gps_lng,omitempty"`
	DriverSignatureURL    string           `json:"driver_signature_url"`
	InspectorSignatureURL string           `json:"inspector_signature_url"`
	SignedAt              *time.Time       `json:"signed_at,omitempty"`
	ReviewedBy            *string          `json:"reviewed_by,omitempty"`
	ReviewedAt            *time.Time       `json:"reviewed_at,omitempty"`
	ReviewNotes           string           `json:"review_notes"`
	StartedAt             time.Time        `json:"started_at"`
	SubmittedAt           *time.Time       `json:"submitted_at,omitempty"`
	CreatedAt             time.Time        `json:"created_at"`
	UpdatedAt             time.Time        `json:"updated_at"`
	Items                 []InspectionItem `json:"items,omitempty"`
	Media                 []Media          `json:"media,omitempty"`
}

// ResultValue is the overall result as a plain string ("" while pending);
// templates cannot compare a *string with eq.
func (i Inspection) ResultValue() string {
	if i.Result == nil {
		return ""
	}
	return *i.Result
}

// InspectionItem is the snapshot of a template line inside a run: label and
// type are copied at start so later template edits never rewrite history.
type InspectionItem struct {
	ID             string  `json:"id"`
	TenantID       string  `json:"tenant_id"`
	InspectionID   string  `json:"inspection_id"`
	TemplateItemID *string `json:"template_item_id,omitempty"`
	Seq            int     `json:"seq"`
	Label          string  `json:"label"`
	ItemType       string  `json:"item_type"`
	Answer         string  `json:"answer"`
	Passed         *bool   `json:"passed,omitempty"`
	Severity       *string `json:"severity,omitempty"`
	Notes          string  `json:"notes"`
	WorkOrderID    *string `json:"work_order_id,omitempty"`
}

// Media is a stored photo/signature/document reference captured during a run.
type Media struct {
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	InspectionID     string     `json:"inspection_id"`
	InspectionItemID *string    `json:"inspection_item_id,omitempty"`
	FileURL          string     `json:"file_url"`
	MediaType        string     `json:"media_type"`
	CapturedAt       *time.Time `json:"captured_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

// InspectionFilter narrows the tenant-scoped list query.
type InspectionFilter struct {
	TenantID  string
	Status    string
	VehicleID string
	Limit     int
	Offset    int
}

// ValidAssetClass reports whether s is a schema asset class.
func ValidAssetClass(s string) bool { return assetClasses[s] }

// ValidInspectionType reports whether s is a schema inspection type.
func ValidInspectionType(s string) bool { return inspectionTypes[s] }

// ValidItemType reports whether s is a schema item type.
func ValidItemType(s string) bool { return itemTypes[s] }

// ValidFailSeverity reports whether s is a schema severity.
func ValidFailSeverity(s string) bool { return failSeverities[s] }

// ValidMediaType reports whether s is a schema media type.
func ValidMediaType(s string) bool { return mediaTypes[s] }

// Failed reports whether the item was answered as a failure.
func (i InspectionItem) Failed() bool { return i.Passed != nil && !*i.Passed }
