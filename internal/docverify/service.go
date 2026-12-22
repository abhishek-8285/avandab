package docverify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	alertpipeline "transport-app/internal/alerts/pipeline"
	"transport-app/internal/integration/vahan"
	"transport-app/internal/taxverify"
)

// Alerter is the canonical alerts pipeline entry point (dedupe, cooldown and
// persistence stay the pipeline's job).
type Alerter interface {
	Ingest(ctx context.Context, ev alertpipeline.IngestEvent) error
}

// Options wires the optional external checks and the alert sink. Every field
// is optional: without it the corresponding check reports UNVERIFIED.
type Options struct {
	TaxVerifier     taxverify.Provider
	VehicleRegistry vahan.Client
	Alerter         Alerter
	Now             func() time.Time
}

// Service verifies freight documents and records the audit trail.
type Service struct {
	repo Repository
	opt  Options
}

// NewService builds a Service over the repository.
func NewService(repo Repository, opt Options) *Service {
	if opt.Now == nil {
		opt.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{repo: repo, opt: opt}
}

// Verify runs the checks, persists the immutable run and alerts on a
// high-value SUSPECT. External lookups never turn an outage into a forgery
// verdict: a missing or failing client leaves the check UNVERIFIED.
func (s *Service) Verify(ctx context.Context, tenantID, submittedBy string, in Input) (*Run, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, fmt.Errorf("%w: tenant is required", ErrInvalidInput)
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	in = in.Normalize()
	now := s.opt.Now().UTC()

	facts := Facts{Now: now}
	if in.DocType == DocTypeInvoice {
		seen, err := s.repo.FingerprintSeen(ctx, tenantID, Fingerprint(in))
		if err != nil {
			return nil, fmt.Errorf("docverify: duplicate lookup: %w", err)
		}
		facts.InvoiceFingerprintSeen = seen
	}
	if in.AttachmentHash != "" {
		seen, err := s.repo.PODHashSeen(ctx, tenantID, in.AttachmentHash)
		if err != nil {
			return nil, fmt.Errorf("docverify: POD hash lookup: %w", err)
		}
		facts.PODHashSeen = seen
	}
	if in.VehicleNumber != "" {
		found, err := s.repo.VehicleInMaster(ctx, tenantID, in.VehicleNumber)
		if err != nil {
			return nil, fmt.Errorf("docverify: vehicle master lookup: %w", err)
		}
		facts.VehicleInMaster = found
	}
	if in.DriverRef != "" {
		found, err := s.repo.DriverInMaster(ctx, tenantID, in.DriverRef)
		if err != nil {
			return nil, fmt.Errorf("docverify: driver master lookup: %w", err)
		}
		facts.DriverInMaster = found
	}

	external := []string{}
	if in.PartyGSTIN != "" {
		status, note := s.verifyGSTIN(ctx, in.PartyGSTIN, &facts)
		external = append(external, "gstin="+status)
		if note != "" {
			facts.GSTINNote = note
		}
	}
	if in.VehicleNumber != "" {
		status, note := s.verifyVehicle(ctx, in.VehicleNumber, &facts)
		external = append(external, "vahan="+status)
		if note != "" {
			facts.VehicleNote = note
		}
	}
	if len(external) == 0 {
		external = append(external, "not_required")
	}

	verdict, findings := Evaluate(in, facts)
	run := &Run{
		ID:             uuid.NewString(),
		TenantID:       tenantID,
		Input:          in,
		Fingerprint:    Fingerprint(in),
		InputHash:      InputHash(in),
		Verdict:        verdict,
		ExternalStatus: strings.Join(external, ";"),
		Findings:       findings,
		SubmittedBy:    submittedBy,
		CreatedAt:      now,
	}
	if err := s.repo.CreateRun(ctx, run); err != nil {
		return nil, err
	}
	if verdict == VerdictSuspect && in.TotalAmount >= HighValueThreshold {
		s.raiseAlert(ctx, run)
	}
	return run, nil
}

// verifyGSTIN calls the configured provider; it leaves the fact nil on an
// unconfigured or failing lookup (UNVERIFIED, never a forgery verdict).
func (s *Service) verifyGSTIN(ctx context.Context, gstin string, facts *Facts) (status, note string) {
	if s.opt.TaxVerifier == nil {
		return "unconfigured", ""
	}
	res, err := s.opt.TaxVerifier.VerifyGSTIN(ctx, gstin)
	if err != nil {
		if errors.Is(err, taxverify.ErrNotConfigured) {
			return "unconfigured", ""
		}
		return "unavailable", "GST portal lookup failed: " + err.Error()
	}
	verified := res.Verified
	facts.GSTINVerified = &verified
	facts.GSTINStateCode = res.StateCode
	if verified {
		return "verified", ""
	}
	return "not_registered", ""
}

// verifyVehicle calls the configured Vahan client; nil client = UNVERIFIED.
func (s *Service) verifyVehicle(ctx context.Context, vehicleNumber string, facts *Facts) (status, note string) {
	if s.opt.VehicleRegistry == nil {
		return "unconfigured", ""
	}
	reg, err := s.opt.VehicleRegistry.FetchRC(ctx, vehicleNumber)
	if err != nil {
		return "unavailable", "Vahan lookup failed: " + err.Error()
	}
	verified := reg != nil && NormalizeVehicle(reg.VehicleNumber) == vehicleNumber
	facts.VehicleVerified = &verified
	if verified {
		return "verified", ""
	}
	return "mismatch", ""
}

// raiseAlert feeds a high-value SUSPECT into the canonical pipeline. Alert
// failure never loses the already-persisted verification run.
func (s *Service) raiseAlert(ctx context.Context, run *Run) {
	if s.opt.Alerter == nil {
		return
	}
	severity := "warning"
	if run.TotalAmount >= 5*HighValueThreshold {
		severity = "critical"
	}
	_ = s.opt.Alerter.Ingest(ctx, alertpipeline.IngestEvent{
		Source:      "docverify",
		AlertType:   "document_suspect",
		Severity:    severity,
		Title:       "Suspected forged freight document",
		Message:     fmt.Sprintf("%s %s (₹%.2f): %s", run.DocType, run.DocumentNumber, run.TotalAmount, ReasonSummary(run.Findings)),
		EntityType:  "freight_document_verification",
		EntityID:    run.ID,
		TenantID:    run.TenantID,
		MoneyAtRisk: &run.TotalAmount,
		Metadata: map[string]interface{}{
			"doc_type":        string(run.DocType),
			"document_number": run.DocumentNumber,
			"verdict":         string(run.Verdict),
			"input_hash":      run.InputHash,
			"fingerprint":     run.Fingerprint,
		},
	})
}

// Get returns one run inside the tenant.
func (s *Service) Get(ctx context.Context, tenantID, id string) (*Run, error) {
	return s.repo.GetRun(ctx, tenantID, id)
}

// List pages the tenant's verification queue.
func (s *Service) List(ctx context.Context, tenantID string, f Filter) ([]Run, int, error) {
	return s.repo.ListRuns(ctx, tenantID, f)
}
