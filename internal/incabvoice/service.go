package incabvoice

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/google/uuid"
)

func newID() string { return uuid.NewString() }

// Options tunes a Service. Zero values keep the defaults.
type Options struct {
	// TenantDefaultLanguage resolves the second language fallback. Returning
	// "" falls through to DefaultLanguage.
	TenantDefaultLanguage func(tenantID string) string
	// Now overrides the clock in tests.
	Now func() time.Time
	// DefaultTTL bounds a queued alert when the caller gives no expiry.
	DefaultTTL time.Duration
}

// Service resolves templates, enqueues rendered alerts and drains the queue.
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

func (s *Service) defaultTTL() time.Duration {
	if s.opt.DefaultTTL > 0 {
		return s.opt.DefaultTTL
	}
	return 15 * time.Minute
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
	case PriorityLow, PriorityNormal, PriorityHigh, PriorityCritical:
		return true
	}
	return false
}

// TemplateInput registers or replaces one localized template.
type TemplateInput struct {
	TenantID     string
	AlertCode    string
	Language     string
	Title        string
	BodyTemplate string
	TTSVoice     string
	Priority     string
	Enabled      *bool
}

func (s *Service) UpsertTemplate(ctx context.Context, in TemplateInput) (Template, error) {
	tenantID, err := requireTenant(in.TenantID)
	if err != nil {
		return Template{}, err
	}
	code := strings.TrimSpace(in.AlertCode)
	body := strings.TrimSpace(in.BodyTemplate)
	if code == "" || body == "" {
		return Template{}, fmt.Errorf("%w: alert_code and body_template required", ErrValidation)
	}
	lang := strings.TrimSpace(in.Language)
	if lang == "" {
		lang = DefaultLanguage
	}
	priority := strings.ToUpper(strings.TrimSpace(in.Priority))
	if priority == "" {
		priority = PriorityNormal
	}
	if !validPriority(priority) {
		return Template{}, fmt.Errorf("%w: unknown priority %q", ErrValidation, in.Priority)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	return s.repo.UpsertTemplate(ctx, Template{
		ID:           "vat_" + newID(),
		TenantID:     tenantID,
		AlertCode:    code,
		Language:     lang,
		Title:        in.Title,
		BodyTemplate: body,
		TTSVoice:     in.TTSVoice,
		Priority:     priority,
		Enabled:      enabled,
	})
}

func (s *Service) ListTemplates(ctx context.Context, tenantID string, limit int) ([]Template, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	return s.repo.ListTemplates(ctx, tenantID, limit)
}

// resolveTemplate walks driver preference -> tenant default -> en-IN and
// returns the first enabled template that exists.
func (s *Service) resolveTemplate(ctx context.Context, tenantID, code, driverID string) (Template, error) {
	driverLang := ""
	if strings.TrimSpace(driverID) != "" {
		lang, err := s.repo.DriverPreferredLanguage(ctx, tenantID, driverID)
		if err != nil {
			return Template{}, err
		}
		driverLang = lang
	}
	tenantLang := ""
	if s.opt.TenantDefaultLanguage != nil {
		tenantLang = strings.TrimSpace(s.opt.TenantDefaultLanguage(tenantID))
	}
	candidates := []string{}
	seen := map[string]bool{}
	for _, lang := range []string{driverLang, tenantLang, DefaultLanguage} {
		if lang == "" || seen[lang] {
			continue
		}
		seen[lang] = true
		candidates = append(candidates, lang)
	}
	for _, lang := range candidates {
		tpl, err := s.repo.GetTemplate(ctx, tenantID, code, lang)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return Template{}, err
		}
		return tpl, nil
	}
	return Template{}, fmt.Errorf("%w: %s (tried %s)", ErrTemplateNotFound, code, strings.Join(candidates, ", "))
}

// EnqueueInput asks for one spoken alert.
type EnqueueInput struct {
	TenantID    string
	VehicleID   string
	DriverID    string
	AlertID     string
	AlertCode   string
	Priority    string
	DedupeKey   string
	ScheduledAt time.Time
	ExpiresAt   time.Time
	Vars        map[string]string
}

// Enqueue resolves the language, renders the body and inserts the queue row.
// The resolved language and text are frozen on the row.
func (s *Service) Enqueue(ctx context.Context, in EnqueueInput) (QueueItem, bool, error) {
	tenantID, err := requireTenant(in.TenantID)
	if err != nil {
		return QueueItem{}, false, err
	}
	vehicleID := strings.TrimSpace(in.VehicleID)
	code := strings.TrimSpace(in.AlertCode)
	if vehicleID == "" || code == "" {
		return QueueItem{}, false, fmt.Errorf("%w: vehicle_id and alert_code required", ErrValidation)
	}
	tpl, err := s.resolveTemplate(ctx, tenantID, code, in.DriverID)
	if err != nil {
		return QueueItem{}, false, err
	}
	priority := strings.ToUpper(strings.TrimSpace(in.Priority))
	if priority == "" {
		priority = tpl.Priority
	}
	if !validPriority(priority) {
		return QueueItem{}, false, fmt.Errorf("%w: unknown priority %q", ErrValidation, in.Priority)
	}
	rendered, err := renderBody(tpl.BodyTemplate, in.Vars)
	if err != nil {
		return QueueItem{}, false, err
	}
	now := s.now()
	scheduled := in.ScheduledAt
	if scheduled.IsZero() {
		scheduled = now
	}
	expires := in.ExpiresAt
	if expires.IsZero() {
		expires = now.Add(s.defaultTTL())
	}
	dedupe := strings.TrimSpace(in.DedupeKey)
	if dedupe == "" && strings.TrimSpace(in.AlertID) != "" {
		dedupe = "alert:" + in.AlertID
	}
	return s.repo.InsertQueue(ctx, QueueItem{
		ID:           "ivq_" + newID(),
		TenantID:     tenantID,
		VehicleID:    vehicleID,
		DriverID:     strings.TrimSpace(in.DriverID),
		AlertID:      strings.TrimSpace(in.AlertID),
		AlertCode:    code,
		TemplateID:   tpl.ID,
		Language:     tpl.Language,
		RenderedText: rendered,
		Priority:     priority,
		DedupeKey:    dedupe,
		ScheduledAt:  DBTime(scheduled),
		ExpiresAt:    DBTime(expires),
	})
}

func renderBody(body string, vars map[string]string) (string, error) {
	tpl, err := template.New("voice").Option("missingkey=zero").Parse(body)
	if err != nil {
		return "", fmt.Errorf("%w: body_template: %v", ErrValidation, err)
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, vars); err != nil {
		return "", fmt.Errorf("%w: render body_template: %v", ErrValidation, err)
	}
	out := strings.TrimSpace(buf.String())
	if out == "" {
		return "", fmt.Errorf("%w: rendered text is empty", ErrValidation)
	}
	return out, nil
}

// FetchNext claims the highest-priority unexpired alert for a vehicle.
func (s *Service) FetchNext(ctx context.Context, tenantID, vehicleID string) (QueueItem, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return QueueItem{}, err
	}
	vehicleID = strings.TrimSpace(vehicleID)
	if vehicleID == "" {
		return QueueItem{}, fmt.Errorf("%w: vehicle_id required", ErrValidation)
	}
	return s.repo.FetchNext(ctx, tenantID, vehicleID, s.now())
}

// Ack records playback. Status is ACKED, PLAYED or FAILED.
func (s *Service) Ack(ctx context.Context, tenantID, id, status string) (QueueItem, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return QueueItem{}, err
	}
	to := strings.ToUpper(strings.TrimSpace(status))
	switch to {
	case StatusAcked, StatusPlayed, StatusFailed:
	default:
		return QueueItem{}, fmt.Errorf("%w: status must be ACKED, PLAYED or FAILED", ErrValidation)
	}
	item, err := s.repo.GetQueueItem(ctx, tenantID, id)
	if err != nil {
		return QueueItem{}, err
	}
	if item.Status == to {
		return item, nil
	}
	if !CanPlaybackTransition(item.Status, to) {
		return QueueItem{}, fmt.Errorf("%w: %s -> %s", ErrIllegalAck, item.Status, to)
	}
	return s.repo.UpdatePlayback(ctx, tenantID, id, item.Status, to, s.now())
}

func (s *Service) GetQueueItem(ctx context.Context, tenantID, id string) (QueueItem, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return QueueItem{}, err
	}
	return s.repo.GetQueueItem(ctx, tenantID, id)
}

func (s *Service) ListQueue(ctx context.Context, tenantID, vehicleID, status string, limit int) ([]QueueItem, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	return s.repo.ListQueue(ctx, tenantID, vehicleID, status, limit)
}
