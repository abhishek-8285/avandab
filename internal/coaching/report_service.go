package coaching

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/comm"
)

// ReportService is the weekly coaching report application layer: it owns week
// boundaries, snapshot freezing, delivery policy and the retry state machine.
// Handlers and the scheduled job only call it.
type ReportService struct {
	repo        *ReportRepository
	now         func() time.Time
	maxAttempts int
}

// staleRunAfter lets a crashed RUNNING run be reopened instead of blocking
// the tenant/week forever.
const staleRunAfter = 30 * time.Minute

func NewReportService(repo *ReportRepository) *ReportService {
	return &ReportService{repo: repo, now: time.Now, maxAttempts: MaxOutboxAttempts}
}

// WithClock overrides the time source (deterministic tests).
func (s *ReportService) WithClock(now func() time.Time) *ReportService {
	if now != nil {
		s.now = now
	}
	return s
}

// WithMaxAttempts overrides the outbox attempt ceiling that marks a report
// delivery terminal.
func (s *ReportService) WithMaxAttempts(n int) *ReportService {
	if n > 0 {
		s.maxAttempts = n
	}
	return s
}

// WeekStartForTenant resolves the Monday 00:00 local start for the tenant's
// configured company timezone.
func (s *ReportService) WeekStartForTenant(ctx context.Context, tenantID string, at time.Time) (time.Time, time.Time, string, error) {
	if tenantID == "" {
		return time.Time{}, time.Time{}, "", ErrInvalidInput
	}
	tz, err := s.repo.TenantTimezone(ctx, tenantID)
	if err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	start, end := WeekBounds(at, LoadLocation(tz))
	return start.UTC(), end.UTC(), tz, nil
}

// WeekStartFromDateForTenant parses YYYY-MM-DD in the tenant's company zone
// and normalizes it to the Monday week start.
func (s *ReportService) WeekStartFromDateForTenant(ctx context.Context, tenantID, date string) (time.Time, error) {
	if tenantID == "" {
		return time.Time{}, ErrInvalidInput
	}
	tz, err := s.repo.TenantTimezone(ctx, tenantID)
	if err != nil {
		return time.Time{}, err
	}
	start, err := WeekStartFromDate(date, LoadLocation(tz))
	if err != nil {
		return time.Time{}, err
	}
	return start.UTC(), nil
}

// GenerateFromDate triggers a run for the week containing date (YYYY-MM-DD).
// An empty date means the last complete week.
func (s *ReportService) GenerateFromDate(ctx context.Context, tenantID, date, triggeredBy string) (*ReportRun, bool, error) {
	if strings.TrimSpace(date) == "" {
		return s.GenerateWeekly(ctx, tenantID, time.Time{}, triggeredBy)
	}
	tz, err := s.repo.TenantTimezone(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	start, err := WeekStartFromDate(date, LoadLocation(tz))
	if err != nil {
		return nil, false, err
	}
	return s.GenerateWeekly(ctx, tenantID, start, triggeredBy)
}

// GenerateWeekly generates (or returns) the tenant's report run for one week.
// The run is idempotent on (tenant_id, week_start); a COMPLETED/PARTIAL run is
// never regenerated. Only a FAILED run can be re-opened manually, and even
// then its frozen reports are kept.
func (s *ReportService) GenerateWeekly(ctx context.Context, tenantID string, weekStart time.Time, triggeredBy string) (*ReportRun, bool, error) {
	if tenantID == "" {
		return nil, false, ErrInvalidInput
	}
	tz, err := s.repo.TenantTimezone(ctx, tenantID)
	if err != nil {
		return nil, false, err
	}
	loc := LoadLocation(tz)
	now := s.now().UTC()
	var start, end time.Time
	if weekStart.IsZero() {
		start, end = PreviousWeek(now.In(loc), loc)
	} else {
		start, end = WeekBounds(weekStart.In(loc), loc)
	}
	start, end = start.UTC(), end.UTC()

	run := &ReportRun{
		ID: uuid.NewString(), TenantID: tenantID,
		WeekStart: start, WeekEnd: end,
		Status: RunRunning, TriggeredBy: triggeredBy,
		StartedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	created, err := s.repo.InsertRunIfAbsent(ctx, run)
	if err != nil {
		return nil, false, err
	}
	if !created {
		existing, err := s.repo.GetRunByWeek(ctx, tenantID, start)
		if err != nil {
			return nil, false, err
		}
		if existing.Status == RunRunning && existing.StartedAt != nil && now.Sub(*existing.StartedAt) < staleRunAfter {
			return existing, false, nil
		}
		if existing.Status != RunFailed && existing.Status != RunRunning {
			return existing, false, nil
		}
		reopened, err := s.repo.ReopenRun(ctx, existing.ID, tenantID, now, now.Add(-staleRunAfter))
		if err != nil {
			return nil, false, err
		}
		if !reopened {
			latest, err := s.repo.GetRunByWeek(ctx, tenantID, start)
			return latest, false, err
		}
		run = existing
		run.Status = RunRunning
		run.StartedAt = &now
		run.FinishedAt = nil
		run.UpdatedAt = now
	}

	return s.generateReports(ctx, run, tz)
}

// generateReports fans out one frozen report per active driver.
func (s *ReportService) generateReports(ctx context.Context, run *ReportRun, tz string) (*ReportRun, bool, error) {
	drivers, err := s.repo.ListDrivers(ctx, run.TenantID)
	if err != nil {
		run.Status = RunFailed
		run.Error = err.Error()
		s.finishRun(ctx, run)
		return run, true, err
	}
	channelPref, err := s.repo.DeliveryChannelPref(ctx, run.TenantID)
	if err != nil {
		run.Status = RunFailed
		run.Error = err.Error()
		s.finishRun(ctx, run)
		return run, true, err
	}

	run.DriversTotal = len(drivers)
	var errs []string
	for _, d := range drivers {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		stats, err := s.repo.EventStats(ctx, run.TenantID, d.ID, run.WeekStart, run.WeekEnd)
		if err != nil {
			run.ReportsFailed++
			errs = append(errs, fmt.Sprintf("driver %s events: %v", d.Code, err))
			continue
		}
		mods, err := s.repo.ModuleStats(ctx, run.TenantID, d.ID, run.WeekStart, run.WeekEnd)
		if err != nil {
			run.ReportsFailed++
			errs = append(errs, fmt.Sprintf("driver %s modules: %v", d.Code, err))
			continue
		}

		now := s.now().UTC()
		snap := buildSnapshot(d, run.WeekStart, run.WeekEnd, tz, stats, mods, now)
		content, hash, err := snap.Encode()
		if err != nil {
			run.ReportsFailed++
			errs = append(errs, fmt.Sprintf("driver %s snapshot: %v", d.Code, err))
			continue
		}
		rep := &Report{
			ID: uuid.NewString(), TenantID: run.TenantID, RunID: run.ID, DriverID: d.ID,
			WeekStart: run.WeekStart, WeekEnd: run.WeekEnd,
			ContentJSON: content, ContentHash: hash,
			DeliveryChannel: ChannelInApp, DeliveryStatus: DeliveryPending,
			CreatedAt: now, UpdatedAt: now,
		}
		inserted, err := s.repo.InsertReportIfAbsent(ctx, rep)
		if err != nil {
			run.ReportsFailed++
			errs = append(errs, fmt.Sprintf("driver %s report: %v", d.Code, err))
			continue
		}
		run.DriversProcessed++
		if !inserted {
			// Frozen snapshot already exists for this driver/week; never
			// regenerate or re-deliver it implicitly.
			continue
		}
		run.ReportsGenerated++
		if err := s.deliver(ctx, rep, d, channelPref); err != nil {
			errs = append(errs, fmt.Sprintf("driver %s delivery: %v", d.Code, err))
		}
		switch rep.DeliveryStatus {
		case DeliverySent:
			run.DeliveriesSent++
		case DeliveryFailed:
			run.DeliveriesFailed++
		}
	}

	if len(errs) > 0 {
		run.Error = truncate(strings.Join(errs, "; "), 2000)
	}
	s.finishRun(ctx, run)
	return run, true, nil
}

// finishRun derives the honest terminal status and persists it.
func (s *ReportService) finishRun(ctx context.Context, run *ReportRun) {
	now := s.now().UTC()
	run.UpdatedAt = now
	run.FinishedAt = &now
	switch {
	case run.ReportsGenerated == 0 && run.ReportsFailed > 0:
		run.Status = RunFailed
	case run.ReportsFailed > 0 || run.DeliveriesFailed > 0:
		run.Status = RunPartial
	default:
		run.Status = RunCompleted
	}
	if err := s.repo.UpdateRun(ctx, run); err != nil {
		run.Error = strings.TrimSpace(run.Error + "; persist run: " + err.Error())
	}
}

// deliver resolves the channel policy, enqueues comm_outbox when needed and
// records the per-report state. It never touches the frozen content.
func (s *ReportService) deliver(ctx context.Context, rep *Report, d DriverRef, pref string) error {
	now := s.now().UTC()
	channel, recipient, skipReason := ResolveDelivery(pref, d)
	rep.DeliveryChannel = channel
	rep.UpdatedAt = now
	switch {
	case skipReason != "":
		rep.DeliveryStatus = DeliverySkipped
		rep.DeliveryError = skipReason
	case channel == ChannelInApp:
		// In-app is delivered by being visible in the report dashboard.
		rep.DeliveryStatus = DeliverySent
		rep.DeliveredAt = &now
	default:
		payload, err := buildOutboxPayload(rep, d, channel)
		if err == nil {
			err = s.repo.EnqueueOutbox(ctx, OutboxID(rep.ID), rep.TenantID,
				strings.ToLower(string(channel)), recipient, "coaching_weekly_report", payload, now)
		}
		if err != nil {
			rep.DeliveryStatus = DeliveryFailed
			rep.DeliveryError = err.Error()
		} else {
			rep.DeliveryStatus = DeliveryPending
		}
	}
	return s.repo.UpdateReportDelivery(ctx, rep)
}

// ResolveDelivery applies the channel policy: in-app is always possible, email
// needs an address, and WhatsApp/SMS require a phone plus explicit coaching
// opt-in.
func ResolveDelivery(pref string, d DriverRef) (DeliveryChannel, string, string) {
	switch strings.ToUpper(strings.TrimSpace(pref)) {
	case "IN_APP":
		return ChannelInApp, "", ""
	case "WHATSAPP":
		if d.Phone == "" {
			return ChannelWhatsApp, "", "whatsapp skipped: driver has no phone"
		}
		if !d.CoachingOptIn {
			return ChannelWhatsApp, "", "whatsapp skipped: driver has not opted in to coaching messages"
		}
		return ChannelWhatsApp, d.Phone, ""
	case "SMS":
		if d.Phone == "" {
			return ChannelSMS, "", "sms skipped: driver has no phone"
		}
		if !d.CoachingOptIn {
			return ChannelSMS, "", "sms skipped: driver has not opted in to coaching messages"
		}
		return ChannelSMS, d.Phone, ""
	case "EMAIL", "":
		if d.Email == "" {
			return ChannelInApp, "", ""
		}
		return ChannelEmail, d.Email, ""
	default:
		return ChannelInApp, "", ""
	}
}

func buildSnapshot(d DriverRef, start, end time.Time, tz string, stats EventStats, mods ModuleStats, at time.Time) ReportSnapshot {
	score, tier := stats.SafetyScore()
	return ReportSnapshot{
		SchemaVersion:       ReportSchemaVersion,
		DriverID:            d.ID,
		DriverCode:          d.Code,
		DriverName:          d.Name,
		WeekStart:           start,
		WeekEnd:             end,
		Timezone:            tz,
		SafetyScore:         score,
		RiskTier:            tier,
		EventsTotal:         stats.Total(),
		VideoEvents:         stats.VideoEvents,
		BehaviourEvents:     stats.BehaviourEvents,
		VideoBySeverity:     stats.VideoBySeverity,
		BehaviourBySeverity: stats.BehaviourBySeverity,
		ModulesAssigned:     mods.Assigned,
		ModulesCompleted:    mods.Completed,
		CompletionPct:       mods.CompletionPct(),
		GeneratedAt:         at,
	}
}

// ListRuns returns the tenant's run history.
func (s *ReportService) ListRuns(ctx context.Context, tenantID string, limit, offset int) ([]ReportRun, int, error) {
	if tenantID == "" {
		return nil, 0, ErrInvalidInput
	}
	return s.repo.ListRuns(ctx, tenantID, limit, offset)
}

// ListReports returns frozen reports with decoded snapshots.
func (s *ReportService) ListReports(ctx context.Context, tenantID string, f ReportFilter) ([]ReportView, int, error) {
	if tenantID == "" {
		return nil, 0, ErrInvalidInput
	}
	rows, total, err := s.repo.ListReports(ctx, tenantID, f)
	if err != nil {
		return nil, 0, err
	}
	out := make([]ReportView, 0, len(rows))
	for _, rep := range rows {
		view, err := newReportView(rep)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, view)
	}
	return out, total, nil
}

// newReportView decodes the snapshot and renders the week range in the frozen
// company timezone (the stored instants are UTC).
func newReportView(rep Report) (ReportView, error) {
	snap, err := DecodeSnapshot(rep.ContentJSON)
	if err != nil {
		return ReportView{}, err
	}
	loc := LoadLocation(snap.Timezone)
	return ReportView{
		Report:   rep,
		Snapshot: snap,
		WeekLabel: fmt.Sprintf("%s - %s",
			snap.WeekStart.In(loc).Format("02 Jan 2006"),
			snap.WeekEnd.In(loc).Format("02 Jan 2006")),
	}, nil
}

// GetReport returns one report (cross-tenant ids are ErrNotFound).
func (s *ReportService) GetReport(ctx context.Context, tenantID, reportID string) (*ReportView, error) {
	if tenantID == "" || reportID == "" {
		return nil, ErrInvalidInput
	}
	rep, err := s.repo.GetReport(ctx, tenantID, reportID)
	if err != nil {
		return nil, err
	}
	view, err := newReportView(*rep)
	if err != nil {
		return nil, err
	}
	return &view, nil
}

// ReconcileDelivery copies terminal comm_outbox outcomes onto pending reports
// and refreshes the affected run counters.
func (s *ReportService) ReconcileDelivery(ctx context.Context, tenantID string) (int, error) {
	if tenantID == "" {
		return 0, ErrInvalidInput
	}
	reports, err := s.repo.ListPendingDeliveryReports(ctx, tenantID, 500)
	if err != nil {
		return 0, err
	}
	changed := 0
	runs := map[string]struct{}{}
	for i := range reports {
		rep := &reports[i]
		status, attempts, err := s.repo.OutboxStatus(ctx, OutboxID(rep.ID))
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return changed, err
		}
		var ev DeliveryEvent
		switch {
		case status == "sent":
			ev = DeliveryDelivered
		case status == "dead" || (status == "failed" && attempts >= s.maxAttempts):
			ev = DeliveryFailure
		default:
			continue
		}
		next, err := ApplyDeliveryEvent(rep.DeliveryStatus, ev)
		if err != nil {
			continue
		}
		now := s.now().UTC()
		rep.DeliveryStatus = next
		rep.UpdatedAt = now
		if next == DeliverySent {
			rep.DeliveredAt = &now
			rep.DeliveryError = ""
		} else {
			rep.DeliveryError = "comm outbox delivery failed"
		}
		if err := s.repo.UpdateReportDelivery(ctx, rep); err != nil {
			return changed, err
		}
		if rep.RunID != "" {
			runs[rep.RunID] = struct{}{}
		}
		changed++
	}
	for runID := range runs {
		if err := s.repo.RefreshRunCounters(ctx, runID, s.now().UTC()); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// RetryDelivery re-queues a FAILED report's outbox row. SENT/SKIPPED/PENDING
// reports are rejected: retrying is only meaningful after a terminal failure.
func (s *ReportService) RetryDelivery(ctx context.Context, tenantID, reportID string) (*Report, error) {
	if tenantID == "" || reportID == "" {
		return nil, ErrInvalidInput
	}
	rep, err := s.repo.GetReport(ctx, tenantID, reportID)
	if err != nil {
		return nil, err
	}
	// A pending report whose outbox row is already dead is effectively failed;
	// reconcile it first so the retry button is not a dead end.
	if rep.DeliveryStatus == DeliveryPending {
		if status, attempts, err := s.repo.OutboxStatus(ctx, OutboxID(rep.ID)); err == nil &&
			(status == "dead" || (status == "failed" && attempts >= s.maxAttempts)) {
			rep.DeliveryStatus = DeliveryFailed
			rep.DeliveryError = "comm outbox delivery failed"
			rep.UpdatedAt = s.now().UTC()
			if err := s.repo.UpdateReportDelivery(ctx, rep); err != nil {
				return nil, err
			}
		}
	}
	// Consent is re-resolved on every retry: an opt-out after the first
	// delivery attempt must stop the requeue (WhatsApp requires coaching
	// opt-in), and a channel change invalidates the frozen payload.
	d, err := s.repo.GetDriver(ctx, tenantID, rep.DriverID)
	if err != nil {
		return nil, err
	}
	pref, err := s.repo.DeliveryChannelPref(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	channel, recipient, skipReason := ResolveDelivery(pref, d)
	if skipReason != "" {
		return nil, fmt.Errorf("%w: %s", ErrInvalidInput, skipReason)
	}
	if channel != rep.DeliveryChannel {
		return nil, fmt.Errorf("%w: delivery channel changed from %s to %s; generate a new report",
			ErrInvalidInput, rep.DeliveryChannel, channel)
	}
	if recipient == "" {
		return nil, fmt.Errorf("%w: no recipient for %s delivery", ErrInvalidInput, channel)
	}

	next, err := ApplyDeliveryEvent(rep.DeliveryStatus, DeliveryRetry)
	if err != nil {
		return nil, err
	}

	now := s.now().UTC()
	requeued, err := s.repo.ResetOutbox(ctx, OutboxID(rep.ID), now)
	if err != nil {
		return nil, err
	}
	if !requeued {
		payload, err := buildOutboxPayload(rep, d, channel)
		if err != nil {
			return nil, err
		}
		if err := s.repo.EnqueueOutbox(ctx, OutboxID(rep.ID), rep.TenantID,
			strings.ToLower(string(channel)), recipient, "coaching_weekly_report", payload, now); err != nil {
			return nil, err
		}
	}

	rep.DeliveryStatus = next
	rep.DeliveryError = ""
	rep.DeliveredAt = nil
	rep.UpdatedAt = now
	if err := s.repo.UpdateReportDelivery(ctx, rep); err != nil {
		return nil, err
	}
	return rep, nil
}

func buildOutboxPayload(rep *Report, d DriverRef, channel DeliveryChannel) (string, error) {
	snap, err := DecodeSnapshot(rep.ContentJSON)
	if err != nil {
		return "", err
	}
	subject := fmt.Sprintf("Weekly coaching report - %s", d.Name)
	loc := LoadLocation(snap.Timezone)
	text := fmt.Sprintf("Weekly coaching report for %s (%s to %s)\nSafety score: %.1f (%s)\nEvents: %d\nModules: %d/%d completed (%.1f%%)\n",
		d.Name, snap.WeekStart.In(loc).Format("02 Jan 2006"), snap.WeekEnd.In(loc).Format("02 Jan 2006"),
		snap.SafetyScore, snap.RiskTier, snap.EventsTotal,
		snap.ModulesCompleted, snap.ModulesAssigned, snap.CompletionPct)

	var payload any
	switch channel {
	case ChannelEmail:
		payload = comm.EmailPayload{Subject: subject, Body: text, HTMLBody: reportHTML(snap)}
	case ChannelWhatsApp:
		payload = comm.WhatsAppPayload{Text: text, Body: text, Template: "coaching_weekly_report"}
	default:
		return "", fmt.Errorf("%w: channel %s cannot be delivered through comm_outbox", ErrInvalidInput, channel)
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal coaching delivery payload: %w", err)
	}
	return string(b), nil
}

// reportHTML renders the frozen snapshot as an email body. Every value is
// escaped; the snapshot is data, never markup.
func reportHTML(s ReportSnapshot) string {
	loc := LoadLocation(s.Timezone)
	return fmt.Sprintf(`<div style="font-family:Arial,Helvetica,sans-serif;max-width:600px;margin:0 auto;color:#0f172a">
  <h2 style="margin:0 0 4px">Weekly coaching report</h2>
  <p style="margin:0 0 16px;color:#475569">%s &middot; %s &ndash; %s</p>
  <table style="width:100%%;border-collapse:collapse;font-size:14px">
    <tr><td style="padding:6px 0;color:#475569">Safety score</td><td style="text-align:right;font-weight:600">%.1f (%s)</td></tr>
    <tr><td style="padding:6px 0;color:#475569">Events this week</td><td style="text-align:right;font-weight:600">%d</td></tr>
    <tr><td style="padding:6px 0;color:#475569">Coaching modules</td><td style="text-align:right;font-weight:600">%d/%d (%.1f%%)</td></tr>
  </table>
  <p style="margin-top:16px;color:#64748b;font-size:12px">Frozen snapshot generated %s. Content never changes after delivery starts.</p>
</div>`,
		html.EscapeString(s.DriverName), s.WeekStart.In(loc).Format("02 Jan 2006"), s.WeekEnd.In(loc).Format("02 Jan 2006"),
		s.SafetyScore, html.EscapeString(s.RiskTier), s.EventsTotal,
		s.ModulesCompleted, s.ModulesAssigned, s.CompletionPct,
		s.GeneratedAt.UTC().Format(time.RFC3339))
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}
