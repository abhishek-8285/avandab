package ptt

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository is the tenant-scoped SQL layer for PTT messages.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// DBTime formats a timestamp for SQLite DATETIME comparisons; Postgres
// accepts the same literal for TIMESTAMPTZ.
func DBTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

// ParseDBTime accepts the SQLite default format and RFC3339, returning the
// zero time when the value is empty or unparseable.
func ParseDBTime(v string) time.Time {
	v = strings.TrimSpace(v)
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func nullStr(ns sql.NullString) string {
	if ns.Valid {
		return ns.String
	}
	return ""
}

func nullable(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

const messageColumns = `id, tenant_id, vehicle_id, device_id, driver_id, trip_id, direction,
	audio_url, audio_bytes, duration_seconds, transcript, language, priority, status,
	idempotency_key, sent_at, delivered_at, played_at, created_at, updated_at,
	attempts, eligible_after, expires_at`

func scanMessage(row interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var device, driver, trip, sent, delivered, played, created, updated, eligible, expires sql.NullString
	err := row.Scan(&m.ID, &m.TenantID, &m.VehicleID, &device, &driver, &trip, &m.Direction,
		&m.AudioURL, &m.AudioBytes, &m.DurationSeconds, &m.Transcript, &m.Language, &m.Priority,
		&m.Status, &m.IdempotencyKey, &sent, &delivered, &played, &created, &updated,
		&m.Attempts, &eligible, &expires)
	if err != nil {
		return Message{}, err
	}
	m.DeviceID = nullStr(device)
	m.DriverID = nullStr(driver)
	m.TripID = nullStr(trip)
	m.SentAt = nullStr(sent)
	m.DeliveredAt = nullStr(delivered)
	m.PlayedAt = nullStr(played)
	m.CreatedAt = nullStr(created)
	m.UpdatedAt = nullStr(updated)
	m.EligibleAfter = nullStr(eligible)
	m.ExpiresAt = nullStr(expires)
	return m, nil
}

// Insert stores a message. With a non-empty idempotency key a retried upload
// returns the existing row instead of duplicating it.
func (r *Repository) Insert(ctx context.Context, m Message) (Message, bool, error) {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `INSERT INTO ptt_messages
		(id, tenant_id, vehicle_id, device_id, driver_id, trip_id, direction, audio_url,
		 audio_bytes, duration_seconds, transcript, language, priority, status,
		 idempotency_key, sent_at, created_at, updated_at, attempts, eligible_after, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$17,0,$18,$19)
		ON CONFLICT DO NOTHING`,
		m.ID, m.TenantID, m.VehicleID, nullable(m.DeviceID), nullable(m.DriverID), nullable(m.TripID),
		m.Direction, m.AudioURL, m.AudioBytes, m.DurationSeconds, m.Transcript, m.Language,
		m.Priority, StatusQueued, m.IdempotencyKey, nullable(m.SentAt), now,
		m.EligibleAfter, nullable(m.ExpiresAt))
	if err != nil {
		return Message{}, false, fmt.Errorf("insert ptt message: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 && m.IdempotencyKey != "" {
		existing, err := r.GetByIdempotencyKey(ctx, m.TenantID, m.IdempotencyKey)
		if err != nil {
			return Message{}, false, err
		}
		return existing, false, nil
	}
	saved, err := r.Get(ctx, m.TenantID, m.ID)
	return saved, true, err
}

func (r *Repository) Get(ctx context.Context, tenantID, id string) (Message, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM ptt_messages WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, fmt.Errorf("load ptt message: %w", err)
	}
	return m, nil
}

func (r *Repository) GetByIdempotencyKey(ctx context.Context, tenantID, key string) (Message, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM ptt_messages
		WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, key)
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, fmt.Errorf("load ptt message by key: %w", err)
	}
	return m, nil
}

// ListFilter narrows the message log.
type ListFilter struct {
	VehicleID string
	Direction string
	Status    string
	Limit     int
}

func (r *Repository) List(ctx context.Context, tenantID string, f ListFilter) ([]Message, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	query := `SELECT ` + messageColumns + ` FROM ptt_messages WHERE tenant_id = $1`
	args := []any{tenantID}
	if f.VehicleID != "" {
		query += fmt.Sprintf(` AND vehicle_id = $%d`, len(args)+1)
		args = append(args, f.VehicleID)
	}
	if f.Direction != "" {
		query += fmt.Sprintf(` AND direction = $%d`, len(args)+1)
		args = append(args, f.Direction)
	}
	if f.Status != "" {
		query += fmt.Sprintf(` AND status = $%d`, len(args)+1)
		args = append(args, f.Status)
	}
	query += fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d`, len(args)+1)
	args = append(args, f.Limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list ptt messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// NextQueued returns the highest-priority outbound message whose eligible
// window has opened, or ErrNotFound.
func (r *Repository) NextQueued(ctx context.Context, tenantID, vehicleID, now string) (Message, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+messageColumns+` FROM ptt_messages
		WHERE tenant_id = $1 AND vehicle_id = $2 AND direction = 'DISPATCH_TO_DRIVER'
		  AND status = 'QUEUED' AND eligible_after <= $3
		ORDER BY CASE priority WHEN 'URGENT' THEN 4 WHEN 'HIGH' THEN 3 WHEN 'NORMAL' THEN 2 ELSE 1 END DESC,
		         created_at ASC
		LIMIT 1`, tenantID, vehicleID, now)
	m, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, fmt.Errorf("select next ptt message: %w", err)
	}
	return m, nil
}

// Claim moves a QUEUED message to SENT atomically and counts the attempt.
func (r *Repository) Claim(ctx context.Context, tenantID, id, now string) (Message, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE ptt_messages
		SET status = 'SENT', attempts = attempts + 1,
		    sent_at = CASE WHEN sent_at IS NULL OR sent_at = '' THEN $1 ELSE sent_at END,
		    updated_at = $1
		WHERE id = $2 AND tenant_id = $3 AND status = 'QUEUED'`, now, id, tenantID)
	if err != nil {
		return Message{}, fmt.Errorf("claim ptt message: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Message{}, ErrIllegalStatus
	}
	return r.Get(ctx, tenantID, id)
}

// Requeue returns a FAILED message to the queue. The attempt cap is enforced
// by the caller from the persisted attempts counter.
func (r *Repository) Requeue(ctx context.Context, tenantID, id, from, now string) (Message, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE ptt_messages
		SET status = 'QUEUED', eligible_after = $1, updated_at = $1
		WHERE id = $2 AND tenant_id = $3 AND status = $4`, now, id, tenantID, from)
	if err != nil {
		return Message{}, fmt.Errorf("requeue ptt message: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Message{}, ErrIllegalStatus
	}
	return r.Get(ctx, tenantID, id)
}

// UpdateStatus applies one validated delivery-log transition and stamps the
// matching timestamp columns.
func (r *Repository) UpdateStatus(ctx context.Context, tenantID, id, from, to, now string) (Message, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE ptt_messages
		SET status = $1,
		    sent_at = CASE WHEN $1 IN ('SENT','DELIVERED','PLAYED') AND (sent_at IS NULL OR sent_at = '') THEN $2
		                   ELSE sent_at END,
		    delivered_at = CASE WHEN $1 IN ('DELIVERED','PLAYED') AND delivered_at IS NULL THEN $2 ELSE delivered_at END,
		    played_at = CASE WHEN $1 = 'PLAYED' THEN $2 ELSE played_at END,
		    updated_at = $2
		WHERE id = $3 AND tenant_id = $4 AND status = $5`, to, now, id, tenantID, from)
	if err != nil {
		return Message{}, fmt.Errorf("update ptt status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Message{}, ErrIllegalStatus
	}
	return r.Get(ctx, tenantID, id)
}
