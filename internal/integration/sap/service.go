package sap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/shared"
)

// Sync status values stored in integration_sync_states.status.
type Status string

const (
	StatusIdle    Status = "idle"
	StatusRunning Status = "running"
	StatusError   Status = "error"
	StatusPaused  Status = "paused"
)

const (
	DirectionIn  = "in"
	DirectionOut = "out"
)

// Known entities are the SAP objects the sync UI offers by default.
const (
	EntityInvoice = "invoice"
	EntityJournal = "journal"
	EntityContact = "contact"
	EntityPayment = "payment"
)

// KnownEntities is the default per-entity list shown by the sync page.
var KnownEntities = []string{EntityInvoice, EntityJournal, EntityContact, EntityPayment}

// KnownDirections is the default direction list shown by the sync page.
var KnownDirections = []string{DirectionOut, DirectionIn}

var (
	// ErrPaused means the operator paused this entity/direction.
	ErrPaused = errors.New("sap sync: paused")
	// ErrRunning means another sync for the same entity/direction is active.
	ErrRunning = errors.New("sap sync: already running")
	// ErrNotFound is returned for unknown or cross-tenant message ids. The
	// caller must render the same 404 for both so ids cannot be probed.
	ErrNotFound = errors.New("sap sync: message not found")
)

// State is one tenant/adapter/entity/direction sync cursor and health row.
type State struct {
	ID           string     `json:"id"`
	TenantID     string     `json:"tenant_id"`
	Adapter      string     `json:"adapter"`
	Entity       string     `json:"entity"`
	Direction    string     `json:"direction"`
	Cursor       string     `json:"cursor,omitempty"`
	Status       Status     `json:"status"`
	LastSyncedAt *time.Time `json:"last_synced_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
	ErrorCount   int        `json:"error_count"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// LastSyncedDisplay is the template-safe rendering of LastSyncedAt.
func (s State) LastSyncedDisplay() string {
	if s.LastSyncedAt == nil {
		return "—"
	}
	return s.LastSyncedAt.Format("2006-01-02 15:04")
}

// Message is one row of accounting_sync_log owned by a tenant.
type Message struct {
	ID             string     `json:"id"`
	TenantID       string     `json:"tenant_id"`
	IdempotencyKey string     `json:"idempotency_key"`
	Direction      string     `json:"direction"`
	EntityType     string     `json:"entity_type"`
	EntityID       string     `json:"entity_id"`
	Adapter        string     `json:"adapter"`
	PayloadJSON    string     `json:"payload_json"`
	ExternalID     string     `json:"external_id,omitempty"`
	Status         string     `json:"status"`
	Attempts       int        `json:"attempts"`
	LastError      string     `json:"last_error,omitempty"`
	ErrorCode      string     `json:"error_code,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	NextAttemptAt  *time.Time `json:"next_attempt_at,omitempty"`
	LastAttemptAt  *time.Time `json:"last_attempt_at,omitempty"`
}

// CreatedDisplay is the template-safe rendering of CreatedAt.
func (m Message) CreatedDisplay() string { return m.CreatedAt.Format("2006-01-02 15:04") }

// NextAttemptDisplay is the template-safe rendering of NextAttemptAt.
func (m Message) NextAttemptDisplay() string {
	if m.NextAttemptAt == nil {
		return "—"
	}
	return m.NextAttemptAt.Format("2006-01-02 15:04")
}

// LastAttemptDisplay is the template-safe rendering of LastAttemptAt.
func (m Message) LastAttemptDisplay() string {
	if m.LastAttemptAt == nil {
		return "—"
	}
	return m.LastAttemptAt.Format("2006-01-02 15:04")
}

// PushRunResult summarises one push trigger.
type PushRunResult struct {
	Sent           int      `json:"sent"`
	Skipped        int      `json:"skipped"`
	Failed         int      `json:"failed"`
	Deferred       int      `json:"deferred"`
	LastExternalID string   `json:"last_external_id,omitempty"`
	Errors         []string `json:"errors,omitempty"`
}

// PullRunResult summarises one pull trigger.
type PullRunResult struct {
	Processed  int    `json:"processed"`
	Duplicates int    `json:"duplicates"`
	Cursor     string `json:"cursor,omitempty"`
}

// MessageFilter narrows ListMessages. Tenant scoping is never optional.
type MessageFilter struct {
	Direction  string
	EntityType string
	Status     string
	Limit      int
}

// Service owns the sync state machine, message log and mapping writes.
type Service struct {
	db      *sql.DB
	adapter Adapter
	now     func() time.Time
}

// NewService builds the SAP sync service.
func NewService(db *sql.DB, adapter Adapter) *Service {
	return &Service{db: db, adapter: adapter, now: time.Now}
}

// AdapterConfigured reports whether the provider has usable settings.
func (s *Service) AdapterConfigured() bool {
	if s.adapter == nil {
		return false
	}
	if c, ok := s.adapter.(ConfiguredReporter); ok {
		return c.Configured()
	}
	return true
}

// sentLease bounds how long an in-flight push claim is trusted. A crash after
// the claim would otherwise leave the row 'sent' forever (push skips it).
const sentLease = 15 * time.Minute

// Backoff is the exponential retry delay for a failed message: 1m, 2m, 4m …
// capped at one hour.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := time.Minute
	for i := 1; i < attempt; i++ {
		if d >= time.Hour {
			break
		}
		d *= 2
	}
	if d > time.Hour {
		d = time.Hour
	}
	return d
}

// ErrorCode classifies an adapter error for accounting_sync_log.error_code.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrNotConfigured) {
		return "sap_not_configured"
	}
	msg := err.Error()
	if i := strings.IndexByte(msg, ':'); i > 0 {
		return msg[:i]
	}
	return "sap_error"
}

func normalizeEntity(entity string) (string, error) {
	e := strings.ToLower(strings.TrimSpace(entity))
	if e == "" {
		return "", errors.New("sap sync: entity is required")
	}
	if len(e) > 64 {
		return "", errors.New("sap sync: entity too long")
	}
	return e, nil
}

func validateDirection(direction string) error {
	if direction != DirectionIn && direction != DirectionOut {
		return fmt.Errorf("sap sync: unknown direction %q", direction)
	}
	return nil
}

func defaultState(entity, direction string) State {
	return State{Adapter: AdapterName, Entity: entity, Direction: direction, Status: StatusIdle}
}

// StateFor returns the tenant's state row, defaulting to idle when absent.
func (s *Service) StateFor(ctx context.Context, entity, direction string) (State, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return State{}, err
	}
	entity, err = normalizeEntity(entity)
	if err != nil {
		return State{}, err
	}
	if err := validateDirection(direction); err != nil {
		return State{}, err
	}
	st := defaultState(entity, direction)
	st.TenantID = string(tid)
	var cursor, lastErr sql.NullString
	var lastSynced, created, updated sql.NullTime
	var status string
	err = s.db.QueryRowContext(ctx, `
		SELECT id, tenant_id, adapter, entity, direction, cursor, status, last_synced_at,
		       last_error, error_count, created_at, updated_at
		FROM integration_sync_states
		WHERE tenant_id = $1 AND adapter = $2 AND entity = $3 AND direction = $4
	`, string(tid), AdapterName, entity, direction).Scan(
		&st.ID, &st.TenantID, &st.Adapter, &st.Entity, &st.Direction, &cursor, &status,
		&lastSynced, &lastErr, &st.ErrorCount, &created, &updated,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("sap sync: load state: %w", err)
	}
	st.Cursor = cursor.String
	st.Status = Status(status)
	st.LastError = lastErr.String
	st.LastSyncedAt = nullTimePtr(lastSynced)
	st.CreatedAt = created.Time
	st.UpdatedAt = updated.Time
	return st, nil
}

// ListStates returns every known entity/direction combination for the
// tenant, filling absent rows with idle defaults.
func (s *Service) ListStates(ctx context.Context) ([]State, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, tenant_id, adapter, entity, direction, cursor, status, last_synced_at,
		       last_error, error_count, created_at, updated_at
		FROM integration_sync_states
		WHERE tenant_id = $1 AND adapter = $2
		ORDER BY entity, direction
	`, string(tid), AdapterName)
	if err != nil {
		return nil, fmt.Errorf("sap sync: list states: %w", err)
	}
	defer rows.Close()

	seen := map[string]State{}
	for rows.Next() {
		var st State
		var cursor, lastErr sql.NullString
		var lastSynced, created, updated sql.NullTime
		var status string
		if err := rows.Scan(&st.ID, &st.TenantID, &st.Adapter, &st.Entity, &st.Direction,
			&cursor, &status, &lastSynced, &lastErr, &st.ErrorCount, &created, &updated); err != nil {
			return nil, fmt.Errorf("sap sync: scan state: %w", err)
		}
		st.Cursor = cursor.String
		st.Status = Status(status)
		st.LastError = lastErr.String
		st.LastSyncedAt = nullTimePtr(lastSynced)
		st.CreatedAt = created.Time
		st.UpdatedAt = updated.Time
		seen[st.Entity+"\x00"+st.Direction] = st
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]State, 0, len(KnownEntities)*len(KnownDirections))
	for _, entity := range KnownEntities {
		for _, direction := range KnownDirections {
			if st, ok := seen[entity+"\x00"+direction]; ok {
				out = append(out, st)
				delete(seen, entity+"\x00"+direction)
				continue
			}
			st := defaultState(entity, direction)
			st.TenantID = string(tid)
			out = append(out, st)
		}
	}
	for _, st := range seen {
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Entity == out[j].Entity {
			return out[i].Direction < out[j].Direction
		}
		return out[i].Entity < out[j].Entity
	})
	return out, nil
}

func (s *Service) setState(ctx context.Context, tenantID, entity, direction string, status Status, errorCount int, lastErr string, cursor *string, lastSynced *time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO integration_sync_states
			(id, tenant_id, adapter, entity, direction, cursor, status, last_synced_at, last_error, error_count, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT (tenant_id, adapter, entity, direction) DO UPDATE SET
			cursor = COALESCE(excluded.cursor, integration_sync_states.cursor),
			status = excluded.status,
			last_synced_at = COALESCE(excluded.last_synced_at, integration_sync_states.last_synced_at),
			last_error = excluded.last_error,
			error_count = excluded.error_count,
			updated_at = CURRENT_TIMESTAMP
	`, "sst-"+uuid.NewString(), tenantID, AdapterName, entity, direction, cursor, string(status), lastSynced, lastErr, errorCount)
	if err != nil {
		return fmt.Errorf("sap sync: save state: %w", err)
	}
	return nil
}

// Pause stops future triggers for one entity/direction.
func (s *Service) Pause(ctx context.Context, entity, direction string) (State, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return State{}, err
	}
	entity, err = normalizeEntity(entity)
	if err != nil {
		return State{}, err
	}
	if err := validateDirection(direction); err != nil {
		return State{}, err
	}
	st, err := s.StateFor(ctx, entity, direction)
	if err != nil {
		return State{}, err
	}
	if st.Status == StatusRunning {
		return st, ErrRunning
	}
	if err := s.setState(ctx, string(tid), entity, direction, StatusPaused, st.ErrorCount, st.LastError, nil, nil); err != nil {
		return State{}, err
	}
	return s.StateFor(ctx, entity, direction)
}

// Resume clears a pause (or a prior error) and returns the entity to idle.
func (s *Service) Resume(ctx context.Context, entity, direction string) (State, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return State{}, err
	}
	entity, err = normalizeEntity(entity)
	if err != nil {
		return State{}, err
	}
	if err := validateDirection(direction); err != nil {
		return State{}, err
	}
	st, err := s.StateFor(ctx, entity, direction)
	if err != nil {
		return State{}, err
	}
	if st.Status == StatusRunning {
		return st, ErrRunning
	}
	if err := s.setState(ctx, string(tid), entity, direction, StatusIdle, 0, "", nil, nil); err != nil {
		return State{}, err
	}
	return s.StateFor(ctx, entity, direction)
}

// TriggerPush drains the tenant's due outbound messages for one entity.
func (s *Service) TriggerPush(ctx context.Context, entity string) (PushRunResult, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return PushRunResult{}, err
	}
	entity, err = normalizeEntity(entity)
	if err != nil {
		return PushRunResult{}, err
	}
	st, err := s.StateFor(ctx, entity, DirectionOut)
	if err != nil {
		return PushRunResult{}, err
	}
	switch st.Status {
	case StatusPaused:
		return PushRunResult{}, ErrPaused
	case StatusRunning:
		return PushRunResult{}, ErrRunning
	}
	if err := s.setState(ctx, string(tid), entity, DirectionOut, StatusRunning, st.ErrorCount, st.LastError, nil, nil); err != nil {
		return PushRunResult{}, err
	}

	res, runErr := s.pushPending(ctx, string(tid), entity)
	switch {
	case runErr != nil:
		_ = s.setState(ctx, string(tid), entity, DirectionOut, StatusError, st.ErrorCount+1, runErr.Error(), nil, nil)
	case res.Deferred > 0:
		// Rows are waiting on next_attempt_at: keep the error state until due.
		_ = s.setState(ctx, string(tid), entity, DirectionOut, StatusError, st.ErrorCount, st.LastError, nil, nil)
	default:
		now := s.now()
		_ = s.setState(ctx, string(tid), entity, DirectionOut, StatusIdle, 0, "", nil, &now)
	}
	return res, runErr
}

// TriggerPull fetches one incremental page and records inbound messages
// idempotently by SAP message id.
func (s *Service) TriggerPull(ctx context.Context, entity string) (PullRunResult, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return PullRunResult{}, err
	}
	entity, err = normalizeEntity(entity)
	if err != nil {
		return PullRunResult{}, err
	}
	st, err := s.StateFor(ctx, entity, DirectionIn)
	if err != nil {
		return PullRunResult{}, err
	}
	switch st.Status {
	case StatusPaused:
		return PullRunResult{}, ErrPaused
	case StatusRunning:
		return PullRunResult{}, ErrRunning
	}
	if err := s.setState(ctx, string(tid), entity, DirectionIn, StatusRunning, st.ErrorCount, st.LastError, nil, nil); err != nil {
		return PullRunResult{}, err
	}

	if s.adapter == nil {
		_ = s.setState(ctx, string(tid), entity, DirectionIn, StatusError, st.ErrorCount+1, ErrNotConfigured.Error(), nil, nil)
		return PullRunResult{}, ErrNotConfigured
	}
	page, err := s.adapter.Pull(ctx, entity, st.Cursor)
	if err != nil {
		_ = s.setState(ctx, string(tid), entity, DirectionIn, StatusError, st.ErrorCount+1, err.Error(), nil, nil)
		return PullRunResult{}, err
	}

	res := PullRunResult{Cursor: page.NextCursor}
	for _, in := range page.Messages {
		inserted, err := s.processInbound(ctx, string(tid), in)
		if err != nil {
			_ = s.setState(ctx, string(tid), entity, DirectionIn, StatusError, st.ErrorCount+1, err.Error(), nil, nil)
			return res, err
		}
		if inserted {
			res.Processed++
		} else {
			res.Duplicates++
		}
	}
	now := s.now()
	var cursor *string
	if page.NextCursor != "" {
		cursor = &page.NextCursor
	}
	_ = s.setState(ctx, string(tid), entity, DirectionIn, StatusIdle, 0, "", cursor, &now)
	return res, nil
}

// Enqueue records one outbound message. The same idempotency key returns the
// existing row (inserted=false) instead of creating a second send.
func (s *Service) Enqueue(ctx context.Context, in OutboundMessage) (Message, bool, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return Message{}, false, err
	}
	if strings.TrimSpace(in.IdempotencyKey) == "" {
		return Message{}, false, errors.New("sap sync: idempotency key is required")
	}
	if strings.TrimSpace(in.EntityType) == "" || strings.TrimSpace(in.EntityID) == "" {
		return Message{}, false, errors.New("sap sync: entity type and id are required")
	}
	if len(in.Payload) == 0 {
		in.Payload = json.RawMessage(`{}`)
	}
	if !json.Valid(in.Payload) {
		return Message{}, false, errors.New("sap sync: payload is not valid JSON")
	}

	id := "sap-" + uuid.NewString()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO accounting_sync_log
			(id, tenant_id, idempotency_key, direction, entity_type, entity_id, adapter, payload_json, status, attempts, created_at, updated_at)
		VALUES ($1, $2, $3, 'out', $4, $5, $6, $7, 'pending', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT (idempotency_key) DO NOTHING
	`, id, string(tid), in.IdempotencyKey, in.EntityType, in.EntityID, AdapterName, string(in.Payload))
	if err != nil {
		return Message{}, false, fmt.Errorf("sap sync: enqueue: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		existing, err := s.messageByIdempotencyKey(ctx, in.IdempotencyKey)
		if err != nil {
			return Message{}, false, err
		}
		if existing.TenantID != string(tid) {
			return Message{}, false, fmt.Errorf("sap sync: idempotency key %q is owned by another tenant", in.IdempotencyKey)
		}
		return existing, false, nil
	}
	msg, err := s.GetMessage(ctx, id)
	return msg, true, err
}

// GetMessage loads one message for the calling tenant only. Unknown and
// cross-tenant ids both return ErrNotFound.
func (s *Service) GetMessage(ctx context.Context, id string) (Message, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return Message{}, err
	}
	return scanMessage(s.db.QueryRowContext(ctx, `
		SELECT `+messageColumns+`
		FROM accounting_sync_log WHERE id = $1 AND tenant_id = $2
	`, id, string(tid)))
}

func (s *Service) messageByIdempotencyKey(ctx context.Context, key string) (Message, error) {
	return scanMessage(s.db.QueryRowContext(ctx, `
		SELECT `+messageColumns+`
		FROM accounting_sync_log WHERE idempotency_key = $1
	`, key))
}

// ListMessages returns the tenant's message log, newest first.
func (s *Service) ListMessages(ctx context.Context, filter MessageFilter) ([]Message, error) {
	tid, err := shared.TenantRequired(ctx)
	if err != nil {
		return nil, err
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT ` + messageColumns + ` FROM accounting_sync_log WHERE tenant_id = $1`
	args := []any{string(tid)}
	add := func(clause string, v any) {
		args = append(args, v)
		query += fmt.Sprintf(" AND %s = $%d", clause, len(args))
	}
	if filter.Direction != "" {
		add("direction", filter.Direction)
	}
	if filter.EntityType != "" {
		add("entity_type", filter.EntityType)
	}
	if filter.Status != "" {
		add("status", filter.Status)
	}
	args = append(args, limit)
	query += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d", len(args))

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sap sync: list messages: %w", err)
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func (s *Service) pushPending(ctx context.Context, tenantID, entity string) (PushRunResult, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM accounting_sync_log
		WHERE tenant_id = $1 AND adapter = $2 AND direction = 'out' AND entity_type = $3
		  AND status IN ('pending', 'failed', 'sent')
		ORDER BY created_at ASC LIMIT 200
	`, tenantID, AdapterName, entity)
	if err != nil {
		return PushRunResult{}, fmt.Errorf("sap sync: list pending: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return PushRunResult{}, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return PushRunResult{}, err
	}

	var res PushRunResult
	var firstErr error
	for _, id := range ids {
		outcome, externalID, err := s.pushOne(ctx, tenantID, id)
		switch outcome {
		case "sent":
			res.Sent++
			res.LastExternalID = externalID
		case "skipped":
			res.Skipped++
		case "deferred":
			res.Deferred++
		case "failed":
			res.Failed++
		}
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return res, firstErr
}

func (s *Service) pushOne(ctx context.Context, tenantID, id string) (string, string, error) {
	msg, err := s.GetMessage(ctx, id)
	if err != nil {
		return "failed", "", err
	}
	if msg.Status == "acked" {
		return "skipped", msg.ExternalID, nil
	}
	if msg.Status == "sent" {
		// A live claim is an in-flight attempt: never send twice from here.
		last := msg.UpdatedAt
		if msg.LastAttemptAt != nil {
			last = *msg.LastAttemptAt
		}
		if s.now().Sub(last) < sentLease {
			return "skipped", "", nil
		}
		// Stale claim from a crashed attempt: fall through and reclaim it.
	}
	if msg.NextAttemptAt != nil && msg.NextAttemptAt.After(s.now()) {
		return "deferred", "", nil
	}

	// The attempts token makes the stale-'sent' reclaim a compare-and-set:
	// two pushers cannot both reclaim the same crash.
	claim, err := s.db.ExecContext(ctx, `
		UPDATE accounting_sync_log
		SET status = 'sent', attempts = attempts + 1, last_attempt_at = $3, updated_at = CURRENT_TIMESTAMP
		WHERE id = $1 AND tenant_id = $2
		  AND (status IN ('pending', 'failed') OR (status = 'sent' AND attempts = $4))
	`, id, tenantID, s.now(), msg.Attempts)
	if err != nil {
		return "failed", "", fmt.Errorf("sap sync: claim message: %w", err)
	}
	if n, _ := claim.RowsAffected(); n == 0 {
		return "skipped", "", nil
	}

	var pushed PushResult
	if s.adapter == nil {
		err = ErrNotConfigured
	} else {
		pushed, err = s.adapter.Push(ctx, OutboundMessage{
			EntityType:     msg.EntityType,
			EntityID:       msg.EntityID,
			IdempotencyKey: msg.IdempotencyKey,
			Payload:        json.RawMessage(msg.PayloadJSON),
		})
	}
	if err == nil && pushed.ExternalID == "" {
		err = errors.New("sap_bad_response: adapter returned empty external id")
	}
	if err != nil {
		s.failMessage(ctx, tenantID, msg, err)
		return "failed", "", err
	}

	if _, err := s.db.ExecContext(ctx, `
		UPDATE accounting_sync_log
		SET status = 'acked', external_id = $1, last_error = NULL, error_code = NULL,
		    next_attempt_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = $2 AND tenant_id = $3
	`, pushed.ExternalID, id, tenantID); err != nil {
		return "sent", pushed.ExternalID, fmt.Errorf("sap sync: ack message: %w", err)
	}
	if err := upsertMapping(ctx, s.db, tenantID, msg.EntityType, msg.EntityID, AdapterName, pushed.ExternalID, s.now()); err != nil {
		return "sent", pushed.ExternalID, err
	}
	return "sent", pushed.ExternalID, nil
}

func (s *Service) failMessage(ctx context.Context, tenantID string, msg Message, cause error) {
	attempt := msg.Attempts + 1
	next := s.now().Add(Backoff(attempt))
	_, _ = s.db.ExecContext(ctx, `
		UPDATE accounting_sync_log
		SET status = 'failed', last_error = $1, error_code = $2, next_attempt_at = $3, updated_at = CURRENT_TIMESTAMP
		WHERE id = $4 AND tenant_id = $5
	`, cause.Error(), ErrorCode(cause), next, msg.ID, tenantID)
}

func (s *Service) processInbound(ctx context.Context, tenantID string, in InboundMessage) (bool, error) {
	if strings.TrimSpace(in.MessageID) == "" {
		return false, errors.New("sap_bad_response: inbound message has no message_id")
	}
	if len(in.Payload) > 0 && !json.Valid(in.Payload) {
		return false, errors.New("sap_bad_response: inbound payload is not valid JSON")
	}
	payload := string(in.Payload)
	if payload == "" {
		payload = "{}"
	}
	entityType := strings.TrimSpace(in.EntityType)
	if entityType == "" {
		entityType = "inbound"
	}
	entityID := strings.TrimSpace(in.EntityID)
	if entityID == "" {
		entityID = strings.TrimSpace(in.ExternalID)
	}
	externalID := strings.TrimSpace(in.ExternalID)
	if externalID == "" {
		externalID = in.MessageID
	}
	externalType := strings.TrimSpace(in.ExternalType)
	if externalType == "" {
		externalType = "SAP_" + strings.ToUpper(entityType)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("sap sync: inbound tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	id := "sap-in-" + uuid.NewString()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO accounting_sync_log
			(id, tenant_id, idempotency_key, direction, entity_type, entity_id, adapter, payload_json, status, attempts, created_at, updated_at)
		VALUES ($1, $2, $3, 'in', $4, $5, $6, $7, 'pending', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)
		ON CONFLICT (idempotency_key) DO NOTHING
	`, id, tenantID, "sap-in:"+tenantID+":"+in.MessageID, entityType, entityID, AdapterName, payload)
	if err != nil {
		return false, fmt.Errorf("sap sync: record inbound: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil // already processed: idempotent replay
	}
	if entityID != "" {
		if err := upsertMapping(ctx, tx, tenantID, entityType, entityID, AdapterName, externalID, s.now()); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE accounting_sync_log
		SET status = 'acked', external_id = $1, updated_at = CURRENT_TIMESTAMP
		WHERE id = $2 AND tenant_id = $3
	`, externalID, id, tenantID); err != nil {
		return false, fmt.Errorf("sap sync: ack inbound: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("sap sync: commit inbound: %w", err)
	}
	return true, nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func upsertMapping(ctx context.Context, ex execer, tenantID, entityType, entityID, adapter, externalID string, now time.Time) error {
	if strings.TrimSpace(entityID) == "" {
		return errors.New("sap sync: mapping entity id is required")
	}
	if strings.TrimSpace(externalID) == "" {
		return errors.New("sap sync: mapping external id is required")
	}
	res, err := ex.ExecContext(ctx, `
		INSERT INTO accounting_mapping
			(id, entity_type, entity_id, adapter, external_id, created_at, tenant_id, external_type, synced_at, status)
		VALUES ($1, $2, $3, $4, $5, CURRENT_TIMESTAMP, $6, $7, $8, 'synced')
		ON CONFLICT (entity_type, entity_id, adapter) DO UPDATE SET
			external_id = excluded.external_id,
			tenant_id = excluded.tenant_id,
			external_type = excluded.external_type,
			synced_at = excluded.synced_at,
			status = excluded.status
		WHERE accounting_mapping.tenant_id = excluded.tenant_id OR accounting_mapping.tenant_id = ''
	`, "map-"+uuid.NewString(), entityType, entityID, adapter, externalID, tenantID,
		"SAP_"+strings.ToUpper(entityType), now)
	if err != nil {
		return fmt.Errorf("sap sync: upsert mapping: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sap sync: mapping %s/%s is owned by another tenant", entityType, entityID)
	}
	return nil
}

const messageColumns = `id, tenant_id, idempotency_key, direction, entity_type, entity_id, adapter,
	payload_json, external_id, status, attempts, last_error, error_code, created_at, updated_at,
	next_attempt_at, last_attempt_at`

func scanMessage(scanner interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var externalID, lastError, errorCode sql.NullString
	var createdAt, updatedAt, nextAttempt, lastAttempt sql.NullTime
	err := scanner.Scan(
		&m.ID, &m.TenantID, &m.IdempotencyKey, &m.Direction, &m.EntityType, &m.EntityID, &m.Adapter,
		&m.PayloadJSON, &externalID, &m.Status, &m.Attempts, &lastError, &errorCode,
		&createdAt, &updatedAt, &nextAttempt, &lastAttempt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, fmt.Errorf("sap sync: scan message: %w", err)
	}
	m.ExternalID = externalID.String
	m.LastError = lastError.String
	m.ErrorCode = errorCode.String
	m.CreatedAt = createdAt.Time
	m.UpdatedAt = updatedAt.Time
	m.NextAttemptAt = nullTimePtr(nextAttempt)
	m.LastAttemptAt = nullTimePtr(lastAttempt)
	return m, nil
}

func nullTimePtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}
