package ptt

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func newID() string { return uuid.NewString() }

// DefaultMaxAttempts caps delivery attempts per message unless Options
// overrides it.
const DefaultMaxAttempts = 5

// Options tunes a Service. Zero values keep the defaults.
type Options struct {
	// Now overrides the clock in tests.
	Now func() time.Time
	// TTL resolves the safe-delivery window per priority.
	TTL func(priority string) time.Duration
	// MaxAttempts caps retries; the counter is persisted on the row.
	MaxAttempts int
}

// Service owns the PTT send/fetch/ack lifecycle.
type Service struct {
	repo *Repository
	opt  Options
}

func NewService(db *sql.DB, opts ...Options) *Service {
	s := &Service{repo: NewRepository(db)}
	if len(opts) > 0 {
		s.opt = opts[0]
	}
	return s
}

func (s *Service) now() time.Time {
	if s.opt.Now != nil {
		return s.opt.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) ttl(priority string) time.Duration {
	if s.opt.TTL != nil {
		return s.opt.TTL(priority)
	}
	switch priority {
	case PriorityUrgent:
		return time.Hour
	case PriorityHigh:
		return 30 * time.Minute
	case PriorityNormal:
		return 15 * time.Minute
	default:
		return 5 * time.Minute
	}
}

func (s *Service) maxAttempts() int {
	if s.opt.MaxAttempts > 0 {
		return s.opt.MaxAttempts
	}
	return DefaultMaxAttempts
}

// decorate fills legacy gaps only: rows written before 00231 have no
// eligible_after/expires_at, so fall back to sent_at and created_at + TTL.
func (s *Service) decorate(m Message) Message {
	if m.EligibleAfter == "" {
		m.EligibleAfter = m.SentAt
	}
	if m.ExpiresAt == "" {
		if created := ParseDBTime(m.CreatedAt); !created.IsZero() {
			m.ExpiresAt = DBTime(created.Add(s.ttl(m.Priority)))
		}
	}
	return m
}

func (s *Service) expired(m Message, now time.Time) bool {
	if exp := ParseDBTime(m.ExpiresAt); !exp.IsZero() {
		return !now.Before(exp)
	}
	created := ParseDBTime(m.CreatedAt)
	if created.IsZero() {
		return false
	}
	return !now.Before(created.Add(s.ttl(m.Priority)))
}

func requireTenant(tenantID string) (string, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return "", ErrTenantRequired
	}
	return tenantID, nil
}

func validPriority(p string) bool {
	switch p {
	case PriorityLow, PriorityNormal, PriorityHigh, PriorityUrgent:
		return true
	}
	return false
}

// SendInput records one PTT message in either direction.
type SendInput struct {
	TenantID        string
	VehicleID       string
	DeviceID        string
	DriverID        string
	TripID          string
	Direction       string
	AudioURL        string
	AudioBytes      int64
	DurationSeconds int64
	Transcript      string
	Language        string
	Priority        string
	IdempotencyKey  string
	// EligibleAfter delays outbound delivery; zero means immediately.
	EligibleAfter time.Time
}

// Send queues a message. A repeated idempotency key returns the original row
// with created=false.
func (s *Service) Send(ctx context.Context, in SendInput) (Message, bool, error) {
	tenantID, err := requireTenant(in.TenantID)
	if err != nil {
		return Message{}, false, err
	}
	vehicleID := strings.TrimSpace(in.VehicleID)
	if vehicleID == "" {
		return Message{}, false, fmt.Errorf("%w: vehicle_id required", ErrValidation)
	}
	direction := strings.ToUpper(strings.TrimSpace(in.Direction))
	if direction != DriverToDispatch && direction != DispatchToDriver {
		return Message{}, false, fmt.Errorf("%w: unknown direction %q", ErrValidation, in.Direction)
	}
	if strings.TrimSpace(in.AudioURL) == "" && strings.TrimSpace(in.Transcript) == "" {
		return Message{}, false, fmt.Errorf("%w: audio_url or transcript required", ErrValidation)
	}
	if in.AudioBytes < 0 || in.DurationSeconds < 0 {
		return Message{}, false, fmt.Errorf("%w: audio_bytes and duration_seconds must be >= 0", ErrValidation)
	}
	priority := strings.ToUpper(strings.TrimSpace(in.Priority))
	if priority == "" {
		priority = PriorityNormal
	}
	if !validPriority(priority) {
		return Message{}, false, fmt.Errorf("%w: unknown priority %q", ErrValidation, in.Priority)
	}
	language := strings.TrimSpace(in.Language)
	if language == "" {
		language = "en"
	}
	now := s.now()
	eligible := in.EligibleAfter
	if eligible.IsZero() {
		eligible = now
	}
	sentAt := ""
	if direction == DriverToDispatch {
		sentAt = DBTime(now)
	}
	m, created, err := s.repo.Insert(ctx, Message{
		ID:              "ptt_" + newID(),
		TenantID:        tenantID,
		VehicleID:       vehicleID,
		DeviceID:        strings.TrimSpace(in.DeviceID),
		DriverID:        strings.TrimSpace(in.DriverID),
		TripID:          strings.TrimSpace(in.TripID),
		Direction:       direction,
		AudioURL:        strings.TrimSpace(in.AudioURL),
		AudioBytes:      in.AudioBytes,
		DurationSeconds: in.DurationSeconds,
		Transcript:      in.Transcript,
		Language:        language,
		Priority:        priority,
		IdempotencyKey:  strings.TrimSpace(in.IdempotencyKey),
		SentAt:          sentAt,
		EligibleAfter:   DBTime(eligible),
		ExpiresAt:       DBTime(now.Add(s.ttl(priority))),
	})
	if err != nil {
		return Message{}, false, err
	}
	return s.decorate(m), created, nil
}

// FetchNext claims the next eligible outbound message for a vehicle,
// cancelling rows whose safe-delivery window already closed.
func (s *Service) FetchNext(ctx context.Context, tenantID, vehicleID string) (Message, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Message{}, err
	}
	vehicleID = strings.TrimSpace(vehicleID)
	if vehicleID == "" {
		return Message{}, fmt.Errorf("%w: vehicle_id required", ErrValidation)
	}
	now := s.now()
	nowStr := DBTime(now)
	for i := 0; i < 10; i++ {
		next, err := s.repo.NextQueued(ctx, tenantID, vehicleID, nowStr)
		if err != nil {
			return Message{}, err
		}
		if s.expired(next, now) {
			if _, err := s.repo.UpdateStatus(ctx, tenantID, next.ID, StatusQueued, StatusCancelled, nowStr); err != nil && err != ErrIllegalStatus {
				return Message{}, err
			}
			continue
		}
		claimed, err := s.repo.Claim(ctx, tenantID, next.ID, nowStr)
		if err != nil {
			return Message{}, err
		}
		return s.decorate(claimed), nil
	}
	return Message{}, ErrNotFound
}

// Ack records device delivery/playback. Status is DELIVERED, PLAYED or
// FAILED.
func (s *Service) Ack(ctx context.Context, tenantID, id, status string) (Message, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Message{}, err
	}
	to := strings.ToUpper(strings.TrimSpace(status))
	switch to {
	case StatusDelivered, StatusPlayed, StatusFailed:
	default:
		return Message{}, fmt.Errorf("%w: status must be DELIVERED, PLAYED or FAILED", ErrValidation)
	}
	m, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return Message{}, err
	}
	if m.Status == to {
		return s.decorate(m), nil
	}
	if s.expired(m, s.now()) {
		if CanTransition(m.Status, StatusCancelled) {
			_, _ = s.repo.UpdateStatus(ctx, tenantID, id, m.Status, StatusCancelled, DBTime(s.now()))
		}
		return Message{}, ErrExpired
	}
	if !CanTransition(m.Status, to) {
		return Message{}, fmt.Errorf("%w: %s -> %s", ErrIllegalStatus, m.Status, to)
	}
	updated, err := s.repo.UpdateStatus(ctx, tenantID, id, m.Status, to, DBTime(s.now()))
	if err != nil {
		return Message{}, err
	}
	return s.decorate(updated), nil
}

// Retry re-queues a failed message while the persisted attempt count is below
// the configured cap.
func (s *Service) Retry(ctx context.Context, tenantID, id string) (Message, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Message{}, err
	}
	now := s.now()
	m, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return Message{}, err
	}
	if s.expired(m, now) {
		if CanTransition(m.Status, StatusCancelled) {
			_, _ = s.repo.UpdateStatus(ctx, tenantID, id, m.Status, StatusCancelled, DBTime(now))
		}
		return Message{}, ErrExpired
	}
	if !CanTransition(m.Status, StatusQueued) {
		return Message{}, fmt.Errorf("%w: %s -> %s", ErrIllegalStatus, m.Status, StatusQueued)
	}
	if m.Attempts >= s.maxAttempts() {
		return Message{}, fmt.Errorf("%w: %d attempts", ErrRetriesExhausted, m.Attempts)
	}
	updated, err := s.repo.Requeue(ctx, tenantID, id, m.Status, DBTime(now))
	if err != nil {
		return Message{}, err
	}
	return s.decorate(updated), nil
}

func (s *Service) Get(ctx context.Context, tenantID, id string) (Message, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return Message{}, err
	}
	m, err := s.repo.Get(ctx, tenantID, id)
	if err != nil {
		return Message{}, err
	}
	return s.decorate(m), nil
}

func (s *Service) List(ctx context.Context, tenantID string, f ListFilter) ([]Message, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	items, err := s.repo.List(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i] = s.decorate(items[i])
	}
	return items, nil
}
