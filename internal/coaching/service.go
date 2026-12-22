package coaching

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/comm"
)

// DefaultInvitationTTL bounds how long a WhatsApp/SMS coaching link works.
const DefaultInvitationTTL = 7 * 24 * time.Hour

// Outbox queues an outbound message durably. The comm_outbox implementation
// is the production path; tests can substitute a fake.
type Outbox interface {
	EnqueueWhatsApp(ctx context.Context, tenantID, phone, template, message string) (string, error)
	EnqueueSMS(ctx context.Context, tenantID, phone, template, message string) (string, error)
}

// CommOutbox adapts comm_outbox (email/whatsapp/sms channels since 00229) to
// Outbox.
type CommOutbox struct {
	DB *sql.DB
}

func NewCommOutbox(db *sql.DB) CommOutbox { return CommOutbox{DB: db} }

func (c CommOutbox) EnqueueWhatsApp(ctx context.Context, tenantID, phone, template, message string) (string, error) {
	return comm.EnqueueWhatsApp(ctx, c.DB, tenantID, phone, template, message)
}

func (c CommOutbox) EnqueueSMS(ctx context.Context, tenantID, phone, template, message string) (string, error) {
	return comm.EnqueueSMS(ctx, c.DB, tenantID, phone, template, message)
}

// AssignInput is the console request to give a module to a driver.
type AssignInput struct {
	DriverID       string
	ModuleID       string
	Source         string
	CreatedBy      string
	DueAt          *time.Time
	TriggerEventID string
}

// QuizResult is the outcome of a public quiz submission.
type QuizResult struct {
	Score     int
	Threshold int
	Passed    bool
	Status    string
}

// Landing is everything the public coaching page needs for one token.
type Landing struct {
	Token      string
	Invitation *Invitation
	Assignment *AssignmentView
	Driver     *Driver
	Snapshot   *Snapshot
	Progress   Progress
	ReadOnly   bool
}

// Service is the coaching application layer. Handlers only parse input and
// render; every rule (consent, one-open-assignment, token TTL/revoke, quiz
// threshold, opt-out cancellation, expiry) lives here.
type Service struct {
	repo          Repository
	outbox        Outbox
	now           func() time.Time
	inviteTTL     time.Duration
	publicBaseURL string

	// Post-coaching monitoring window (symmetric pre/post).
	monitorWindowDays int
	// Auto-coaching throttles.
	autoCooldown  time.Duration
	autoWeeklyMax int
	autoLookback  time.Duration
}

func NewService(repo Repository) *Service {
	return &Service{
		repo:              repo,
		now:               time.Now,
		inviteTTL:         DefaultInvitationTTL,
		publicBaseURL:     "https://avandab.com",
		monitorWindowDays: DefaultMonitorWindowDays,
		autoCooldown:      DefaultAutoCooldown,
		autoWeeklyMax:     DefaultAutoWeeklyMax,
		autoLookback:      DefaultAutoLookback,
	}
}

// WithClock overrides the time source (deterministic tests).
func (s *Service) WithClock(now func() time.Time) *Service {
	if now != nil {
		s.now = now
	}
	return s
}

// WithOutbox wires durable delivery (comm_outbox in production).
func (s *Service) WithOutbox(o Outbox) *Service {
	s.outbox = o
	return s
}

// WithInvitationTTL overrides the invitation lifetime.
func (s *Service) WithInvitationTTL(ttl time.Duration) *Service {
	if ttl > 0 {
		s.inviteTTL = ttl
	}
	return s
}

// WithPublicBaseURL sets the origin used in delivered coaching links.
func (s *Service) WithPublicBaseURL(base string) *Service {
	if b := strings.TrimRight(strings.TrimSpace(base), "/"); b != "" {
		s.publicBaseURL = b
	}
	return s
}

// WithMonitorWindowDays overrides the symmetric pre/post monitoring window.
func (s *Service) WithMonitorWindowDays(days int) *Service {
	if days > 0 && days <= 365 {
		s.monitorWindowDays = days
	}
	return s
}

// MonitorWindowDays returns the configured pre (and post) window length.
func (s *Service) MonitorWindowDays() int { return s.monitorWindowDays }

// WithAutoCooldown overrides the per-event-type assignment cooldown.
func (s *Service) WithAutoCooldown(d time.Duration) *Service {
	if d > 0 {
		s.autoCooldown = d
	}
	return s
}

// WithAutoWeeklyMax overrides the assignments-per-driver-per-week cap.
func (s *Service) WithAutoWeeklyMax(n int) *Service {
	if n > 0 {
		s.autoWeeklyMax = n
	}
	return s
}

// WithAutoLookback overrides how far back the worker scans for new events.
func (s *Service) WithAutoLookback(d time.Duration) *Service {
	if d > 0 {
		s.autoLookback = d
	}
	return s
}

// ---- module/driver reads ----

func (s *Service) ListModules(ctx context.Context, tenantID string) ([]Module, error) {
	if tenantID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.ListModules(ctx, tenantID)
}

func (s *Service) ListDrivers(ctx context.Context, tenantID string) ([]Driver, error) {
	if tenantID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.ListDrivers(ctx, tenantID)
}

// ---- assignments ----

// Assign freezes the module content onto a new assignment. One open
// assignment per driver+module is enforced atomically by the repository.
func (s *Service) Assign(ctx context.Context, tenantID string, in AssignInput) (*AssignmentView, error) {
	if tenantID == "" || strings.TrimSpace(in.DriverID) == "" || strings.TrimSpace(in.ModuleID) == "" {
		return nil, ErrInvalidInput
	}
	driver, err := s.repo.GetDriver(ctx, tenantID, in.DriverID)
	if err != nil {
		return nil, err
	}
	module, err := s.repo.GetModule(ctx, tenantID, in.ModuleID)
	if err != nil {
		return nil, err
	}
	if module.Status != ModulePublished {
		return nil, fmt.Errorf("%w: module is not published", ErrInvalidInput)
	}
	loc, err := s.repo.GetLocalization(ctx, tenantID, module.ID, driver.PreferredLocale)
	if err != nil {
		return nil, err
	}
	snap, err := RenderSnapshot(module, loc, driver.PreferredLocale)
	if err != nil {
		return nil, err
	}
	content, hash, err := MarshalSnapshot(snap)
	if err != nil {
		return nil, err
	}
	source := in.Source
	switch source {
	case SourceManual, SourceRiskEvent, SourceWeeklyReport, SourceAuto:
	case "":
		source = SourceManual
	default:
		return nil, ErrInvalidInput
	}
	now := s.now().UTC()
	a := &Assignment{
		ID: uuid.NewString(), TenantID: tenantID, DriverID: in.DriverID, ModuleID: in.ModuleID,
		Source: source, TriggerEventID: in.TriggerEventID, ContentJSON: content,
		ContentHash: hash, Status: StatusAssigned,
		DueAt: in.DueAt, CreatedBy: in.CreatedBy, CreatedAt: now, UpdatedAt: now,
	}
	ok, err := s.repo.InsertAssignment(ctx, a)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrAlreadyOpen
	}
	return s.repo.GetAssignment(ctx, tenantID, a.ID)
}

func (s *Service) GetAssignment(ctx context.Context, tenantID, assignmentID string) (*AssignmentView, error) {
	if tenantID == "" || assignmentID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.GetAssignment(ctx, tenantID, assignmentID)
}

func (s *Service) ListAssignments(ctx context.Context, tenantID string, f AssignmentFilter) ([]AssignmentView, error) {
	if tenantID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.ListAssignments(ctx, tenantID, f)
}

// ListInvitations returns the invitation history for one assignment in the
// caller's tenant.
func (s *Service) ListInvitations(ctx context.Context, tenantID, assignmentID string) ([]Invitation, error) {
	if tenantID == "" || assignmentID == "" {
		return nil, ErrInvalidInput
	}
	if _, err := s.repo.GetAssignment(ctx, tenantID, assignmentID); err != nil {
		return nil, err
	}
	return s.repo.ListInvitations(ctx, tenantID, assignmentID)
}

// ExpireOverdue closes assignments past due_at and stale invitations. It is
// also invoked opportunistically by the console list.
func (s *Service) ExpireOverdue(ctx context.Context, tenantID string) (assignments, invitations int, err error) {
	if tenantID == "" {
		return 0, 0, ErrInvalidInput
	}
	now := s.now().UTC()
	assignments, err = s.repo.ExpireOverdueAssignments(ctx, tenantID, now)
	if err != nil {
		return assignments, 0, err
	}
	invitations, err = s.repo.ExpireInvitations(ctx, tenantID, now)
	return assignments, invitations, err
}

// ---- consent ----

// SetOptIn records driver consent. Opting out cancels every open assignment
// and revokes live invitations in the same flow.
func (s *Service) SetOptIn(ctx context.Context, tenantID, driverID string, optIn bool) (cancelled int, err error) {
	if tenantID == "" || driverID == "" {
		return 0, ErrInvalidInput
	}
	if _, err := s.repo.GetDriver(ctx, tenantID, driverID); err != nil {
		return 0, err
	}
	now := s.now().UTC()
	if err := s.repo.SetDriverOptIn(ctx, tenantID, driverID, optIn, now); err != nil {
		return 0, err
	}
	if !optIn {
		return s.repo.CancelOpenAssignments(ctx, tenantID, driverID, now)
	}
	return 0, nil
}

// ---- invitations ----

// CreateInvitation mints a new bearer token for an assignment and queues it.
// Any live invitation for the assignment is revoked first, so this doubles as
// resend. Only the SHA-256 hash is stored; the raw token is returned exactly
// once for the delivered link.
func (s *Service) CreateInvitation(ctx context.Context, tenantID, assignmentID, channel string) (*Invitation, string, error) {
	if tenantID == "" || assignmentID == "" {
		return nil, "", ErrInvalidInput
	}
	switch channel {
	case ChannelWhatsApp, ChannelSMS:
	case "":
		channel = ChannelWhatsApp
	default:
		return nil, "", ErrInvalidInput
	}
	a, err := s.repo.GetAssignment(ctx, tenantID, assignmentID)
	if err != nil {
		return nil, "", err
	}
	driver, err := s.repo.GetDriver(ctx, tenantID, a.DriverID)
	if err != nil {
		return nil, "", err
	}
	// Consent is checked before anything can be queued or minted.
	if !driver.CoachingOptIn {
		return nil, "", ErrConsentRequired
	}
	if a.Status != StatusAssigned && a.Status != StatusInProgress {
		return nil, "", ErrAssignmentClosed
	}
	if strings.TrimSpace(driver.Phone) == "" {
		return nil, "", fmt.Errorf("%w: driver has no phone number", ErrInvalidInput)
	}
	if _, err := s.repo.RevokeActiveInvitations(ctx, tenantID, assignmentID); err != nil {
		return nil, "", err
	}

	raw, err := newBearerToken()
	if err != nil {
		return nil, "", err
	}
	now := s.now().UTC()
	inv := &Invitation{
		ID: uuid.NewString(), TenantID: tenantID, AssignmentID: assignmentID,
		DriverID: a.DriverID, TokenHash: HashToken(raw), Channel: channel,
		ExpiresAt: now.Add(s.inviteTTL), DeliveryStatus: DeliveryPending,
		CreatedAt: now,
	}
	if err := s.repo.InsertInvitation(ctx, inv); err != nil {
		return nil, "", err
	}

	link := fmt.Sprintf("%s/coach/%s", s.publicBaseURL, raw)
	message := fmt.Sprintf("Hi %s, your fleet coaching module %q is ready. Open it here: %s",
		firstName(driver.Name), a.ModuleTitle, link)

	if s.outbox == nil {
		inv.DeliveryStatus = DeliveryFailed
		inv.LastError = "delivery unavailable: no outbox configured"
		if err := s.repo.MarkInvitationFailed(ctx, tenantID, inv.ID, inv.LastError); err != nil {
			return nil, "", err
		}
		return inv, raw, nil
	}
	var (
		providerID string
		sendErr    error
	)
	switch channel {
	case ChannelWhatsApp:
		providerID, sendErr = s.outbox.EnqueueWhatsApp(ctx, tenantID, driver.Phone, "coaching_invitation", message)
	case ChannelSMS:
		providerID, sendErr = s.outbox.EnqueueSMS(ctx, tenantID, driver.Phone, "coaching_invitation", message)
	}
	if sendErr != nil {
		inv.DeliveryStatus = DeliveryFailed
		inv.LastError = "outbox enqueue failed: " + sendErr.Error()
		if err := s.repo.MarkInvitationFailed(ctx, tenantID, inv.ID, inv.LastError); err != nil {
			return nil, "", err
		}
		return inv, raw, nil
	}
	if err := s.repo.MarkInvitationSent(ctx, tenantID, inv.ID, providerID, now); err != nil {
		return nil, "", err
	}
	inv.DeliveryStatus = DeliverySent
	inv.ProviderMessageID = providerID
	inv.SentAt = &now
	return inv, raw, nil
}

// ResendInvitation is CreateInvitation with resend semantics (live links are
// revoked before the new one is minted).
func (s *Service) ResendInvitation(ctx context.Context, tenantID, assignmentID, channel string) (*Invitation, string, error) {
	return s.CreateInvitation(ctx, tenantID, assignmentID, channel)
}

// RevokeInvitation kills one link and returns the assignment it belonged to.
func (s *Service) RevokeInvitation(ctx context.Context, tenantID, invitationID string) (string, error) {
	if tenantID == "" || invitationID == "" {
		return "", ErrInvalidInput
	}
	return s.repo.RevokeInvitation(ctx, tenantID, invitationID)
}

// ---- public token flow ----

// Redeem resolves a bearer token for the public landing page. Links are
// multi-use until expiry; only revoke/expiry/closure stop them. The first view
// records consumed_at and moves an ASSIGNED assignment to IN_PROGRESS.
func (s *Service) Redeem(ctx context.Context, rawToken string) (*Landing, error) {
	inv, hash, now, err := s.resolveToken(ctx, rawToken)
	if err != nil {
		return nil, err
	}
	a, err := s.repo.GetAssignment(ctx, inv.TenantID, inv.AssignmentID)
	if err != nil {
		return nil, err
	}
	if (a.Status == StatusAssigned || a.Status == StatusInProgress) && a.DueAt != nil && now.After(*a.DueAt) {
		if _, err := s.repo.ExpireOverdueAssignments(ctx, inv.TenantID, now); err != nil {
			return nil, err
		}
		return nil, ErrAssignmentClosed
	}
	if a.Status == StatusCancelled || a.Status == StatusExpired {
		return nil, ErrAssignmentClosed
	}
	driver, err := s.repo.GetDriver(ctx, inv.TenantID, inv.DriverID)
	if err != nil {
		return nil, err
	}
	snap, err := ParseSnapshot(a.ContentJSON)
	if err != nil {
		return nil, err
	}
	if err := s.repo.MarkInvitationConsumed(ctx, hash, now); err != nil {
		return nil, err
	}
	if inv.ConsumedAt == nil {
		inv.ConsumedAt = &now
	}
	if a.Status == StatusAssigned {
		if _, err := s.repo.MarkAssignmentInProgress(ctx, inv.TenantID, a.ID, now); err != nil {
			return nil, err
		}
		a.Status = StatusInProgress
		a.UpdatedAt = now
	}
	return &Landing{
		Token: rawToken, Invitation: inv, Assignment: a, Driver: driver,
		Snapshot: snap, Progress: ProgressOf(*a),
		ReadOnly: a.Status == StatusCompleted || a.Status == StatusAcknowledged,
	}, nil
}

// resolveToken is the shared bearer-token gate: unknown, revoked and expired
// links are rejected uniformly before any assignment data is read.
func (s *Service) resolveToken(ctx context.Context, rawToken string) (*Invitation, string, time.Time, error) {
	if strings.TrimSpace(rawToken) == "" {
		return nil, "", time.Time{}, ErrNotFound
	}
	hash := HashToken(rawToken)
	inv, err := s.repo.InvitationByHash(ctx, hash)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	now := s.now().UTC()
	switch inv.DeliveryStatus {
	case DeliveryRevoked:
		return nil, "", now, ErrTokenRevoked
	case DeliveryExpired:
		return nil, "", now, ErrTokenExpired
	}
	if !inv.ExpiresAt.After(now) {
		_, _ = s.repo.ExpireInvitations(ctx, inv.TenantID, now)
		return nil, "", now, ErrTokenExpired
	}
	return inv, hash, now, nil
}

// SubmitQuiz scores the public quiz and records the result. A score below the
// module threshold is returned (not an error) so the page can show it and let
// the driver retry; the assignment stays IN_PROGRESS.
func (s *Service) SubmitQuiz(ctx context.Context, rawToken string, answers map[int]int) (*QuizResult, error) {
	l, err := s.Redeem(ctx, rawToken)
	if err != nil {
		return nil, err
	}
	if l.ReadOnly {
		return &QuizResult{
			Score: valueOr(l.Assignment.QuizScore, 100), Threshold: l.Snapshot.QuizPassPercent,
			Passed: true, Status: l.Assignment.Status,
		}, nil
	}
	score := l.Snapshot.ScoreQuiz(answers)
	passed := l.Snapshot.Passed(score)
	now := s.now().UTC()
	ok, err := s.repo.RecordQuizResult(ctx, l.Assignment.TenantID, l.Assignment.ID, score, passed, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrAssignmentClosed
	}
	status := StatusInProgress
	if passed {
		status = StatusCompleted
		// Completing the module opens the one post-coaching monitoring window
		// for this assignment (idempotent; the nightly job backfills misses).
		if _, _, err := s.EnsureMonitorWindow(ctx, l.Assignment.TenantID, l.Assignment.ID); err != nil {
			return nil, err
		}
	}
	return &QuizResult{Score: score, Threshold: l.Snapshot.QuizPassPercent, Passed: passed, Status: status}, nil
}

// Acknowledge records the driver's acknowledgement after a passed quiz.
func (s *Service) Acknowledge(ctx context.Context, rawToken string) error {
	l, err := s.Redeem(ctx, rawToken)
	if err != nil {
		return err
	}
	if !l.Snapshot.AcknowledgementRequired {
		return ErrAcknowledgement
	}
	now := s.now().UTC()
	ok, err := s.repo.AcknowledgeAssignment(ctx, l.Assignment.TenantID, l.Assignment.ID, now)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAcknowledgement
	}
	// Keep the monitoring window in step with the acknowledged state (normally
	// already created when the quiz passed).
	if _, _, err := s.EnsureMonitorWindow(ctx, l.Assignment.TenantID, l.Assignment.ID); err != nil {
		return err
	}
	return nil
}

// OptOutByToken is the public opt-out: it clears consent and cancels open
// assignments for the token's driver. It deliberately does not require an open
// assignment, so an expired link page can still stop future messages.
func (s *Service) OptOutByToken(ctx context.Context, rawToken string) (int, error) {
	inv, _, now, err := s.resolveToken(ctx, rawToken)
	if err != nil {
		return 0, err
	}
	if err := s.repo.SetDriverOptIn(ctx, inv.TenantID, inv.DriverID, false, now); err != nil {
		return 0, err
	}
	return s.repo.CancelOpenAssignments(ctx, inv.TenantID, inv.DriverID, now)
}

// ---- progress ----

// DriverProgress returns the driver's assignments (most recent first) with the
// viewed/started/completed/acknowledged projection.
func (s *Service) DriverProgress(ctx context.Context, tenantID, driverID string) ([]Progress, error) {
	if tenantID == "" || driverID == "" {
		return nil, ErrInvalidInput
	}
	if _, err := s.repo.GetDriver(ctx, tenantID, driverID); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListAssignments(ctx, tenantID, AssignmentFilter{DriverID: driverID, Limit: 100})
	if err != nil {
		return nil, err
	}
	out := make([]Progress, 0, len(rows))
	for _, row := range rows {
		out = append(out, ProgressOf(row))
	}
	return out, nil
}

// ---- helpers ----

func newBearerToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func firstName(name string) string {
	if f := strings.Fields(strings.TrimSpace(name)); len(f) > 0 {
		return f[0]
	}
	return "driver"
}

func valueOr(v *int, def int) int {
	if v == nil {
		return def
	}
	return *v
}
