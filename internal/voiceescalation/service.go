package voiceescalation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/incabvoice"
	"transport-app/internal/shared"
)

// Options tunes a Service.
type Options struct {
	// Now overrides the clock in tests.
	Now func() time.Time
	// InCab overrides the in-cab voice service (tests).
	InCab *incabvoice.Service
}

// Service evaluates the ladder for an alert and records each attempt.
type Service struct {
	repo  *Repository
	inCab *incabvoice.Service
	now   func() time.Time
}

// NewService builds a Service over the shared database.
func NewService(db *sql.DB, opts ...Options) *Service {
	s := &Service{repo: NewRepository(db), now: func() time.Time { return time.Now().UTC() }}
	if len(opts) > 0 {
		if opts[0].Now != nil {
			s.now = opts[0].Now
		}
		s.inCab = opts[0].InCab
	}
	if s.inCab == nil {
		s.inCab = incabvoice.NewService(db)
	}
	return s
}

func tenantFor(ctx context.Context, explicit string) string {
	if id := string(shared.TenantIDFromContext(ctx)); id != "" {
		return id
	}
	return strings.TrimSpace(explicit)
}

func requireTenant(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", ErrTenantRequired
	}
	return id, nil
}

func validSeverity(s string) bool {
	switch s {
	case SeverityInfo, SeverityWarning, SeverityCritical:
		return true
	}
	return false
}

// LevelInput registers or replaces one rung.
type LevelInput struct {
	TenantID     string
	AlertType    string
	Severity     string
	Level        int
	AfterSeconds int
	Action       string
	TemplateID   string
	TargetRole   string
	Enabled      *bool
}

// UpsertLevel validates the rung, keeps the ladder ordered by delay and saves
// it. Rich actions (IN_CAB_TTS, TTS_CALL_DRIVER, ...) are folded onto the
// migration's action CHECK.
func (s *Service) UpsertLevel(ctx context.Context, in LevelInput) (Level, error) {
	tenantID, err := requireTenant(tenantFor(ctx, in.TenantID))
	if err != nil {
		return Level{}, err
	}
	alertType := strings.TrimSpace(in.AlertType)
	if alertType == "" || in.Level <= 0 || in.AfterSeconds < 0 {
		return Level{}, fmt.Errorf("%w: alert_type, level > 0 and after_seconds >= 0 are required", ErrValidation)
	}
	severity := strings.ToLower(strings.TrimSpace(in.Severity))
	if severity == "" {
		severity = SeverityWarning
	}
	if !validSeverity(severity) {
		return Level{}, fmt.Errorf("%w: unknown severity %q", ErrValidation, in.Severity)
	}
	action, role, err := NormalizeAction(in.Action, in.TargetRole)
	if err != nil {
		return Level{}, fmt.Errorf("%w: unknown action %q", ErrValidation, in.Action)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	existing, err := s.repo.ListLevels(ctx, tenantID, alertType, severity, false)
	if err != nil {
		return Level{}, err
	}
	for _, other := range existing {
		if other.Level == in.Level {
			continue
		}
		if other.Level < in.Level && other.AfterSeconds > in.AfterSeconds {
			return Level{}, fmt.Errorf("%w: level %d delay must be >= level %d", ErrValidation, in.Level, other.Level)
		}
		if other.Level > in.Level && other.AfterSeconds < in.AfterSeconds {
			return Level{}, fmt.Errorf("%w: level %d delay must be <= level %d", ErrValidation, in.Level, other.Level)
		}
	}

	return s.repo.UpsertLevel(ctx, &Level{
		ID:           "vel_level_" + uuid.NewString(),
		TenantID:     tenantID,
		AlertType:    alertType,
		Severity:     severity,
		Level:        in.Level,
		AfterSeconds: in.AfterSeconds,
		Action:       action,
		TemplateID:   strings.TrimSpace(in.TemplateID),
		TargetRole:   role,
		Enabled:      enabled,
	})
}

// ListLevels returns the tenant ladder ordered by alert type/severity/level.
func (s *Service) ListLevels(ctx context.Context, tenantID, alertType string) ([]Level, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	return s.repo.ListLevels(ctx, tenantID, alertType, "", false)
}

// ResolveLanguage walks driver preference -> tenant default -> "en".
func (s *Service) ResolveLanguage(ctx context.Context, tenantID, driverID string) string {
	if strings.TrimSpace(driverID) != "" {
		if lang := s.repo.DriverLanguage(ctx, tenantID, driverID); lang != "" {
			return lang
		}
	}
	if lang := s.repo.TenantDefaultLanguage(ctx, tenantID); lang != "" {
		return lang
	}
	return DefaultLanguage
}

// Evaluate advances the ladder for one alert by at most one rung. The lowest
// due rung with no attempt wins; a live (or already finished) attempt is
// returned unchanged instead of opening a second one. A FAILED/SKIPPED attempt
// may be retried. A step not yet due returns (nil, nil).
func (s *Service) Evaluate(ctx context.Context, tenantID, alertID string) (*Log, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	alertID = strings.TrimSpace(alertID)
	if alertID == "" {
		return nil, fmt.Errorf("%w: alert id required", ErrValidation)
	}
	alert, err := s.repo.GetAlert(ctx, tenantID, alertID)
	if err != nil {
		return nil, err
	}
	levels, err := s.repo.ListLevels(ctx, tenantID, alert.AlertType, alert.Severity, true)
	if err != nil {
		return nil, err
	}
	if len(levels) == 0 {
		return nil, nil
	}
	elapsed := s.now().Sub(alert.FirstSeenAt)
	if elapsed < 0 {
		elapsed = 0
	}

	var chosen *Level
	var latest *Log
	for i := range levels {
		if time.Duration(levels[i].AfterSeconds)*time.Second > elapsed {
			break
		}
		existing, err := s.repo.FindAttempt(ctx, tenantID, alertID, levels[i].ID)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			chosen = &levels[i]
			break
		}
		if existing.Status == StatusFailed || existing.Status == StatusSkipped {
			chosen = &levels[i]
			break
		}
		s.refresh(ctx, existing)
		latest = existing
	}
	if chosen == nil {
		// Nothing new is due; return the latest live/finished attempt so the
		// caller sees the ladder's current position.
		return latest, nil
	}
	return s.execute(ctx, tenantID, alert, *chosen)
}

// refresh mirrors the linked in-cab playback state into the log.
func (s *Service) refresh(ctx context.Context, l *Log) {
	if l.VoiceQueueID == "" {
		return
	}
	queueStatus, err := s.repo.InCabStatus(ctx, l.TenantID, l.VoiceQueueID)
	if err != nil {
		return
	}
	target := l.Status
	switch queueStatus {
	case incabvoice.StatusPending, incabvoice.StatusPlaying:
		if l.Status == StatusPending {
			target = StatusSent
		}
	case incabvoice.StatusPlayed:
		target = StatusPlayed
	case incabvoice.StatusAcked:
		target = StatusAcked
	case incabvoice.StatusFailed, incabvoice.StatusExpired:
		target = StatusFailed
	}
	if target == l.Status || !CanTransition(l.Status, target) {
		return
	}
	if ok, err := s.repo.UpdateLogStatus(ctx, l.TenantID, l.ID, l.Status, target); err == nil && ok {
		l.Status = target
	}
}

func alertActors(a *Alert) (driverID, vehicleID string) {
	if strings.TrimSpace(a.Metadata) != "" {
		var m map[string]any
		if json.Unmarshal([]byte(a.Metadata), &m) == nil {
			if v, ok := m["driver_id"].(string); ok {
				driverID = v
			}
			if v, ok := m["vehicle_id"].(string); ok {
				vehicleID = v
			}
		}
	}
	if vehicleID == "" && a.EntityType == "vehicle" {
		vehicleID = a.EntityID
	}
	if driverID == "" && a.EntityType == "driver" {
		driverID = a.EntityID
	}
	return driverID, vehicleID
}

func priorityFor(severity string) string {
	switch severity {
	case SeverityCritical:
		return incabvoice.PriorityCritical
	case SeverityInfo:
		return incabvoice.PriorityNormal
	default:
		return incabvoice.PriorityHigh
	}
}

func (s *Service) execute(ctx context.Context, tenantID string, alert *Alert, level Level) (*Log, error) {
	now := s.now()
	driverID, vehicleID := alertActors(alert)
	language := s.ResolveLanguage(ctx, tenantID, driverID)
	requested := level.LadderAction()

	snap := Snapshot{
		RequestedAction: requested,
		DBAction:        level.Action,
		TargetRole:      level.TargetRole,
		Language:        language,
		TemplateID:      level.TemplateID,
	}
	log := &Log{
		ID:          "vel_" + uuid.NewString(),
		TenantID:    tenantID,
		AlertID:     alert.ID,
		LevelID:     level.ID,
		Level:       level.Level,
		DriverID:    driverID,
		VehicleID:   vehicleID,
		Language:    language,
		Action:      level.Action,
		Status:      StatusPending,
		TriggeredAt: now,
	}

	switch level.Action {
	case ActionVoice:
		tpl, err := s.repo.Template(ctx, tenantID, level.TemplateID, alert.AlertType, language)
		if err != nil {
			return nil, err
		}
		if tpl != nil {
			snap.TemplateID = tpl.ID
			snap.TemplateTitle = tpl.Title
			snap.TemplateBody = tpl.BodyTemplate
		}
		switch {
		case vehicleID == "":
			log.Status = StatusSkipped
			snap.Reason = "alert has no vehicle"
		case tpl == nil:
			log.Status = StatusSkipped
			snap.Reason = "no voice template"
		default:
			// shortcut: one-live-attempt is a check plus this dedupe key, not a
			// unique index (00205 owns the schema); concurrent evaluators could race.
			item, _, err := s.inCab.Enqueue(ctx, incabvoice.EnqueueInput{
				TenantID:  tenantID,
				VehicleID: vehicleID,
				DriverID:  driverID,
				AlertID:   alert.ID,
				AlertCode: tpl.AlertCode,
				Priority:  priorityFor(alert.Severity),
				DedupeKey: fmt.Sprintf("esc:%s:%d", alert.ID, level.Level),
			})
			if err != nil {
				log.Status = StatusFailed
				snap.Error = err.Error()
			} else {
				log.Status = StatusSent
				log.VoiceQueueID = item.ID
				log.Language = item.Language
				snap.Language = item.Language
				snap.VoiceQueueID = item.ID
				snap.RenderedText = item.RenderedText
				snap.TemplateID = item.TemplateID
			}
		}
	case ActionCall:
		tpl, err := s.repo.Template(ctx, tenantID, level.TemplateID, alert.AlertType, language)
		if err != nil {
			return nil, err
		}
		if tpl != nil {
			snap.TemplateID = tpl.ID
			snap.TemplateTitle = tpl.Title
			snap.TemplateBody = tpl.BodyTemplate
		}
		jobID, err := s.repo.CreateAlertCallJob(ctx, CallJobInput{
			TenantID: tenantID, AlertID: alert.ID, DriverID: driverID, TargetRole: level.TargetRole,
		})
		if err != nil {
			log.Status = StatusFailed
			snap.Error = err.Error()
		} else {
			log.Status = StatusSent
			snap.CallJobID = jobID
		}
	default:
		log.Status = StatusSent
	}

	details, _ := json.Marshal(snap)
	log.Details = string(details)
	inserted, err := s.repo.InsertLog(ctx, log)
	if err != nil {
		return nil, err
	}
	if !inserted {
		// A concurrent evaluator opened the live attempt first; return it
		// instead of duplicating the ladder step.
		existing, err := s.repo.FindAttempt(ctx, tenantID, alert.ID, level.ID)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return existing, nil
		}
	}
	return log, nil
}

// GetLog returns one attempt; foreign ids read as ErrNotFound.
func (s *Service) GetLog(ctx context.Context, tenantID, logID string) (Log, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return Log{}, err
	}
	return s.repo.GetLog(ctx, tenantID, logID)
}

// ListLogs returns attempts, optionally for one alert.
func (s *Service) ListLogs(ctx context.Context, tenantID, alertID string, limit int) ([]Log, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	return s.repo.ListLogs(ctx, tenantID, alertID, limit)
}

// MarkStatus advances an attempt's lifecycle (PENDING -> SENT -> PLAYED ->
// ACKED, or FAILED/SKIPPED from PENDING/SENT).
func (s *Service) MarkStatus(ctx context.Context, tenantID, logID, to string) (Log, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return Log{}, err
	}
	to = strings.ToUpper(strings.TrimSpace(to))
	current, err := s.repo.GetLog(ctx, tenantID, logID)
	if err != nil {
		return Log{}, err
	}
	if current.Status == to {
		return current, nil
	}
	if !CanTransition(current.Status, to) {
		return Log{}, fmt.Errorf("%w: %s -> %s", ErrIllegalStatus, current.Status, to)
	}
	ok, err := s.repo.UpdateLogStatus(ctx, tenantID, logID, current.Status, to)
	if err != nil {
		return Log{}, err
	}
	if !ok {
		return Log{}, fmt.Errorf("%w: status changed concurrently", ErrIllegalStatus)
	}
	return s.repo.GetLog(ctx, tenantID, logID)
}

// SnapshotOf decodes the frozen decision of a log row.
func SnapshotOf(l Log) (Snapshot, error) {
	var snap Snapshot
	if strings.TrimSpace(l.Details) == "" {
		return snap, nil
	}
	err := json.Unmarshal([]byte(l.Details), &snap)
	return snap, err
}

// IsLive reports whether a log row still owns the alert level.
func IsLive(status string) bool {
	return status == StatusPending || status == StatusSent || status == StatusPlayed
}

// ErrNoAttempt is returned by helpers that require a log row.
var ErrNoAttempt = errors.New("voice escalation: no attempt")
