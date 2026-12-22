package client

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"time"
)

// Service is the application facade for the client hierarchy and the
// config-gated booking contract check.
type Service struct {
	repo *Repository
	now  func() time.Time
}

// NewService wires the service over the application database.
func NewService(db *sql.DB) *Service {
	return &Service{repo: NewRepository(db), now: time.Now}
}

// WithClock overrides the clock (tests).
func (s *Service) WithClock(now func() time.Time) *Service {
	s.now = now
	return s
}

// ContractGateEnabled reports whether new bookings are checked against the
// client's agreement validity. Default off: existing tenants without client
// contracts keep booking. Enable with CLIENT_CONTRACT_GATE=true.
func ContractGateEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLIENT_CONTRACT_GATE"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// CheckClientContract blocks a booking for a client whose agreements are all
// expired (or outside their validity window). A client with no agreements at
// all is treated as not yet onboarded to contract management and allowed.
func (s *Service) CheckClientContract(ctx context.Context, tenantID, clientID string) error {
	if s == nil || strings.TrimSpace(clientID) == "" || !ContractGateEnabled() {
		return nil
	}
	hasAny, err := s.repo.HasAnyContract(ctx, tenantID, clientID)
	if err != nil {
		return err
	}
	if !hasAny {
		return nil
	}
	ok, err := s.repo.HasValidContract(ctx, tenantID, clientID, s.now())
	if err != nil {
		return err
	}
	if !ok {
		return ErrContractExpired
	}
	return nil
}

// List returns the tenant's clients.
func (s *Service) List(ctx context.Context, tenantID string, f Filter) ([]Client, int, error) {
	return s.repo.List(ctx, tenantID, f)
}

// Get returns one tenant-owned client.
func (s *Service) Get(ctx context.Context, tenantID, id string) (*Client, error) {
	return s.repo.Get(ctx, tenantID, id)
}

// Detail returns client, contracts, bookings, invoices and margin.
func (s *Service) Detail(ctx context.Context, tenantID, id string) (*Detail, error) {
	return s.repo.Detail(ctx, tenantID, id)
}

// Create adds a client for the tenant.
func (s *Service) Create(ctx context.Context, tenantID string, in CreateClientInput) (*Client, error) {
	return s.repo.Create(ctx, tenantID, in)
}

// AddContract adds a validity window (optionally bound to a rate card).
func (s *Service) AddContract(ctx context.Context, tenantID, clientID string, in CreateContractInput) (*Contract, error) {
	return s.repo.AddContract(ctx, tenantID, clientID, in)
}

// AddContact adds a client contact.
func (s *Service) AddContact(ctx context.Context, tenantID, clientID string, in CreateContactInput) (*Contact, error) {
	return s.repo.AddContact(ctx, tenantID, clientID, in)
}

// LinkPortalUser pins a portal login to one client.
func (s *Service) LinkPortalUser(ctx context.Context, tenantID, clientID, userID string) error {
	return s.repo.LinkPortalUser(ctx, tenantID, clientID, userID)
}

// Margin reports revenue, cost and margin by client/lane.
func (s *Service) Margin(ctx context.Context, tenantID string, f MarginFilter) ([]MarginRow, error) {
	return s.repo.Margin(ctx, tenantID, f)
}

// BrandForUser resolves the client white-label for a portal user.
func (s *Service) BrandForUser(ctx context.Context, tenantID, userID string) (Branding, bool, error) {
	return s.repo.BrandForUser(ctx, tenantID, userID)
}
