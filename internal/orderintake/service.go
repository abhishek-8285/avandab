package orderintake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// BookingRequest is the intake-owned view of a booking creation command. The
// presentation adapter maps it onto the existing booking use case; intake
// never writes the booking tables itself.
type BookingRequest struct {
	TenantID       string
	CustomerID     string
	RouteID        string
	PickupDate     string
	VehicleType    string
	Passengers     int64
	CargoWeight    *float64
	Price          float64
	Notes          string
	IdempotencyKey string
}

// BookingCreator is implemented by the adapter over the booking service.
type BookingCreator interface {
	CreateBooking(ctx context.Context, req BookingRequest) (string, error)
}

// IngestInput is one batch of raw records from a single channel. Rows are
// already decoded (JSON object, CSV record, email payload).
type IngestInput struct {
	TenantID          string
	Channel           string
	Rows              []map[string]any
	Mapping           Mapping // nil = built-in template for the channel
	IdempotencyKey    string  // single-row sources; multi-row keys get a row suffix
	ExternalReference string  // optional override, else taken from the envelope
	CreatedBy         string
	SourceMeta        map[string]string
}

// IngestResult reports why a row resolved to an existing one: Replay means the
// idempotency key matched, Duplicate means the external reference or content
// hash did.
type IngestResult struct {
	Order     *StagingOrder `json:"order"`
	Replay    bool          `json:"replay"`
	Duplicate bool          `json:"duplicate"`
}

// Service standardizes and stages orders and converts them into bookings.
type Service struct {
	repo    *Repository
	creator BookingCreator
	newID   func() string
	now     func() time.Time
}

// NewService wires the store, the booking adapter (nil disables conversion)
// and the id/time seams.
func NewService(repo *Repository, creator BookingCreator, newID func() string, now func() time.Time) *Service {
	if newID == nil {
		newID = func() string { return fmt.Sprintf("oi-%d", time.Now().UnixNano()) }
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{repo: repo, creator: creator, newID: newID, now: now}
}

// Ingest maps, validates, dedupes and stages every row. A validation failure
// is not an error: it stages the row as rejected with typed field errors.
func (s *Service) Ingest(ctx context.Context, in IngestInput) ([]IngestResult, error) {
	in.TenantID = strings.TrimSpace(in.TenantID)
	if in.TenantID == "" {
		return nil, fmt.Errorf("%w: tenant is required", ErrInvalid)
	}
	if !ValidChannel(in.Channel) {
		return nil, fmt.Errorf("%w: unknown channel %q", ErrInvalid, in.Channel)
	}
	if len(in.Rows) == 0 {
		return nil, fmt.Errorf("%w: no rows to ingest", ErrInvalid)
	}
	mapping := in.Mapping
	if mapping == nil {
		mapping = DefaultMapping(in.Channel)
	}
	if err := mapping.Validate(); err != nil {
		return nil, err
	}

	out := make([]IngestResult, 0, len(in.Rows))
	for i, row := range in.Rows {
		key := strings.TrimSpace(in.IdempotencyKey)
		if key != "" && len(in.Rows) > 1 {
			key = fmt.Sprintf("%s:%d", key, i)
		}
		res, err := s.ingestRow(ctx, in, mapping, row, key)
		if err != nil {
			return out, err
		}
		out = append(out, res)
	}
	return out, nil
}

func (s *Service) ingestRow(ctx context.Context, in IngestInput, mapping Mapping, row map[string]any, key string) (IngestResult, error) {
	mapped := MapPayload(mapping, row)
	env, verrs := Normalize(mapped)

	extRef := strings.TrimSpace(in.ExternalReference)
	if extRef == "" {
		extRef = env.ExternalReference
	}
	hash := ContentHash(in.Channel, row)
	if key == "" {
		if extRef != "" {
			key = in.Channel + ":" + extRef
		} else {
			key = hash
		}
	}

	if existing, err := s.repo.FindByIdempotencyKey(ctx, in.TenantID, key); err == nil {
		return IngestResult{Order: existing, Replay: true}, nil
	} else if !errors.Is(err, ErrNotFound) {
		return IngestResult{}, err
	}
	if extRef != "" {
		if existing, err := s.repo.FindActiveByExternalReference(ctx, in.TenantID, in.Channel, extRef); err == nil {
			return IngestResult{Order: existing, Duplicate: true}, nil
		} else if !errors.Is(err, ErrNotFound) {
			return IngestResult{}, err
		}
	}
	if existing, err := s.repo.FindActiveByContentHash(ctx, in.TenantID, hash); err == nil {
		return IngestResult{Order: existing, Duplicate: true}, nil
	} else if !errors.Is(err, ErrNotFound) {
		return IngestResult{}, err
	}

	now := s.now()
	order := &StagingOrder{
		ID:                s.newID(),
		TenantID:          in.TenantID,
		Channel:           in.Channel,
		ExternalReference: extRef,
		IdempotencyKey:    key,
		ContentHash:       hash,
		RawPayload:        row,
		Mapping:           mapping,
		Normalized:        &env,
		Status:            StatusReceived,
		SourceMeta:        in.SourceMeta,
		CreatedBy:         in.CreatedBy,
		ReceivedAt:        now,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	err := s.repo.Insert(ctx, order)
	if isUniqueViolation(err) {
		// Lost the race to a concurrent ingest: return the winner.
		if existing, ferr := s.repo.FindByIdempotencyKey(ctx, in.TenantID, key); ferr == nil {
			return IngestResult{Order: existing, Replay: true}, nil
		}
		if extRef != "" {
			if existing, ferr := s.repo.FindActiveByExternalReference(ctx, in.TenantID, in.Channel, extRef); ferr == nil {
				return IngestResult{Order: existing, Duplicate: true}, nil
			}
		}
		if existing, ferr := s.repo.FindActiveByContentHash(ctx, in.TenantID, hash); ferr == nil {
			return IngestResult{Order: existing, Duplicate: true}, nil
		}
	}
	if err != nil {
		return IngestResult{}, err
	}

	// Standardization is recorded on the same row: received -> validated or
	// rejected, with the typed errors kept for the inbox.
	if len(verrs) == 0 {
		order.Status = StatusValidated
		order.ValidatedAt = &now
	} else {
		order.Status = StatusRejected
		order.Errors = verrs
		order.RejectReason = "validation failed"
	}
	if err := s.repo.Update(ctx, order); err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Order: order}, nil
}

// List returns the tenant's inbox.
func (s *Service) List(ctx context.Context, tenantID, status string, limit, offset int) ([]*StagingOrder, error) {
	return s.repo.List(ctx, tenantID, status, limit, offset)
}

// Counts returns per-status totals for the inbox strip.
func (s *Service) Counts(ctx context.Context, tenantID string) (map[string]int, error) {
	return s.repo.CountByStatus(ctx, tenantID)
}

// Get is tenant-scoped.
func (s *Service) Get(ctx context.Context, tenantID, id string) (*StagingOrder, error) {
	return s.repo.Get(ctx, tenantID, id)
}

// Reject closes a staged row with an operator reason.
func (s *Service) Reject(ctx context.Context, tenantID, id, reason string) (*StagingOrder, error) {
	order, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	if order.Status == StatusConverted {
		return nil, fmt.Errorf("%w: already converted to booking %s", ErrState, order.BookingID)
	}
	if order.Status == StatusRejected {
		return order, nil
	}
	order.Status = StatusRejected
	order.RejectReason = strings.TrimSpace(reason)
	if order.RejectReason == "" {
		order.RejectReason = "rejected by operator"
	}
	if err := s.repo.Update(ctx, order); err != nil {
		return nil, err
	}
	return order, nil
}

// Convert turns a validated row into a booking through BookingCreator and
// links the staging row to the booking id. Unresolvable references reject the
// row with a reason; a booking-service failure keeps it validated for retry
// (the booking idempotency key makes the retry safe).
func (s *Service) Convert(ctx context.Context, tenantID, id string) (*StagingOrder, error) {
	order, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	switch order.Status {
	case StatusConverted:
		return order, nil
	case StatusValidated:
	default:
		return nil, fmt.Errorf("%w: status %s", ErrState, order.Status)
	}
	if order.Normalized == nil {
		return nil, fmt.Errorf("%w: row has no normalized order", ErrState)
	}
	if s.creator == nil {
		return nil, fmt.Errorf("%w: booking conversion is not wired", ErrState)
	}
	env := order.Normalized

	customerID := strings.TrimSpace(env.CustomerID)
	if customerID != "" {
		customerID, err = s.repo.ResolveCustomer(ctx, tenantID, customerID)
	} else {
		customerID, err = s.repo.ResolveCustomer(ctx, tenantID, env.Customer)
	}
	if err != nil {
		return s.rejectUnresolved(ctx, order, "customer", err)
	}
	routeID, err := s.repo.ResolveRoute(ctx, tenantID, env.RouteID, env.PickupAddress, env.DropAddress)
	if err != nil {
		return s.rejectUnresolved(ctx, order, "route", err)
	}

	vehicleType := strings.TrimSpace(env.VehicleType)
	if vehicleType == "" {
		vehicleType = "truck"
	}
	var passengers int64
	if env.Quantity != nil {
		passengers = *env.Quantity
	}
	var price float64
	if env.DeclaredValue != nil {
		price = *env.DeclaredValue
	}

	bookingID, err := s.creator.CreateBooking(ctx, BookingRequest{
		TenantID:       tenantID,
		CustomerID:     customerID,
		RouteID:        routeID,
		PickupDate:     env.RequestedPickupDate,
		VehicleType:    vehicleType,
		Passengers:     passengers,
		CargoWeight:    env.WeightKG,
		Price:          price,
		Notes:          bookingNotes(env),
		IdempotencyKey: "order-intake:" + order.ID,
	})
	if err != nil {
		order.RejectReason = "booking creation failed: " + err.Error()
		_ = s.repo.Update(ctx, order)
		return nil, err
	}

	now := s.now()
	order.Status = StatusConverted
	order.BookingID = bookingID
	order.RejectReason = ""
	order.ConvertedAt = &now
	if err := s.repo.Update(ctx, order); err != nil {
		return nil, err
	}
	return order, nil
}

func (s *Service) rejectUnresolved(ctx context.Context, order *StagingOrder, field string, cause error) (*StagingOrder, error) {
	order.Status = StatusRejected
	order.RejectReason = cause.Error()
	order.Errors = append(order.Errors, FieldError{Field: field, Code: "unresolved", Message: cause.Error()})
	if err := s.repo.Update(ctx, order); err != nil {
		return nil, err
	}
	return order, cause
}

func bookingNotes(e *Envelope) string {
	var parts []string
	if e.ExternalReference != "" {
		parts = append(parts, "Order "+e.ExternalReference)
	}
	if e.CargoDescription != "" {
		parts = append(parts, e.CargoDescription)
	}
	if e.Consignor != "" {
		parts = append(parts, "Consignor: "+e.Consignor)
	}
	if e.Consignee != "" {
		parts = append(parts, "Consignee: "+e.Consignee)
	}
	if e.Notes != "" {
		parts = append(parts, e.Notes)
	}
	return strings.Join(parts, " | ")
}
