package epod

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
)

func newID() string { return uuid.NewString() }

// Alerter raises canonical alerts through the existing alerts pipeline. It is
// optional: without one (tests, degraded deployments) exceptions are still
// recorded and escalated, they just do not fan out notifications.
type Alerter interface {
	RaiseException(ctx context.Context, e *Exception) error
	RaiseSLABreach(ctx context.Context, e *Exception) error
}

// Observation is what the POD submission path knows when it hands the
// submission to the detector.
type Observation struct {
	TripID       string
	StopID       string
	PODURL       string
	SignatureURL string
	// OTPVerified is true only when the stop required no OTP or the supplied
	// OTP matched; a failed OTP attempt is observed with false.
	OTPVerified bool
	PODLat      *float64
	PODLng      *float64
	// BookedQuantity/DeliveredQuantity are 0 when the caller has no quantity
	// data; the shortfall rule is skipped unless booked > 0.
	BookedQuantity    float64
	DeliveredQuantity float64
	Attachments       []Attachment
	// PriorPOD is the pre-submission reading from StopHasPOD.
	PriorPOD bool
}

// Service is the ePOD exception agent's application layer.
type Service struct {
	repo    *Repository
	alerter Alerter
	clock   func() time.Time
}

func NewService(db *sql.DB) *Service {
	return &Service{repo: NewRepository(db), clock: func() time.Time { return time.Now().UTC() }}
}

// WithAlerter wires the alerts pipeline. Nil is accepted and disables fan-out.
func (s *Service) WithAlerter(a Alerter) *Service {
	s.alerter = a
	return s
}

// SetClock injects time for deterministic tests (SLA, timestamps).
func (s *Service) SetClock(now func() time.Time) {
	if now != nil {
		s.clock = now
	}
}

func (s *Service) now() time.Time { return s.clock().UTC() }

// StopHasPOD reports whether the stop already had a verified POD before the
// current submission. Called by the POD handler before saving so a second POD
// is still recognizable afterwards.
func (s *Service) StopHasPOD(ctx context.Context, tripID, stopID string) (bool, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return false, err
	}
	return s.repo.PriorPODExists(ctx, tenant, tripID, stopID)
}

// EvaluateSubmission runs the deterministic rules for one POD attempt,
// persists each new exception (deduped per stop+type), derives accountability,
// sets the SLA follow-up due date and raises high/critical ones on the alert
// pipeline. Re-evaluating the same submission creates nothing new.
func (s *Service) EvaluateSubmission(ctx context.Context, obs Observation) ([]Exception, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	if obs.StopID == "" {
		return nil, fmt.Errorf("epod: stop id required")
	}
	stop, err := s.repo.StopContext(ctx, tenant, obs.TripID, obs.StopID)
	if err != nil {
		return nil, err
	}
	priorPhoto, priorSig, err := s.repo.ExistingHashes(ctx, tenant, obs.StopID)
	if err != nil {
		return nil, err
	}

	now := s.now()
	sub := Submission{
		TripID:             obs.TripID,
		StopID:             obs.StopID,
		PODURL:             obs.PODURL,
		SignatureURL:       obs.SignatureURL,
		OTPRequired:        stop.OTPRequired,
		OTPVerified:        obs.OTPVerified,
		StopLat:            stop.StopLat,
		StopLng:            stop.StopLng,
		PODLat:             obs.PODLat,
		PODLng:             obs.PODLng,
		ArrivedAt:          stop.ActualArrival,
		PlannedArrival:     stop.PlannedArrival,
		PODAt:              now,
		BookedQuantity:     obs.BookedQuantity,
		DeliveredQuantity:  obs.DeliveredQuantity,
		PriorPOD:           obs.PriorPOD,
		Attachments:        obs.Attachments,
		PriorPhotoHashes:   priorPhoto,
		PriorSignatureHash: priorSig,
	}

	created := make([]Exception, 0, 4)
	for _, f := range Evaluate(sub) {
		evidence, err := json.Marshal(f.Evidence)
		if err != nil {
			return created, err
		}
		ex := Exception{
			ID:              newID(),
			TenantID:        tenant,
			TripID:          obs.TripID,
			StopID:          obs.StopID,
			Type:            f.Type,
			Severity:        f.Severity,
			Status:          StatusOpen,
			AssignedTo:      f.AssignedTo,
			EvidenceJSON:    string(evidence),
			DedupeKey:       DedupeKey(obs.StopID, obs.TripID, f.Type),
			PODSHA256:       hashFor(obs.Attachments, obs.PODURL),
			SignatureSHA256: hashFor(obs.Attachments, obs.SignatureURL),
			SLAHours:        SLAHoursFor(f.Severity),
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		due := now.Add(time.Duration(ex.SLAHours) * time.Hour)
		ex.DueAt = &due

		inserted, err := s.repo.InsertExceptionAudited(ctx, &ex, "system", now)
		if err != nil {
			return created, err
		}
		if !inserted {
			continue // live exception for this stop+type already exists
		}
		created = append(created, ex)
		if (ex.Severity == SeverityHigh || ex.Severity == SeverityCritical) && s.alerter != nil {
			if err := s.alerter.RaiseException(ctx, &ex); err != nil {
				slog.WarnContext(ctx, "epod: alert raise failed", "exception_id", ex.ID, "error", err)
			}
		}
	}
	return created, nil
}

func hashFor(attachments []Attachment, url string) string {
	if url == "" {
		return ""
	}
	for _, a := range attachments {
		if a.URL == url {
			return a.SHA256
		}
	}
	return ""
}

func (s *Service) List(ctx context.Context, f Filter) ([]Exception, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	return s.repo.List(ctx, tenant, f)
}

func (s *Service) Get(ctx context.Context, id string) (*Exception, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	return s.repo.Get(ctx, tenant, id)
}

func (s *Service) Actions(ctx context.Context, exceptionID string) ([]Action, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	return s.repo.Actions(ctx, tenant, exceptionID)
}

// Acknowledge takes ownership of an open exception without deciding it.
func (s *Service) Acknowledge(ctx context.Context, id, actor string) (*Exception, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	ok, err := s.repo.AcknowledgeAudited(ctx, tenant, id, actor, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		ex, getErr := s.repo.Get(ctx, tenant, id)
		if getErr != nil {
			return nil, getErr
		}
		if ex.Status == StatusAcknowledged {
			return ex, nil // idempotent: already taken
		}
		return nil, ErrTerminal
	}
	return s.repo.Get(ctx, tenant, id)
}

// Resolve records a resolution decision. Terminal actions (accept, write_off,
// dismiss) close the exception; request_repod and dispute keep it
// acknowledged. Every decision is audited in the same transaction.
func (s *Service) Resolve(ctx context.Context, id, action, reason, actor string) (*Exception, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return nil, err
	}
	status, ok := resolutionStatus[action]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrInvalidAction, action)
	}
	if action == ActionWriteOff && strings.TrimSpace(reason) == "" {
		return nil, ErrReasonRequired
	}
	ex, err := s.repo.Get(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	if ex.Status == StatusResolved || ex.Status == StatusDismissed {
		return nil, ErrTerminal
	}
	now := s.now()
	terminal := status == StatusResolved || status == StatusDismissed
	applied, err := s.repo.ResolveAudited(ctx, tenant, id, status, action, reason, actor, now, terminal)
	if err != nil {
		return nil, err
	}
	if !applied {
		return nil, ErrTerminal
	}
	return s.repo.Get(ctx, tenant, id)
}

// EscalateOverdue marks live exceptions past their follow-up due date and
// raises an SLA-breach alert for each. The alert rule's escalation schedule is
// what the existing alerts Escalator then runs - this loop does not reimplement
// escalation, it only starts it. Returns the number escalated.
func (s *Service) EscalateOverdue(ctx context.Context) (int, error) {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return 0, err
	}
	now := s.now()
	overdue, err := s.repo.ListOverdue(ctx, tenant, now)
	if err != nil {
		return 0, err
	}
	escalated := 0
	for i := range overdue {
		ex := &overdue[i]
		if s.alerter != nil {
			if err := s.alerter.RaiseSLABreach(ctx, ex); err != nil {
				slog.WarnContext(ctx, "epod: SLA alert raise failed", "exception_id", ex.ID, "error", err)
				continue // leave unmarked so the next tick retries
			}
		}
		ok, err := s.repo.MarkEscalatedAudited(ctx, tenant, ex.ID, now)
		if err != nil {
			return escalated, err
		}
		if ok {
			escalated++
		}
	}
	return escalated, nil
}

// AuditAIAction records an AI summary/proposal in the same append-only trail
// as human decisions. The AI never mutates an exception itself.
func (s *Service) AuditAIAction(ctx context.Context, exceptionID, action, reason, actor string) error {
	tenant, err := tenantFrom(ctx)
	if err != nil {
		return err
	}
	if action != ActionAISummary && action != ActionAIProposal {
		return fmt.Errorf("%w: AI may only log summary or proposal", ErrInvalidAction)
	}
	if _, err := s.repo.Get(ctx, tenant, exceptionID); err != nil {
		return err
	}
	return s.repo.RecordAction(ctx, tenant, exceptionID, action, reason, actor, s.now())
}
