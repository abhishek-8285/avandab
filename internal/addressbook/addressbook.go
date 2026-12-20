// Package addressbook is the reusable pickup/drop/contact location directory:
// tenant-scoped entries per party (customer, facility, driver, vendor, other),
// free-form tags, a usage ledger that keeps per-entry counters in the same
// transaction as the event, and the analytics the directory ranks on.
package addressbook

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrNotFound is returned for missing entries and for entries that belong
	// to another tenant (existence is never leaked across tenants).
	ErrNotFound = errors.New("address book entry not found")
	// ErrTenantRequired means the caller had no resolved tenant.
	ErrTenantRequired = errors.New("tenant id required")
	// ErrValidation wraps every rejected input.
	ErrValidation = errors.New("invalid address book entry")
)

// PartyType is who an entry belongs to.
type PartyType string

const (
	PartyCustomer PartyType = "customer"
	PartyFacility PartyType = "facility"
	PartyDriver   PartyType = "driver"
	PartyVendor   PartyType = "vendor"
	PartyOther    PartyType = "other"
)

func (p PartyType) Valid() bool {
	switch p {
	case PartyCustomer, PartyFacility, PartyDriver, PartyVendor, PartyOther:
		return true
	}
	return false
}

// UsageContext is what recorded the usage.
type UsageContext string

const (
	UsageBooking UsageContext = "booking"
	UsageTrip    UsageContext = "trip"
	UsageManual  UsageContext = "manual"
)

func (u UsageContext) Valid() bool {
	switch u {
	case UsageBooking, UsageTrip, UsageManual:
		return true
	}
	return false
}

// Entry is one address book row plus its tags.
type Entry struct {
	ID           string     `json:"id"`
	TenantID     string     `json:"tenant_id"`
	PartyType    PartyType  `json:"party_type"`
	CustomerID   string     `json:"customer_id,omitempty"`
	FacilityID   string     `json:"facility_id,omitempty"`
	Label        string     `json:"label"`
	ContactName  string     `json:"contact_name"`
	ContactPhone string     `json:"contact_phone"`
	ContactEmail string     `json:"contact_email"`
	AddressLine1 string     `json:"address_line1"`
	AddressLine2 string     `json:"address_line2"`
	City         string     `json:"city"`
	State        string     `json:"state"`
	Pincode      string     `json:"pincode"`
	Country      string     `json:"country"`
	Latitude     *float64   `json:"latitude,omitempty"`
	Longitude    *float64   `json:"longitude,omitempty"`
	IsDefault    bool       `json:"is_default"`
	IsActive     bool       `json:"is_active"`
	UsageCount   int64      `json:"usage_count"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	Tags         []string   `json:"tags,omitempty"`
}

// EntryInput is the create/update payload.
type EntryInput struct {
	PartyType    PartyType
	CustomerID   string
	FacilityID   string
	Label        string
	ContactName  string
	ContactPhone string
	ContactEmail string
	AddressLine1 string
	AddressLine2 string
	City         string
	State        string
	Pincode      string
	Country      string
	Latitude     *float64
	Longitude    *float64
	IsDefault    bool
	Tags         []string
}

// NormalizeAndValidate trims, canonicalizes the party reference and rejects
// incomplete entries. Mutates the receiver so callers persist the normalized
// form.
func (in *EntryInput) NormalizeAndValidate() error {
	in.Label = strings.TrimSpace(in.Label)
	in.ContactName = strings.TrimSpace(in.ContactName)
	in.ContactPhone = strings.TrimSpace(in.ContactPhone)
	in.ContactEmail = strings.TrimSpace(strings.ToLower(in.ContactEmail))
	in.AddressLine1 = strings.TrimSpace(in.AddressLine1)
	in.AddressLine2 = strings.TrimSpace(in.AddressLine2)
	in.City = strings.TrimSpace(in.City)
	in.State = strings.TrimSpace(in.State)
	in.Pincode = strings.TrimSpace(in.Pincode)
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	in.CustomerID = strings.TrimSpace(in.CustomerID)
	in.FacilityID = strings.TrimSpace(in.FacilityID)
	if in.Country == "" {
		in.Country = "IN"
	}

	if !in.PartyType.Valid() {
		return fmt.Errorf("%w: unknown party type %q", ErrValidation, in.PartyType)
	}
	switch in.PartyType {
	case PartyCustomer:
		if in.CustomerID == "" {
			return fmt.Errorf("%w: customer is required for a customer entry", ErrValidation)
		}
		in.FacilityID = ""
	case PartyFacility:
		if in.FacilityID == "" {
			return fmt.Errorf("%w: facility is required for a facility entry", ErrValidation)
		}
		in.CustomerID = ""
	}

	if in.AddressLine1 == "" && in.City == "" && in.ContactName == "" && in.ContactPhone == "" {
		return fmt.Errorf("%w: address or contact details are required", ErrValidation)
	}
	if in.ContactEmail != "" && !strings.Contains(in.ContactEmail, "@") {
		return fmt.Errorf("%w: contact email is not valid", ErrValidation)
	}
	if in.Latitude != nil && (*in.Latitude < -90 || *in.Latitude > 90) {
		return fmt.Errorf("%w: latitude out of range", ErrValidation)
	}
	if in.Longitude != nil && (*in.Longitude < -180 || *in.Longitude > 180) {
		return fmt.Errorf("%w: longitude out of range", ErrValidation)
	}
	if len(in.Label) > 120 || len(in.AddressLine1) > 240 || len(in.City) > 120 {
		return fmt.Errorf("%w: field too long", ErrValidation)
	}

	tags, err := NormalizeTags(in.Tags)
	if err != nil {
		return err
	}
	in.Tags = tags
	return nil
}

// NormalizeTags lowercases, trims, de-duplicates and caps a tag list.
func NormalizeTags(tags []string) ([]string, error) {
	const maxTags = 20
	const maxTagLen = 40
	seen := make(map[string]bool, len(tags))
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		tag := strings.ToLower(strings.TrimSpace(raw))
		if tag == "" || seen[tag] {
			continue
		}
		if len(tag) > maxTagLen {
			return nil, fmt.Errorf("%w: tag %q is longer than %d characters", ErrValidation, tag, maxTagLen)
		}
		seen[tag] = true
		out = append(out, tag)
	}
	if len(out) > maxTags {
		return nil, fmt.Errorf("%w: at most %d tags per entry", ErrValidation, maxTags)
	}
	return out, nil
}

// ListFilter drives the directory search.
type ListFilter struct {
	PartyType       PartyType
	CustomerID      string
	FacilityID      string
	Tag             string
	Query           string
	IncludeArchived bool
	Limit           int
	Offset          int
}

// UsageEvent is appended to the ledger and folded into the entry counters.
type UsageEvent struct {
	ContextType string
	ContextID   string
	Role        string
	UserID      string
	UsedAt      time.Time
}

// NormalizeAndValidate defaults the context to manual and rejects unknown
// contexts; booking/trip events must name the record they came from.
func (e *UsageEvent) NormalizeAndValidate() error {
	e.ContextType = strings.ToLower(strings.TrimSpace(e.ContextType))
	if e.ContextType == "" {
		e.ContextType = string(UsageManual)
	}
	ctx := UsageContext(e.ContextType)
	if !ctx.Valid() {
		return fmt.Errorf("%w: unknown usage context %q", ErrValidation, e.ContextType)
	}
	e.ContextID = strings.TrimSpace(e.ContextID)
	e.Role = strings.TrimSpace(strings.ToLower(e.Role))
	e.UserID = strings.TrimSpace(e.UserID)
	if len(e.Role) > 40 {
		return fmt.Errorf("%w: usage role too long", ErrValidation)
	}
	if ctx != UsageManual && e.ContextID == "" {
		return fmt.Errorf("%w: context id is required for %s usage", ErrValidation, ctx)
	}
	if e.UsedAt.IsZero() {
		e.UsedAt = time.Now().UTC()
	}
	return nil
}

// CustomerUsage is one row of the per-customer analytics table.
type CustomerUsage struct {
	CustomerID   string     `json:"customer_id"`
	CustomerName string     `json:"customer_name"`
	EntryCount   int        `json:"entry_count"`
	UsageCount   int64      `json:"usage_count"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
}

// Summary is the analytics header.
type Summary struct {
	ActiveEntries   int   `json:"active_entries"`
	ArchivedEntries int   `json:"archived_entries"`
	TotalUsage      int64 `json:"total_usage"`
	TagCount        int   `json:"tag_count"`
	DormantEntries  int   `json:"dormant_entries"`
}

// PartyOption is a customer/facility choice in the entry form.
type PartyOption struct {
	ID   string
	Name string
}

// Parties are the tenant's reference options for the entry form.
type Parties struct {
	Customers  []PartyOption
	Facilities []PartyOption
}
