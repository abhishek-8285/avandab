// Package coaching is the application layer for the coaching module library
// (00197-00199) and its delivery (00200): assigning a module to a driver with
// frozen content, consent-gated WhatsApp/SMS invitations carrying only a
// hashed bearer token, the public token landing, quiz/acknowledgement progress,
// and opt-out/expiry cleanup.
package coaching

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Sentinel errors. Handlers map ErrNotFound and every cross-tenant miss to
// 404 so a probe cannot tell "exists in another org" from "does not exist".
var (
	ErrNotFound         = errors.New("coaching: not found")
	ErrInvalidInput     = errors.New("coaching: invalid input")
	ErrAlreadyOpen      = errors.New("coaching: an open assignment already exists for this driver and module")
	ErrConsentRequired  = errors.New("coaching: driver has not opted in to coaching")
	ErrAssignmentClosed = errors.New("coaching: assignment is no longer open")
	ErrTokenExpired     = errors.New("coaching: invitation link has expired")
	ErrTokenRevoked     = errors.New("coaching: invitation link has been revoked")
	ErrAcknowledgement  = errors.New("coaching: acknowledgement is not available yet")
	ErrDuplicate        = errors.New("coaching: duplicate")
)

// Assignment statuses mirror coaching_assignments.status.
const (
	StatusAssigned     = "ASSIGNED"
	StatusInProgress   = "IN_PROGRESS"
	StatusCompleted    = "COMPLETED"
	StatusAcknowledged = "ACKNOWLEDGED"
	StatusExpired      = "EXPIRED"
	StatusCancelled    = "CANCELLED"
)

// OpenAssignmentStatuses are the statuses that block a second assignment for
// the same driver+module (enforced atomically on insert).
var OpenAssignmentStatuses = []string{StatusAssigned, StatusInProgress}

// Invitation delivery statuses mirror coaching_invitations.delivery_status.
const (
	DeliveryPending = "PENDING"
	DeliverySent    = "SENT"
	DeliveryFailed  = "FAILED"
	DeliveryExpired = "EXPIRED"
	DeliveryRevoked = "REVOKED"
)

// Invitation channels mirror coaching_invitations.channel. comm_outbox only
// accepts email/whatsapp, so SMS invitations stay a known limitation rather
// than rebuilding that table's CHECK.
const (
	ChannelWhatsApp = "WHATSAPP"
	ChannelSMS      = "SMS"
)

// Source mirrors coaching_assignments.source.
const (
	SourceManual       = "MANUAL"
	SourceRiskEvent    = "RISK_EVENT"
	SourceWeeklyReport = "WEEKLY_REPORT"
	SourceAuto         = "AUTO"
)

// ContentStep is one ordered step in a module's content_json document.
// video/policy/ack steps are informational; quiz steps are scored.
type ContentStep struct {
	Type         string   `json:"type"`
	Title        string   `json:"title"`
	Body         string   `json:"body"`
	MediaURL     string   `json:"media_url,omitempty"`
	Question     string   `json:"question,omitempty"`
	Options      []string `json:"options,omitempty"`
	CorrectIndex int      `json:"correct_index,omitempty"`
}

// Step kinds.
const (
	StepVideo  = "video"
	StepPolicy = "policy"
	StepQuiz   = "quiz"
	StepAck    = "ack"
)

// Module is a coaching_modules row plus the fields delivery needs.
type Module struct {
	ID                      string
	TenantID                string
	Code                    string
	Title                   string
	Description             string
	Category                string
	Source                  string
	DefaultLocale           string
	DurationSeconds         int
	ContentJSON             string
	QuizPassPercent         int
	AcknowledgementRequired bool
	Status                  string
}

// Localization is a coaching_module_localizations row.
type Localization struct {
	ModuleID    string
	Locale      string
	Title       string
	Description string
	ContentJSON string
}

// Driver is the consent/contact slice of a drivers row.
type Driver struct {
	ID              string
	TenantID        string
	Code            string
	Name            string
	Phone           string
	Email           string
	PreferredLocale string
	CoachingOptIn   bool
	CoachingOptInAt *time.Time
}

// Assignment is a coaching_assignments row.
type Assignment struct {
	ID             string
	TenantID       string
	DriverID       string
	ModuleID       string
	Source         string
	ContentJSON    string
	ContentHash    string
	Status         string
	QuizScore      *int
	DueAt          *time.Time
	AcknowledgedAt *time.Time
	CompletedAt    *time.Time
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// AssignmentView joins the assignment with display fields for the console.
type AssignmentView struct {
	Assignment
	DriverName  string
	DriverPhone string
	ModuleTitle string
	ModuleCode  string
}

// Invitation is a coaching_invitations row. TokenHash is the only token form
// ever persisted; the raw token exists only in the delivered link.
type Invitation struct {
	ID                string
	TenantID          string
	AssignmentID      string
	DriverID          string
	TokenHash         string
	Channel           string
	ExpiresAt         time.Time
	DeliveryStatus    string
	ProviderMessageID string
	SentAt            *time.Time
	ConsumedAt        *time.Time
	LastError         string
	CreatedAt         time.Time
}

// Snapshot is the frozen module content stored on an assignment. Later edits
// to the module or its localization never rewrite an assignment.
type Snapshot struct {
	ModuleID                string        `json:"module_id"`
	Code                    string        `json:"code"`
	Title                   string        `json:"title"`
	Description             string        `json:"description"`
	Category                string        `json:"category"`
	Locale                  string        `json:"locale"`
	DurationSeconds         int           `json:"duration_seconds"`
	QuizPassPercent         int           `json:"quiz_pass_percent"`
	AcknowledgementRequired bool          `json:"acknowledgement_required"`
	Steps                   []ContentStep `json:"steps"`
}

// Progress is the driver-facing progress projection. The schema has no
// separate viewed/started timestamps: both collapse into IN_PROGRESS and are
// reported as flags, with completed/acknowledged timestamps when recorded.
type Progress struct {
	AssignmentID   string     `json:"assignment_id"`
	DriverID       string     `json:"driver_id"`
	ModuleID       string     `json:"module_id"`
	ModuleTitle    string     `json:"module_title"`
	Status         string     `json:"status"`
	Viewed         bool       `json:"viewed"`
	Started        bool       `json:"started"`
	Completed      bool       `json:"completed"`
	Acknowledged   bool       `json:"acknowledged"`
	QuizScore      *int       `json:"quiz_score,omitempty"`
	DueAt          *time.Time `json:"due_at,omitempty"`
	LastActivityAt time.Time  `json:"last_activity_at"`
	CompletedAt    *time.Time `json:"completed_at,omitempty"`
	AcknowledgedAt *time.Time `json:"acknowledged_at,omitempty"`
}

// ProgressOf derives the progress view from an assignment row.
func ProgressOf(a AssignmentView) Progress {
	p := Progress{
		AssignmentID: a.ID, DriverID: a.DriverID, ModuleID: a.ModuleID,
		ModuleTitle: a.ModuleTitle, Status: a.Status, QuizScore: a.QuizScore,
		DueAt: a.DueAt, LastActivityAt: a.UpdatedAt,
		CompletedAt: a.CompletedAt, AcknowledgedAt: a.AcknowledgedAt,
	}
	p.Viewed = a.Status == StatusInProgress || a.Status == StatusCompleted || a.Status == StatusAcknowledged
	p.Started = p.Viewed
	p.Completed = a.CompletedAt != nil || a.Status == StatusCompleted || a.Status == StatusAcknowledged
	p.Acknowledged = a.AcknowledgedAt != nil || a.Status == StatusAcknowledged
	return p
}

// HashToken hashes a high-entropy bearer token for storage. SHA-256 is enough
// here (unlike a password): the token is 256 random bits, so there is nothing
// to brute force, and the plain hash keeps redemption independent of process
// secrets across replicas.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// RenderSnapshot freezes the module (localized when available) into the
// assignment document. It validates the content document so a broken module
// fails assignment instead of rendering a half-empty page to the driver.
func RenderSnapshot(m *Module, loc *Localization, locale string) (*Snapshot, error) {
	if m == nil {
		return nil, ErrNotFound
	}
	title, description, content := m.Title, m.Description, m.ContentJSON
	if loc != nil {
		if strings.TrimSpace(loc.Title) != "" {
			title = loc.Title
		}
		if strings.TrimSpace(loc.Description) != "" {
			description = loc.Description
		}
		if hasContent(loc.ContentJSON) {
			content = loc.ContentJSON
		}
	}
	if !hasContent(content) {
		return nil, fmt.Errorf("%w: module has no content", ErrInvalidInput)
	}
	var steps []ContentStep
	if err := json.Unmarshal([]byte(content), &steps); err != nil {
		return nil, fmt.Errorf("%w: content_json: %v", ErrInvalidInput, err)
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("%w: module has no steps", ErrInvalidInput)
	}
	for i, s := range steps {
		if !s.Valid() {
			return nil, fmt.Errorf("%w: step %d is invalid", ErrInvalidInput, i)
		}
	}
	return &Snapshot{
		ModuleID: m.ID, Code: m.Code, Title: title, Description: description,
		Category: m.Category, Locale: locale, DurationSeconds: m.DurationSeconds,
		QuizPassPercent: m.QuizPassPercent, AcknowledgementRequired: m.AcknowledgementRequired,
		Steps: steps,
	}, nil
}

// Valid reports whether a step can be rendered safely.
func (s ContentStep) Valid() bool {
	switch s.Type {
	case StepVideo, StepPolicy, StepAck:
		return true
	case StepQuiz:
		return len(s.Options) >= 2 && s.CorrectIndex >= 0 && s.CorrectIndex < len(s.Options) &&
			strings.TrimSpace(s.Question) != ""
	default:
		return false
	}
}

// MarshalSnapshot serializes a snapshot and its content hash.
func MarshalSnapshot(s *Snapshot) (string, string, error) {
	if s == nil {
		return "", "", ErrInvalidInput
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(raw)
	return string(raw), hex.EncodeToString(sum[:]), nil
}

// ParseSnapshot decodes a stored assignment snapshot.
func ParseSnapshot(content string) (*Snapshot, error) {
	var s Snapshot
	if err := json.Unmarshal([]byte(content), &s); err != nil {
		return nil, fmt.Errorf("%w: stored snapshot: %v", ErrInvalidInput, err)
	}
	return &s, nil
}

// QuizSteps indexes the quiz steps of a snapshot in presentation order.
type QuizStep struct {
	StepIndex int
	Step      ContentStep
}

// QuizSteps returns the scored steps.
func (s *Snapshot) QuizSteps() []QuizStep {
	var out []QuizStep
	for i, step := range s.Steps {
		if step.Type == StepQuiz {
			out = append(out, QuizStep{StepIndex: i, Step: step})
		}
	}
	return out
}

// ScoreQuiz scores answers keyed by step index. Missing answers count wrong.
// A snapshot without quiz steps scores 100.
func (s *Snapshot) ScoreQuiz(answers map[int]int) int {
	quizzes := s.QuizSteps()
	if len(quizzes) == 0 {
		return 100
	}
	correct := 0
	for _, q := range quizzes {
		if ans, ok := answers[q.StepIndex]; ok && ans == q.Step.CorrectIndex {
			correct++
		}
	}
	return int(math.Round(float64(correct) / float64(len(quizzes)) * 100))
}

// Passed reports whether a score clears the module threshold.
func (s *Snapshot) Passed(score int) bool {
	return score >= s.QuizPassPercent
}

func hasContent(s string) bool {
	trimmed := strings.TrimSpace(s)
	return trimmed != "" && trimmed != "[]" && trimmed != "null"
}
