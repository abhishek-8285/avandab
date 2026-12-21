package calljobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	driverapp "transport-app/internal/driver/application"
)

const (
	DefaultMaxAttempts = 3
	DefaultBackoffBase = time.Minute
	maxBackoff         = time.Hour
	defaultListLimit   = 100
)

// Options configures a Service. Zero values keep the safe defaults: no
// provider (calls fail closed), 3 attempts, 1 minute backoff, real clock.
type Options struct {
	Provider       Provider
	DriverCommands *driverapp.DriverAppService
	MaxAttempts    int
	BackoffBase    time.Duration
	TwiMLURL       string
	Now            func() time.Time
	// AutoIVRAlertTypes enables automatic alert IVR for these alert types
	// (default: cargo_lock_tamper). AutoIVRCooldown is the per alert+number
	// window (default 15 minutes).
	AutoIVRAlertTypes []string
	AutoIVRCooldown   time.Duration
}

// DefaultAutoIVRCooldown is the alert+number re-call window.
const DefaultAutoIVRCooldown = 15 * time.Minute

// DefaultAutoIVRAlertTypes are the critical alert types that open an IVR call
// automatically. Cargo-lock tamper is the shipped baseline.
var DefaultAutoIVRAlertTypes = []string{"cargo_lock_tamper"}

// Service owns call job lifecycle, attempts, intent capture and retry.
type Service struct {
	db              *sql.DB
	provider        Provider
	driverCommands  *driverapp.DriverAppService
	maxAttempts     int
	backoffBase     time.Duration
	twimlURL        string
	now             func() time.Time
	autoIVRTypes    map[string]bool
	autoIVRCooldown time.Duration
}

func NewService(db *sql.DB, opts Options) *Service {
	s := &Service{
		db:             db,
		provider:       opts.Provider,
		driverCommands: opts.DriverCommands,
		maxAttempts:    opts.MaxAttempts,
		backoffBase:    opts.BackoffBase,
		twimlURL:       opts.TwiMLURL,
		now:            opts.Now,
	}
	if s.provider == nil {
		s.provider = unconfiguredProvider{}
	}
	if s.driverCommands == nil && db != nil {
		s.driverCommands = driverapp.NewDriverAppService(db)
	}
	if s.maxAttempts <= 0 {
		s.maxAttempts = DefaultMaxAttempts
	}
	if s.backoffBase <= 0 {
		s.backoffBase = DefaultBackoffBase
	}
	if s.now == nil {
		s.now = time.Now
	}
	types := opts.AutoIVRAlertTypes
	if len(types) == 0 {
		types = DefaultAutoIVRAlertTypes
	}
	s.autoIVRTypes = make(map[string]bool, len(types))
	for _, t := range types {
		if t = strings.TrimSpace(t); t != "" {
			s.autoIVRTypes[t] = true
		}
	}
	s.autoIVRCooldown = opts.AutoIVRCooldown
	if s.autoIVRCooldown <= 0 {
		s.autoIVRCooldown = DefaultAutoIVRCooldown
	}
	return s
}

// ProviderName is what the job row records as its dialer.
func (s *Service) ProviderName() string { return s.provider.Name() }

// ValidateWebhook authenticates a provider callback; it fails closed when the
// provider has no shared secret.
func (s *Service) ValidateWebhook(url string, params map[string]string, signature string) error {
	return s.provider.ValidateWebhook(url, params, signature)
}

// CreateFromOfferInput opens a dispatch call for one offer.
type CreateFromOfferInput struct {
	TenantID      string
	OfferID       string
	ManualPhone   string
	RecipientName string
}

// CreateFromOffer resolves the driver phone (profile -> emergency contact ->
// manual override), rejects a second live call for the same offer and queues
// the job. ManualPhone wins when supplied.
func (s *Service) CreateFromOffer(ctx context.Context, in CreateFromOfferInput) (*Job, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	offerID := strings.TrimSpace(in.OfferID)
	if offerID == "" {
		return nil, fmt.Errorf("%w: offer id required", ErrValidation)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var driverID, bookingID, offerStatus string
	err = tx.QueryRowContext(ctx, `
		SELECT driver_id, booking_id, status FROM dispatch_offers
		WHERE id = $1 AND tenant_id = $2`, offerID, tenantID).
		Scan(&driverID, &bookingID, &offerStatus)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load dispatch offer: %w", err)
	}
	if offerStatus != "offered" {
		return nil, fmt.Errorf("%w: offer is %s", ErrValidation, offerStatus)
	}

	var live int
	// Fast typed answer; uq_call_jobs_dispatch_live (00233) is the
	// authoritative guard against concurrent creators.
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM call_jobs
		WHERE tenant_id = $1 AND dispatch_offer_id = $2
		  AND status IN ('queued', 'dialing', 'in_progress')`, tenantID, offerID).Scan(&live); err != nil {
		return nil, fmt.Errorf("check live call: %w", err)
	}
	if live > 0 {
		return nil, ErrLiveCallExists
	}

	var firstName, lastName, phone, emergency sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT first_name, last_name, phone, COALESCE(emergency_contact_phone, '')
		FROM drivers WHERE id = $1 AND tenant_id = $2`, driverID, tenantID).
		Scan(&firstName, &lastName, &phone, &emergency)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load driver: %w", err)
	}

	resolved, source := resolvePhone(in.ManualPhone, phone.String, emergency.String)
	if resolved == "" {
		return nil, ErrNoPhone
	}
	name := strings.TrimSpace(firstName.String + " " + lastName.String)
	if strings.TrimSpace(in.RecipientName) != "" {
		name = strings.TrimSpace(in.RecipientName)
	}

	id := "cj_" + uuid.NewString()
	now := s.now().UTC()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO call_jobs (id, tenant_id, purpose, booking_id, dispatch_offer_id,
			recipient_type, recipient_id, recipient_name, recipient_role, recipient_phone,
			phone_resolution_source, provider, status, next_attempt_at, created_at, updated_at)
		VALUES ($1, $2, 'dispatch_ai', $3, $4, 'driver', $5, $6, 'driver', $7, $8, $9, 'queued', $10, $10, $10)`,
		id, tenantID, bookingID, offerID, driverID, name, resolved, source, s.provider.Name(), now)
	if err != nil {
		// uq_call_jobs_dispatch_live: a concurrent creator opened a live
		// dispatch call for this offer between the check and this insert.
		if isUniqueViolation(err) {
			return nil, ErrLiveCallExists
		}
		return nil, fmt.Errorf("create call job: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, id)
}

// CreateFromAlertInput opens an IVR call for one alert.
type CreateFromAlertInput struct {
	TenantID      string
	AlertID       string
	ManualPhone   string
	RecipientName string
	RecipientType string
	// Cooldown rejects a new call for the same alert+number inside the
	// window. Zero keeps the historical behaviour (call as soon as no live
	// call owns the number).
	Cooldown time.Duration
}

// CreateFromAlert resolves the on-call phone (manual -> alert metadata ->
// user profile -> driver profile), rejects a second live call for the same
// alert and queues a purpose='alert_ivr' job. It never writes alert state:
// the DTMF callback is the only path that acknowledges an alert.
func (s *Service) CreateFromAlert(ctx context.Context, in CreateFromAlertInput) (*Job, error) {
	tenantID := strings.TrimSpace(in.TenantID)
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	alertID := strings.TrimSpace(in.AlertID)
	if alertID == "" {
		return nil, fmt.Errorf("%w: alert id required", ErrValidation)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var (
		title, status, metadata sql.NullString
		entityType, entityID    sql.NullString
		userID                  sql.NullString
	)
	err = tx.QueryRowContext(ctx, `
		SELECT title, status, COALESCE(metadata, ''), entity_type, entity_id, user_id
		FROM alerts WHERE id = $1 AND tenant_id = $2`, alertID, tenantID).
		Scan(&title, &status, &metadata, &entityType, &entityID, &userID)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load alert: %w", err)
	}
	switch status.String {
	case "resolved", "closed":
		return nil, fmt.Errorf("%w: alert is %s", ErrValidation, status.String)
	}

	// Phone resolution, most specific first. Every miss is recorded in
	// phone_resolution_source so a wrong number stays traceable.
	var metaPhone string
	if metadata.String != "" {
		var meta map[string]any
		if json.Unmarshal([]byte(metadata.String), &meta) == nil {
			for _, key := range []string{"phone", "recipient_phone", "contact_phone"} {
				if v, ok := meta[key].(string); ok && strings.TrimSpace(v) != "" {
					metaPhone = strings.TrimSpace(v)
					break
				}
			}
		}
	}
	userPhone, userName := "", ""
	if userID.String != "" {
		var phone sql.NullString
		var name sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT phone, name FROM users WHERE id = $1 AND tenant_id = $2`, userID.String, tenantID).
			Scan(&phone, &name); err != nil && err != sql.ErrNoRows {
			return nil, fmt.Errorf("load alert target: %w", err)
		}
		userPhone, userName = phone.String, name.String
	}
	driverPhone, driverName := "", ""
	if entityType.String == "driver" && entityID.String != "" {
		var phone, first, last sql.NullString
		if err := tx.QueryRowContext(ctx, `
			SELECT phone, first_name, last_name FROM drivers
			WHERE id = $1 AND tenant_id = $2`, entityID.String, tenantID).
			Scan(&phone, &first, &last); err != nil && err != sql.ErrNoRows {
			return nil, fmt.Errorf("load alert driver: %w", err)
		}
		driverPhone = phone.String
		driverName = strings.TrimSpace(first.String + " " + last.String)
	}

	phone, source := resolveAlertPhone(in.ManualPhone, metaPhone, userPhone, driverPhone)
	if phone == "" {
		return nil, ErrNoPhone
	}

	// One live call per alert+number (uq_call_jobs_alert_phone_live is the
	// authoritative guard; this check gives the typed answer).
	var live int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM call_jobs
		WHERE tenant_id = $1 AND alert_id = $2 AND recipient_phone = $3
		  AND status IN ('queued', 'dialing', 'in_progress')`,
		tenantID, alertID, phone).Scan(&live); err != nil {
		return nil, fmt.Errorf("check live call: %w", err)
	}
	if live > 0 {
		return nil, ErrLiveCallExists
	}
	if in.Cooldown > 0 {
		cutoff := s.now().UTC().Add(-in.Cooldown)
		var recent int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM call_jobs
			WHERE tenant_id = $1 AND alert_id = $2 AND recipient_phone = $3
			  AND created_at > $4`, tenantID, alertID, phone, cutoff).Scan(&recent); err != nil {
			return nil, fmt.Errorf("check ivr cooldown: %w", err)
		}
		if recent > 0 {
			return nil, ErrCooldownActive
		}
	}
	name := strings.TrimSpace(in.RecipientName)
	if name == "" {
		for _, cand := range []string{userName, driverName, title.String} {
			if strings.TrimSpace(cand) != "" {
				name = strings.TrimSpace(cand)
				break
			}
		}
	}
	recipientType := strings.TrimSpace(in.RecipientType)
	if recipientType == "" {
		recipientType = RecipientDispatcher
	}
	recipientID := userID.String
	if recipientID == "" {
		recipientID = entityID.String
	}

	id := "cj_" + uuid.NewString()
	now := s.now().UTC()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO call_jobs (id, tenant_id, purpose, alert_id, recipient_type,
			recipient_id, recipient_name, recipient_role, recipient_phone,
			phone_resolution_source, provider, status, next_attempt_at, created_at, updated_at)
		VALUES ($1, $2, 'alert_ivr', $3, $4, NULLIF($5, ''), $6, 'on_call', $7, $8, $9, 'queued', $10, $10, $10)`,
		id, tenantID, alertID, recipientType, recipientID, name, phone, source, s.provider.Name(), now)
	if err != nil {
		if isUniqueViolation(err) {
			// uq_call_jobs_alert_phone_live: a concurrent creator opened a
			// live call for this alert+number.
			return nil, ErrLiveCallExists
		}
		return nil, fmt.Errorf("create call job: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, id)
}

func resolveAlertPhone(manual, meta, user, driver string) (phone, source string) {
	if m := strings.TrimSpace(manual); m != "" {
		return m, "manual"
	}
	if m := strings.TrimSpace(meta); m != "" {
		return m, "alert_target"
	}
	if u := strings.TrimSpace(user); u != "" {
		return u, "alert_target"
	}
	if d := strings.TrimSpace(driver); d != "" {
		return d, "driver_profile"
	}
	return "", ""
}

// autoIVRStep mirrors the subset of the escalation schedule AutoIVR reads.
type autoIVRStep struct {
	TargetRole string   `json:"target_role"`
	Recipients []string `json:"recipients"`
}

// AutoIVR opens IVR calls for a newly raised critical alert of a configured
// type. Recipients come from the rule's escalation schedule (explicit phone
// recipients and target-role user phones); when the schedule yields no phone
// it falls back to CreateFromAlert's alert-target resolution. One live call
// per alert+number and the cooldown are enforced by CreateFromAlert, so a
// repeated hook invocation is a no-op inside the window.
func (s *Service) AutoIVR(ctx context.Context, tenantID, alertID string) ([]*Job, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, ErrTenantRequired
	}
	alertID = strings.TrimSpace(alertID)
	if alertID == "" {
		return nil, fmt.Errorf("%w: alert id required", ErrValidation)
	}
	var alertType, severity, status, ruleID string
	err := s.db.QueryRowContext(ctx, `SELECT alert_type, severity, status, COALESCE(rule_id, '')
		FROM alerts WHERE id = $1 AND tenant_id = $2`, alertID, tenantID).
		Scan(&alertType, &severity, &status, &ruleID)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load alert for auto ivr: %w", err)
	}
	if status == "resolved" || status == "closed" || severity != "critical" || !s.autoIVRTypes[alertType] {
		return nil, nil
	}

	phones := []string{}
	seen := map[string]bool{}
	add := func(raw string) {
		p := normalizePhone(raw)
		if p == "" || seen[p] || len(phones) >= 5 {
			return
		}
		seen[p] = true
		phones = append(phones, p)
	}

	if ruleID != "" {
		var schedule sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT escalation_schedule FROM alert_rules WHERE id = $1`, ruleID).
			Scan(&schedule)
		if err != nil && err != sql.ErrNoRows {
			return nil, fmt.Errorf("load escalation schedule: %w", err)
		}
		if schedule.Valid && strings.TrimSpace(schedule.String) != "" {
			var steps []autoIVRStep
			if json.Unmarshal([]byte(schedule.String), &steps) == nil {
				for _, step := range steps {
					for _, raw := range step.Recipients {
						if looksLikePhone(raw) {
							add(raw)
							continue
						}
						// A user id recipient resolves to that tenant user's phone.
						var phone string
						_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(phone, '') FROM users
							WHERE id = $1 AND tenant_id = $2`, raw, tenantID).Scan(&phone)
						add(phone)
					}
					if role := strings.TrimSpace(step.TargetRole); role != "" {
						for _, phone := range s.rolePhones(ctx, tenantID, role) {
							add(phone)
						}
					}
				}
			}
		}
	}

	if len(phones) == 0 {
		job, err := s.CreateFromAlert(ctx, CreateFromAlertInput{
			TenantID: tenantID, AlertID: alertID, Cooldown: s.autoIVRCooldown,
		})
		if err != nil {
			return nil, err
		}
		return []*Job{job}, nil
	}

	var jobs []*Job
	var firstErr error
	for _, phone := range phones {
		job, err := s.CreateFromAlert(ctx, CreateFromAlertInput{
			TenantID: tenantID, AlertID: alertID, ManualPhone: phone, Cooldown: s.autoIVRCooldown,
		})
		switch {
		case err == nil:
			jobs = append(jobs, job)
		case errors.Is(err, ErrLiveCallExists), errors.Is(err, ErrCooldownActive), errors.Is(err, ErrNoPhone):
			// Expected: the number already has a live or recent call.
		default:
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return jobs, firstErr
}

// rolePhones resolves up to three active tenant users of a role with a phone.
func (s *Service) rolePhones(ctx context.Context, tenantID, role string) []string {
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(u.phone, '')
		FROM users u JOIN roles ro ON ro.id = u.role_id
		WHERE u.tenant_id = $1 AND u.status = 'active'
		  AND lower(ro.name) = lower($2) AND COALESCE(u.phone, '') != ''
		ORDER BY u.created_at LIMIT 3`, tenantID, role)
	if err != nil {
		return nil
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var phone string
		if rows.Scan(&phone) == nil {
			out = append(out, phone)
		}
	}
	return out
}

// normalizePhone keeps a dialable E.164-ish number: a leading + and digits.
func normalizePhone(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for i, r := range raw {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func looksLikePhone(raw string) bool {
	p := normalizePhone(raw)
	digits := strings.TrimPrefix(p, "+")
	return len(digits) >= 8 && len(digits) <= 15
}

// Get returns one tenant-scoped job; foreign ids read as ErrNotFound.
func (s *Service) Get(ctx context.Context, tenantID, jobID string) (*Job, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+jobColumns+`
		FROM call_jobs WHERE id = $1 AND tenant_id = $2`, jobID, tenantID)
	job, err := scanJob(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return job, nil
}

// ListFilter narrows the call queue.
type ListFilter struct {
	Status string
	Limit  int
	Offset int
}

// List returns the tenant's queue, newest first.
func (s *Service) List(ctx context.Context, tenantID string, f ListFilter) ([]Job, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = defaultListLimit
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	query := `SELECT ` + jobColumns + ` FROM call_jobs WHERE tenant_id = $1`
	args := []any{tenantID}
	if f.Status != "" {
		query += ` AND status = $2`
		args = append(args, f.Status)
	}
	query += fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	args = append(args, limit, f.Offset)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Job
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *job)
	}
	return out, rows.Err()
}

// Attempts returns the attempt timeline of a tenant-owned job.
func (s *Service) Attempts(ctx context.Context, tenantID, jobID string) ([]Attempt, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+attemptColumns+`
		FROM call_attempts a
		JOIN call_jobs j ON j.id = a.job_id AND j.tenant_id = $2
		WHERE a.job_id = $1 ORDER BY a.attempt_no DESC`, jobID, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Attempt
	for rows.Next() {
		att, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *att)
	}
	return out, rows.Err()
}

// Detail returns a job and its attempts.
func (s *Service) Detail(ctx context.Context, tenantID, jobID string) (*Detail, error) {
	job, err := s.Get(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	attempts, err := s.Attempts(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	return &Detail{Job: *job, Attempts: attempts}, nil
}

// Trigger starts the next attempt for a queued job. The job row is claimed
// with a compare-and-set so two triggers cannot both dial.
func (s *Service) Trigger(ctx context.Context, tenantID, jobID string) (*Attempt, error) {
	job, err := s.Get(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	if job.DispatchOfferID != "" {
		var live int
		if err := s.db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM call_jobs
			WHERE tenant_id = $1 AND dispatch_offer_id = $2 AND id != $3
			  AND status IN ('queued', 'dialing', 'in_progress')`,
			tenantID, job.DispatchOfferID, jobID).Scan(&live); err != nil {
			return nil, fmt.Errorf("check live call: %w", err)
		}
		if live > 0 {
			return nil, ErrLiveCallExists
		}
	}

	now := s.now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE call_jobs SET status = 'dialing', attempts = attempts + 1,
		       next_attempt_at = NULL, updated_at = $3
		WHERE id = $1 AND tenant_id = $2 AND status = 'queued'`, jobID, tenantID, now)
	if err != nil {
		// A racing live call for the same offer won the index.
		if isUniqueViolation(err) {
			return nil, ErrLiveCallExists
		}
		return nil, fmt.Errorf("claim call job: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotDialable
	}

	attemptNo := job.Attempts + 1
	attemptID := "ca_" + uuid.NewString()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO call_attempts (id, tenant_id, job_id, attempt_no, status, started_at, created_at)
		VALUES ($1, $2, $3, $4, 'initiated', $5, $5)`,
		attemptID, tenantID, jobID, attemptNo, now); err != nil {
		if retryErr := s.scheduleRetry(ctx, tenantID, jobID, attemptNo, AttemptFailed); retryErr != nil {
			return nil, fmt.Errorf("schedule retry: %w (create attempt: %v)", retryErr, err)
		}
		return nil, fmt.Errorf("create call attempt: %w", err)
	}

	providerCallID, callErr := s.provider.PlaceCall(ctx, CallRequest{
		To: job.RecipientPhone, TwiMLURL: s.twimlURL, JobID: job.ID,
	})
	if callErr != nil {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE call_attempts SET status = 'failed', ended_at = $2 WHERE id = $1`,
			attemptID, s.now().UTC())
		if retryErr := s.scheduleRetry(ctx, tenantID, jobID, attemptNo, AttemptFailed); retryErr != nil {
			return nil, fmt.Errorf("schedule retry: %w (provider: %v)", retryErr, callErr)
		}
		return nil, callErr
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE call_attempts SET provider_call_id = $2 WHERE id = $1`,
		attemptID, providerCallID); err != nil {
		_, _ = s.db.ExecContext(ctx, `
			UPDATE call_attempts SET status = 'failed', ended_at = $2 WHERE id = $1`,
			attemptID, s.now().UTC())
		if retryErr := s.scheduleRetry(ctx, tenantID, jobID, attemptNo, AttemptFailed); retryErr != nil {
			return nil, fmt.Errorf("schedule retry: %w (attach provider call id: %v)", retryErr, err)
		}
		return nil, fmt.Errorf("attach provider call id: %w", err)
	}
	return s.attemptByID(ctx, tenantID, attemptID)
}

// staleDialAfter is how long a 'dialing' claim may sit before a crashed
// attempt is reclaimed: RunDue only picks 'queued', so without this a crash
// between the CAS and the provider call strands the job forever.
const staleDialAfter = 5 * time.Minute

// RunDue dials queued jobs whose next_attempt_at has passed. It is the worker
// entry point and the deterministic hook the retry tests drive.
func (s *Service) RunDue(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 50
	}
	now := s.now().UTC()
	if _, err := s.db.ExecContext(ctx, `UPDATE call_jobs
		SET status = 'queued', next_attempt_at = $1, updated_at = $1
		WHERE status = 'dialing' AND updated_at < $2`, now, now.Add(-staleDialAfter)); err != nil {
		return 0, fmt.Errorf("reclaim stale dialing: %w", err)
	}
	type due struct{ id, tenant string }
	jobs, err := func() ([]due, error) {
		rows, err := s.db.QueryContext(ctx, `
			SELECT id, tenant_id FROM call_jobs
			WHERE status = 'queued' AND (next_attempt_at IS NULL OR next_attempt_at <= $1)
			ORDER BY created_at LIMIT $2`, now, limit)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out []due
		for rows.Next() {
			var d due
			if err := rows.Scan(&d.id, &d.tenant); err != nil {
				return nil, err
			}
			out = append(out, d)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return 0, err
	}

	dialed := 0
	var firstErr error
	for _, d := range jobs {
		_, err := s.Trigger(ctx, d.tenant, d.id)
		switch {
		case err == nil:
			dialed++
		case errors.Is(err, ErrLiveCallExists), errors.Is(err, ErrNotDialable):
			// Expected: another call owns the offer, or the job moved on.
		default:
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return dialed, firstErr
}

// PurposeForProviderCall returns the job purpose behind a provider call id so
// the webhook can serve the right IVR script. Unknown ids read as
// ErrAttemptNotFound.
func (s *Service) PurposeForProviderCall(ctx context.Context, providerCallID string) (string, error) {
	if strings.TrimSpace(providerCallID) == "" {
		return "", ErrAttemptNotFound
	}
	var purpose string
	err := s.db.QueryRowContext(ctx, `
		SELECT j.purpose FROM call_attempts a
		JOIN call_jobs j ON j.id = a.job_id
		WHERE a.provider_call_id = $1`, providerCallID).Scan(&purpose)
	if err == sql.ErrNoRows {
		return "", ErrAttemptNotFound
	}
	return purpose, err
}

// CallbackEvent is a normalized provider callback (status, DTMF or speech).
type CallbackEvent struct {
	ProviderCallID string
	Status         string
	DTMF           string
	Speech         string
	TranscriptRef  string
	RecordingRef   string
}

// HandleCallback applies one provider callback. It is idempotent: the attempt
// status only moves forward, and an intent is claimed once (intent IS NULL)
// before it is applied through ProcessDriverCommand.
func (s *Service) HandleCallback(ctx context.Context, ev CallbackEvent) (*Attempt, error) {
	providerCallID := strings.TrimSpace(ev.ProviderCallID)
	if providerCallID == "" {
		return nil, fmt.Errorf("%w: provider call id required", ErrValidation)
	}
	att, job, err := s.attemptByProviderID(ctx, providerCallID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	status := mapProviderStatus(ev.Status)

	// Refs and digits are coalesced, so a duplicate callback writes the same
	// values; the status only moves forward.
	if _, err := s.db.ExecContext(ctx, `
		UPDATE call_attempts
		SET dtmf_digits = COALESCE(NULLIF($2, ''), dtmf_digits),
		    transcript_ref = COALESCE(NULLIF($3, ''), transcript_ref),
		    recording_ref = COALESCE(NULLIF($4, ''), recording_ref)
		WHERE id = $1`,
		att.ID, ev.DTMF, ev.TranscriptRef, ev.RecordingRef); err != nil {
		return nil, fmt.Errorf("record attempt media: %w", err)
	}
	if status != "" && attemptRank(status) > attemptRank(att.Status) {
		ended := any(nil)
		if isTerminalAttempt(status) {
			ended = now
		}
		if _, err := s.db.ExecContext(ctx, `
			UPDATE call_attempts SET status = $2, ended_at = COALESCE(ended_at, $3)
			WHERE id = $1`, att.ID, status, ended); err != nil {
			return nil, fmt.Errorf("update attempt status: %w", err)
		}
	}

	// Intent capture is claimed exactly once. A cancelled job ignores late
	// answers: the operator already ended the call.
	intent := ParseIntent(ev.DTMF, ev.Speech)
	if job.Purpose == PurposeAlertIVR {
		intent = ParseAlertIntent(ev.DTMF, ev.Speech)
	}
	if intent.Kind != "" && att.Intent == "" && job.Status != JobCancelled {
		res, err := s.db.ExecContext(ctx, `
			UPDATE call_attempts SET intent = $2, ack_status = $2, ack_at = $3
			WHERE id = $1 AND intent IS NULL`, att.ID, intent.Kind, now)
		if err != nil {
			return nil, fmt.Errorf("claim intent: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 1 {
			var effect string
			var applyErr error
			if job.Purpose == PurposeAlertIVR {
				effect, applyErr = s.applyAlertIntent(ctx, job, intent, now)
			} else {
				effect, applyErr = s.applyIntent(ctx, job, intent)
			}
			if applyErr != nil {
				// Release the claim: the driver command is idempotent by
				// command id, so a provider retry can safely re-apply.
				_, _ = s.db.ExecContext(ctx, `
					UPDATE call_attempts SET intent = NULL, ack_status = NULL, ack_at = NULL
					WHERE id = $1 AND intent = $2`, att.ID, intent.Kind)
				return nil, applyErr
			}
			if _, err := s.db.ExecContext(ctx, `
				UPDATE call_jobs SET status = 'completed', outcome = $2,
				       dispatch_effect = $3, next_attempt_at = NULL, updated_at = $4
				WHERE id = $1 AND status NOT IN ('completed', 'failed', 'no_answer', 'cancelled')`,
				job.ID, intent.outcome(), effect, now); err != nil {
				return nil, fmt.Errorf("apply intent outcome: %w", err)
			}
		}
	} else if intent.Kind == "" && status != "" {
		if err := s.applyStatusTransition(ctx, job, status, now); err != nil {
			return nil, err
		}
	}

	return s.attemptByID(ctx, job.TenantID, att.ID)
}

// applyStatusTransition moves the job with the attempt: answered -> live,
// terminal without intent -> retry/backoff or a terminal job.
func (s *Service) applyStatusTransition(ctx context.Context, job *Job, attemptStatus string, now time.Time) error {
	switch attemptStatus {
	case AttemptRinging:
		_, err := s.db.ExecContext(ctx, `
			UPDATE call_jobs SET updated_at = $3
			WHERE id = $1 AND tenant_id = $2 AND status = 'dialing'`, job.ID, job.TenantID, now)
		return err
	case AttemptAnswered:
		_, err := s.db.ExecContext(ctx, `
			UPDATE call_jobs SET status = 'in_progress', updated_at = $3
			WHERE id = $1 AND tenant_id = $2 AND status = 'dialing'`, job.ID, job.TenantID, now)
		return err
	case AttemptNoAnswer, AttemptBusy, AttemptFailed, AttemptCancelled:
		return s.scheduleRetry(ctx, job.TenantID, job.ID, job.Attempts, attemptStatus)
	case AttemptCompleted:
		_, err := s.db.ExecContext(ctx, `
			UPDATE call_jobs SET status = 'completed', outcome = COALESCE(outcome, 'completed'),
			       next_attempt_at = NULL, updated_at = $3
			WHERE id = $1 AND tenant_id = $2 AND status IN ('dialing', 'in_progress')`,
			job.ID, job.TenantID, now)
		return err
	}
	return nil
}

// scheduleRetry backs off exponentially from the attempt count and stops at
// maxAttempts with an honest terminal status.
func (s *Service) scheduleRetry(ctx context.Context, tenantID, jobID string, attempts int, reason string) error {
	now := s.now().UTC()
	if attempts >= s.maxAttempts {
		status := JobFailed
		if reason == AttemptNoAnswer {
			status = JobNoAnswer
		}
		_, err := s.db.ExecContext(ctx, `
			UPDATE call_jobs SET status = $3, outcome = $3, next_attempt_at = NULL, updated_at = $4
			WHERE id = $1 AND tenant_id = $2 AND status IN ('dialing', 'in_progress')`,
			jobID, tenantID, status, now)
		return err
	}
	next := now.Add(s.backoff(attempts))
	_, err := s.db.ExecContext(ctx, `
		UPDATE call_jobs SET status = 'queued', next_attempt_at = $3, updated_at = $4
		WHERE id = $1 AND tenant_id = $2 AND status IN ('dialing', 'in_progress')`,
		jobID, tenantID, next, now)
	return err
}

func (s *Service) backoff(attempts int) time.Duration {
	d := s.backoffBase
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= maxBackoff {
			return maxBackoff
		}
	}
	return d
}

// applyIntent routes the answer through the existing driver command path.
// Offer state is never written here.
func (s *Service) applyIntent(ctx context.Context, job *Job, in Intent) (string, error) {
	cmd := driverapp.DriverCommandRequest{
		CommandID: fmt.Sprintf("calljob:%s:%s", job.ID, in.Kind),
	}
	switch in.Kind {
	case IntentAccept:
		if job.DispatchOfferID == "" {
			return "", fmt.Errorf("%w: no dispatch offer on call job", ErrValidation)
		}
		cmd.Type = "ACCEPT_OFFER"
		cmd.Payload = map[string]interface{}{"offer_id": job.DispatchOfferID}
	case IntentDecline:
		if job.DispatchOfferID == "" {
			return "", fmt.Errorf("%w: no dispatch offer on call job", ErrValidation)
		}
		cmd.Type = "REJECT_OFFER"
		cmd.Payload = map[string]interface{}{"offer_id": job.DispatchOfferID}
	case IntentCallback, IntentETA:
		// No offer state changes for a callback request or an ETA.
		if job.DispatchOfferID != "" {
			_, _ = s.db.ExecContext(ctx, `
				UPDATE dispatch_offers SET response_channel = 'ivr', response_reason = $3
				WHERE id = $1 AND tenant_id = $2`, job.DispatchOfferID, job.TenantID, in.effect())
		}
		return in.effect(), nil
	default:
		return "", fmt.Errorf("%w: unknown intent %q", ErrValidation, in.Kind)
	}

	resp, err := s.driverCommands.ProcessDriverCommand(ctx, job.TenantID, job.RecipientID, cmd)
	if err != nil {
		return "", fmt.Errorf("apply %s intent: %w", in.Kind, err)
	}
	if job.DispatchOfferID != "" {
		if _, err := s.db.ExecContext(ctx, `
			UPDATE dispatch_offers SET response_channel = 'ivr', response_reason = $3
			WHERE id = $1 AND tenant_id = $2`, job.DispatchOfferID, job.TenantID, in.Kind); err != nil {
			return "", fmt.Errorf("record offer response provenance: %w", err)
		}
	}
	effect := strings.ToLower(resp.Status)
	if resp.TripID != "" {
		effect += ":trip=" + resp.TripID
	}
	return effect, nil
}

// applyAlertIntent applies the IVR answer to the originating alert. The
// guarded UPDATEs make replays harmless: a resolved alert is never reopened.
func (s *Service) applyAlertIntent(ctx context.Context, job *Job, in Intent, now time.Time) (string, error) {
	if job.AlertID == "" {
		return "", fmt.Errorf("%w: no alert on call job", ErrValidation)
	}
	actor := "ivr:" + job.RecipientPhone
	switch in.Kind {
	case IntentAck:
		if _, err := s.db.ExecContext(ctx, `
			UPDATE alerts
			SET status = 'acknowledged', ack_status = 'acked', next_escalation_at = NULL,
			    acked_by = $3, acked_at = $4, updated_at = $4
			WHERE id = $1 AND tenant_id = $2 AND status IN ('open', 'escalated')`,
			job.AlertID, job.TenantID, actor, now); err != nil {
			return "", fmt.Errorf("ack alert: %w", err)
		}
		return "alert:acknowledged", nil
	case IntentEscalate:
		if _, err := s.db.ExecContext(ctx, `
			UPDATE alerts SET status = 'escalated', next_escalation_at = $3, updated_at = $3
			WHERE id = $1 AND tenant_id = $2 AND status IN ('open', 'escalated')`,
			job.AlertID, job.TenantID, now); err != nil {
			return "", fmt.Errorf("escalate alert: %w", err)
		}
		return "alert:escalated", nil
	case IntentCallback:
		if _, err := s.db.ExecContext(ctx, `
			UPDATE alerts SET updated_at = $3
			WHERE id = $1 AND tenant_id = $2 AND status NOT IN ('resolved', 'closed')`,
			job.AlertID, job.TenantID, now); err != nil {
			return "", fmt.Errorf("record callback request: %w", err)
		}
		return "alert:callback_requested", nil
	}
	return "", fmt.Errorf("%w: unknown alert intent %q", ErrValidation, in.Kind)
}

// Cancel closes a live job; an already-cancelled job is returned as-is.
func (s *Service) Cancel(ctx context.Context, tenantID, jobID string) (*Job, error) {
	now := s.now().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE call_jobs SET status = 'cancelled', outcome = COALESCE(outcome, 'cancelled'),
		       next_attempt_at = NULL, updated_at = $3
		WHERE id = $1 AND tenant_id = $2 AND status IN ('queued', 'dialing', 'in_progress')`,
		jobID, tenantID, now)
	if err != nil {
		return nil, fmt.Errorf("cancel call job: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		job, err := s.Get(ctx, tenantID, jobID)
		if err != nil {
			return nil, err
		}
		if job.Status == JobCancelled {
			return job, nil
		}
		return nil, ErrNotCancellable
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE call_attempts SET status = 'cancelled', ended_at = COALESCE(ended_at, $2)
		WHERE job_id = $1 AND status NOT IN ('completed', 'failed', 'no_answer', 'busy', 'cancelled')`,
		jobID, now); err != nil {
		return nil, fmt.Errorf("cancel call attempts: %w", err)
	}
	return s.Get(ctx, tenantID, jobID)
}

// ── row plumbing ───────────────────────────────────────────────────────────

const jobColumns = `id, tenant_id, purpose, COALESCE(booking_id, ''), COALESCE(trip_id, ''),
	COALESCE(dispatch_offer_id, ''), COALESCE(alert_id, ''), recipient_type,
	COALESCE(recipient_id, ''), recipient_name, recipient_role, recipient_phone,
	phone_resolution_source, provider, status, attempts, next_attempt_at,
	COALESCE(outcome, ''), COALESCE(dispatch_effect, ''), created_at, updated_at`

const attemptColumns = `a.id, a.tenant_id, a.job_id, a.attempt_no, COALESCE(a.provider_call_id, ''),
	a.status, COALESCE(a.dtmf_digits, ''), COALESCE(a.ack_status, ''), a.ack_at,
	COALESCE(a.intent, ''), a.confidence, COALESCE(a.transcript_ref, ''),
	COALESCE(a.recording_ref, ''), a.started_at, a.ended_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanJob(sc rowScanner) (*Job, error) {
	var (
		j                      Job
		next, created, updated sql.NullString
	)
	if err := sc.Scan(&j.ID, &j.TenantID, &j.Purpose, &j.BookingID, &j.TripID,
		&j.DispatchOfferID, &j.AlertID, &j.RecipientType, &j.RecipientID,
		&j.RecipientName, &j.RecipientRole, &j.RecipientPhone,
		&j.PhoneResolutionSource, &j.Provider, &j.Status, &j.Attempts, &next,
		&j.Outcome, &j.DispatchEffect, &created, &updated); err != nil {
		return nil, err
	}
	j.NextAttemptAt = parseDBTime(next)
	if t := parseDBTime(created); t != nil {
		j.CreatedAt = *t
	}
	if t := parseDBTime(updated); t != nil {
		j.UpdatedAt = *t
	}
	return &j, nil
}

func scanAttempt(sc rowScanner) (*Attempt, error) {
	var (
		a                   Attempt
		ack, ended, started sql.NullString
		confidence          sql.NullFloat64
	)
	if err := sc.Scan(&a.ID, &a.TenantID, &a.JobID, &a.AttemptNo, &a.ProviderCallID,
		&a.Status, &a.DTMFDigits, &a.AckStatus, &ack, &a.Intent, &confidence,
		&a.TranscriptRef, &a.RecordingRef, &started, &ended); err != nil {
		return nil, err
	}
	a.AckAt = parseDBTime(ack)
	a.EndedAt = parseDBTime(ended)
	if t := parseDBTime(started); t != nil {
		a.StartedAt = *t
	}
	if confidence.Valid {
		v := confidence.Float64
		a.Confidence = &v
	}
	return &a, nil
}

func (s *Service) attemptByID(ctx context.Context, tenantID, attemptID string) (*Attempt, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+attemptColumns+`
		FROM call_attempts a WHERE a.id = $1 AND a.tenant_id = $2`, attemptID, tenantID)
	att, err := scanAttempt(row)
	if err == sql.ErrNoRows {
		return nil, ErrAttemptNotFound
	}
	return att, err
}

func (s *Service) attemptByProviderID(ctx context.Context, providerCallID string) (*Attempt, *Job, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+attemptColumns+`,
		`+prefixedJobColumns+`
		FROM call_attempts a
		JOIN call_jobs j ON j.id = a.job_id
		WHERE a.provider_call_id = $1`, providerCallID)
	att, job, err := scanAttemptWithJob(row)
	if err == sql.ErrNoRows {
		return nil, nil, ErrAttemptNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	return att, job, nil
}

const prefixedJobColumns = `j.id, j.tenant_id, j.purpose, COALESCE(j.booking_id, ''), COALESCE(j.trip_id, ''),
	COALESCE(j.dispatch_offer_id, ''), COALESCE(j.alert_id, ''), j.recipient_type,
	COALESCE(j.recipient_id, ''), j.recipient_name, j.recipient_role, j.recipient_phone,
	j.phone_resolution_source, j.provider, j.status, j.attempts, j.next_attempt_at,
	COALESCE(j.outcome, ''), COALESCE(j.dispatch_effect, ''), j.created_at, j.updated_at`

func scanAttemptWithJob(sc rowScanner) (*Attempt, *Job, error) {
	var (
		a                   Attempt
		ack, ended, started sql.NullString
		confidence          sql.NullFloat64
		j                   Job
		next, created, upd  sql.NullString
	)
	if err := sc.Scan(&a.ID, &a.TenantID, &a.JobID, &a.AttemptNo, &a.ProviderCallID,
		&a.Status, &a.DTMFDigits, &a.AckStatus, &ack, &a.Intent, &confidence,
		&a.TranscriptRef, &a.RecordingRef, &started, &ended,
		&j.ID, &j.TenantID, &j.Purpose, &j.BookingID, &j.TripID, &j.DispatchOfferID,
		&j.AlertID, &j.RecipientType, &j.RecipientID, &j.RecipientName, &j.RecipientRole,
		&j.RecipientPhone, &j.PhoneResolutionSource, &j.Provider, &j.Status, &j.Attempts,
		&next, &j.Outcome, &j.DispatchEffect, &created, &upd); err != nil {
		return nil, nil, err
	}
	a.AckAt = parseDBTime(ack)
	a.EndedAt = parseDBTime(ended)
	if t := parseDBTime(started); t != nil {
		a.StartedAt = *t
	}
	if confidence.Valid {
		v := confidence.Float64
		a.Confidence = &v
	}
	j.NextAttemptAt = parseDBTime(next)
	if t := parseDBTime(created); t != nil {
		j.CreatedAt = *t
	}
	if t := parseDBTime(upd); t != nil {
		j.UpdatedAt = *t
	}
	return &a, &j, nil
}

func resolvePhone(manual, driverPhone, emergency string) (phone, source string) {
	if m := strings.TrimSpace(manual); m != "" {
		return m, "manual"
	}
	if p := strings.TrimSpace(driverPhone); p != "" {
		return p, "driver_profile"
	}
	if e := strings.TrimSpace(emergency); e != "" {
		return e, "fallback"
	}
	return "", ""
}

func parseDBTime(ns sql.NullString) *time.Time {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil
	}
	s := strings.TrimSpace(ns.String)
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}

// isUniqueViolation normalizes SQLite and Postgres unique errors.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "23505")
}
