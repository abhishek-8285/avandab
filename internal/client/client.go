// Package client owns the 3PL client hierarchy: a client is a
// customer-of-customer under a tenant with its own billing profile,
// agreements and white-label portal branding. Every read/write is
// tenant-scoped; portal logins are pinned to one client through
// customer_users.client_id.
package client

import (
	"errors"
	"strings"
	"time"
)

var (
	ErrNotFound        = errors.New("client not found")
	ErrContractExpired = errors.New("client contract expired or missing")
	ErrInvalidInput    = errors.New("invalid client input")
)

const (
	StatusActive   = "active"
	StatusInactive = "inactive"

	ContractActive    = "active"
	ContractExpired   = "expired"
	ContractCancelled = "cancelled"

	BillingWeekly      = "weekly"
	BillingFortnightly = "fortnightly"
	BillingMonthly     = "monthly"
	BillingQuarterly   = "quarterly"
)

// BillingProfile is the invoice-facing identity and credit terms.
type BillingProfile struct {
	Name         string  `json:"name"`
	Email        string  `json:"email"`
	Address      string  `json:"address"`
	GSTIN        string  `json:"gstin"`
	BillingCycle string  `json:"billing_cycle"`
	CreditLimit  float64 `json:"credit_limit"`
}

// ContractTerms is the client-level agreement window (individual agreements
// live in client_contracts and carry their own validity).
type ContractTerms struct {
	ValidFrom *time.Time `json:"valid_from,omitempty"`
	ValidTo   *time.Time `json:"valid_to,omitempty"`
}

// Branding is the white-label identity shown on this client's portal.
type Branding struct {
	Name    string `json:"name"`
	LogoURL string `json:"logo_url"`
	Color   string `json:"color"`
}

// Client is a 3PL customer-of-customer.
type Client struct {
	ID             string         `json:"id"`
	TenantID       string         `json:"tenant_id"`
	Code           string         `json:"code"`
	Name           string         `json:"name"`
	BillingProfile BillingProfile `json:"billing_profile"`
	ContractTerms  ContractTerms  `json:"contract_terms"`
	Branding       Branding       `json:"branding"`
	Status         string         `json:"status"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	Contacts       []Contact      `json:"contacts,omitempty"`
	Contracts      []Contract     `json:"contracts,omitempty"`
}

// Contact is a person at the client; UserID links a portal login.
type Contact struct {
	ID        string    `json:"id"`
	ClientID  string    `json:"client_id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Phone     string    `json:"phone"`
	Role      string    `json:"role"`
	UserID    *string   `json:"user_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Contract is one agreement for a client. A nil ValidTo means open-ended.
type Contract struct {
	ID              string     `json:"id"`
	ClientID        string     `json:"client_id"`
	AgreementNumber string     `json:"agreement_number"`
	Name            string     `json:"name"`
	ValidFrom       time.Time  `json:"valid_from"`
	ValidTo         *time.Time `json:"valid_to,omitempty"`
	RateCardID      *string    `json:"rate_card_id,omitempty"`
	Status          string     `json:"status"`
	Notes           string     `json:"notes"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// CreateClientInput is the writable client surface.
type CreateClientInput struct {
	Code              string     `json:"code"`
	Name              string     `json:"name"`
	BillingName       string     `json:"billing_name"`
	BillingEmail      string     `json:"billing_email"`
	BillingAddress    string     `json:"billing_address"`
	GSTIN             string     `json:"gstin"`
	BillingCycle      string     `json:"billing_cycle"`
	CreditLimit       float64    `json:"credit_limit"`
	ContractValidFrom *time.Time `json:"contract_valid_from,omitempty"`
	ContractValidTo   *time.Time `json:"contract_valid_to,omitempty"`
	BrandName         string     `json:"brand_name"`
	BrandLogoURL      string     `json:"brand_logo_url"`
	BrandColor        string     `json:"brand_color"`
	Status            string     `json:"status"`
}

// Validate enforces the minimum identity and closed enum sets.
func (in *CreateClientInput) Validate() error {
	in.Code = strings.ToUpper(strings.TrimSpace(in.Code))
	in.Name = strings.TrimSpace(in.Name)
	if in.Code == "" || in.Name == "" {
		return ErrInvalidInput
	}
	switch in.BillingCycle {
	case "":
		in.BillingCycle = BillingMonthly
	case BillingWeekly, BillingFortnightly, BillingMonthly, BillingQuarterly:
	default:
		return ErrInvalidInput
	}
	switch in.Status {
	case "":
		in.Status = StatusActive
	case StatusActive, StatusInactive:
	default:
		return ErrInvalidInput
	}
	if in.CreditLimit < 0 {
		return ErrInvalidInput
	}
	if in.ContractValidFrom != nil && in.ContractValidTo != nil && in.ContractValidTo.Before(*in.ContractValidFrom) {
		return ErrInvalidInput
	}
	return nil
}

// CreateContractInput is one agreement window for a client.
type CreateContractInput struct {
	AgreementNumber string     `json:"agreement_number"`
	Name            string     `json:"name"`
	ValidFrom       time.Time  `json:"valid_from"`
	ValidTo         *time.Time `json:"valid_to,omitempty"`
	RateCardID      *string    `json:"rate_card_id,omitempty"`
	Notes           string     `json:"notes"`
}

func (in *CreateContractInput) Validate() error {
	in.AgreementNumber = strings.ToUpper(strings.TrimSpace(in.AgreementNumber))
	if in.AgreementNumber == "" || in.ValidFrom.IsZero() {
		return ErrInvalidInput
	}
	if in.ValidTo != nil && in.ValidTo.Before(in.ValidFrom) {
		return ErrInvalidInput
	}
	return nil
}

// CreateContactInput adds a client contact (optionally a portal user).
type CreateContactInput struct {
	Name   string `json:"name"`
	Email  string `json:"email"`
	Phone  string `json:"phone"`
	Role   string `json:"role"`
	UserID string `json:"user_id"`
}

// Filter narrows the internal client list.
type Filter struct {
	Status string
	Search string
	Limit  int
	Offset int
}

// MarginRow is revenue minus operating cost for a client/lane bucket.
type MarginRow struct {
	ClientID   string  `json:"client_id"`
	ClientName string  `json:"client_name"`
	Lane       string  `json:"lane"`
	Bookings   int     `json:"bookings"`
	Revenue    float64 `json:"revenue"`
	Cost       float64 `json:"cost"`
	Margin     float64 `json:"margin"`
}

// MarginFilter scopes margin reporting by client and period.
type MarginFilter struct {
	ClientID string
	From     string // YYYY-MM-DD, optional
	To       string // YYYY-MM-DD, optional
}

// BookingRow is the client-detail booking list.
type BookingRow struct {
	ID            string    `json:"id"`
	BookingNumber string    `json:"booking_number"`
	CustomerID    string    `json:"customer_id"`
	RouteID       string    `json:"route_id"`
	Lane          string    `json:"lane"`
	PickupDate    time.Time `json:"pickup_date"`
	Price         float64   `json:"price"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
}

// InvoiceRow is the client-detail invoice list.
type InvoiceRow struct {
	ID            string    `json:"id"`
	InvoiceNumber string    `json:"invoice_number"`
	BookingID     string    `json:"booking_id"`
	Total         float64   `json:"total"`
	PaymentStatus string    `json:"payment_status"`
	CreatedAt     time.Time `json:"created_at"`
}
