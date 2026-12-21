package incabvoice

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository is the tenant-scoped SQL layer for in-cab voice alerts.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// DBTime formats a timestamp for comparison with SQLite DATETIME defaults;
// Postgres accepts the same literal for TIMESTAMPTZ.
func DBTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func nullStr(ns sql.NullString) string {
	if ns.Valid {
		return ns.String
	}
	return ""
}

const templateColumns = `id, tenant_id, alert_code, language, title, body_template, tts_voice,
	priority, enabled, created_at, updated_at`

func scanTemplate(row interface{ Scan(...any) error }) (Template, error) {
	var tpl Template
	var enabled int
	var created, updated sql.NullString
	err := row.Scan(&tpl.ID, &tpl.TenantID, &tpl.AlertCode, &tpl.Language, &tpl.Title, &tpl.BodyTemplate,
		&tpl.TTSVoice, &tpl.Priority, &enabled, &created, &updated)
	if err != nil {
		return Template{}, err
	}
	tpl.Enabled = enabled == 1
	tpl.CreatedAt = nullStr(created)
	tpl.UpdatedAt = nullStr(updated)
	return tpl, nil
}

func (r *Repository) UpsertTemplate(ctx context.Context, tpl Template) (Template, error) {
	enabled := 0
	if tpl.Enabled {
		enabled = 1
	}
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx, `INSERT INTO voice_alert_templates
		(id, tenant_id, alert_code, language, title, body_template, tts_voice, priority, enabled, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$10)
		ON CONFLICT (tenant_id, alert_code, language) DO UPDATE SET
			title = excluded.title, body_template = excluded.body_template, tts_voice = excluded.tts_voice,
			priority = excluded.priority, enabled = excluded.enabled, updated_at = excluded.updated_at`,
		tpl.ID, tpl.TenantID, tpl.AlertCode, tpl.Language, tpl.Title, tpl.BodyTemplate,
		tpl.TTSVoice, tpl.Priority, enabled, now)
	if err != nil {
		return Template{}, fmt.Errorf("upsert voice template: %w", err)
	}
	return r.GetTemplate(ctx, tpl.TenantID, tpl.AlertCode, tpl.Language)
}

func (r *Repository) GetTemplate(ctx context.Context, tenantID, code, language string) (Template, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+templateColumns+` FROM voice_alert_templates
		WHERE tenant_id = $1 AND alert_code = $2 AND language = $3 AND enabled = 1`, tenantID, code, language)
	tpl, err := scanTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Template{}, ErrNotFound
	}
	if err != nil {
		return Template{}, fmt.Errorf("load voice template: %w", err)
	}
	return tpl, nil
}

func (r *Repository) GetTemplateByID(ctx context.Context, tenantID, id string) (Template, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+templateColumns+` FROM voice_alert_templates
		WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	tpl, err := scanTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Template{}, ErrNotFound
	}
	if err != nil {
		return Template{}, fmt.Errorf("load voice template: %w", err)
	}
	return tpl, nil
}

func (r *Repository) ListTemplates(ctx context.Context, tenantID string, limit int) ([]Template, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+templateColumns+` FROM voice_alert_templates
		WHERE tenant_id = $1 ORDER BY alert_code, language LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("list voice templates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Template{}
	for rows.Next() {
		tpl, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tpl)
	}
	return out, rows.Err()
}

// DriverPreferredLanguage returns "" when the driver is missing or has no
// preference, so callers fall through to the tenant default.
func (r *Repository) DriverPreferredLanguage(ctx context.Context, tenantID, driverID string) (string, error) {
	var lang string
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(preferred_language,'') FROM drivers
		WHERE id = $1 AND tenant_id = $2`, driverID, tenantID).Scan(&lang)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load driver language: %w", err)
	}
	return strings.TrimSpace(lang), nil
}

const queueColumns = `id, tenant_id, vehicle_id, driver_id, alert_id, alert_code, template_id,
	language, rendered_text, priority, status, dedupe_key, scheduled_at, played_at, acked_at,
	expires_at, created_at, updated_at`

func scanQueue(row interface{ Scan(...any) error }) (QueueItem, error) {
	var q QueueItem
	var driver, alert, tpl, played, acked, expires, created, updated sql.NullString
	err := row.Scan(&q.ID, &q.TenantID, &q.VehicleID, &driver, &alert, &q.AlertCode, &tpl,
		&q.Language, &q.RenderedText, &q.Priority, &q.Status, &q.DedupeKey, &q.ScheduledAt,
		&played, &acked, &expires, &created, &updated)
	if err != nil {
		return QueueItem{}, err
	}
	q.DriverID = nullStr(driver)
	q.AlertID = nullStr(alert)
	q.TemplateID = nullStr(tpl)
	q.PlayedAt = nullStr(played)
	q.AckedAt = nullStr(acked)
	q.ExpiresAt = nullStr(expires)
	q.CreatedAt = nullStr(created)
	q.UpdatedAt = nullStr(updated)
	return q, nil
}

func nullable(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

// InsertQueue enforces the partial unique dedupe index (pending/playing). It
// returns the existing active row when the insert was deduped.
func (r *Repository) InsertQueue(ctx context.Context, q QueueItem) (QueueItem, bool, error) {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `INSERT INTO in_cab_voice_queue
		(id, tenant_id, vehicle_id, driver_id, alert_id, alert_code, template_id, language,
		 rendered_text, priority, status, dedupe_key, scheduled_at, expires_at, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$15)
		ON CONFLICT DO NOTHING`,
		q.ID, q.TenantID, q.VehicleID, nullable(q.DriverID), nullable(q.AlertID), q.AlertCode,
		nullable(q.TemplateID), q.Language, q.RenderedText, q.Priority, StatusPending, q.DedupeKey,
		q.ScheduledAt, nullable(q.ExpiresAt), now)
	if err != nil {
		return QueueItem{}, false, fmt.Errorf("insert voice queue: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 && q.DedupeKey != "" {
		existing, err := r.activeByDedupe(ctx, q.TenantID, q.DedupeKey)
		if err != nil {
			return QueueItem{}, false, err
		}
		return existing, false, nil
	}
	item, err := r.GetQueueItem(ctx, q.TenantID, q.ID)
	return item, true, err
}

func (r *Repository) activeByDedupe(ctx context.Context, tenantID, key string) (QueueItem, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+queueColumns+` FROM in_cab_voice_queue
		WHERE tenant_id = $1 AND dedupe_key = $2 AND status IN ('PENDING','PLAYING')
		ORDER BY created_at DESC LIMIT 1`, tenantID, key)
	q, err := scanQueue(row)
	if errors.Is(err, sql.ErrNoRows) {
		return QueueItem{}, ErrNotFound
	}
	if err != nil {
		return QueueItem{}, fmt.Errorf("load deduped voice queue: %w", err)
	}
	return q, nil
}

func (r *Repository) GetQueueItem(ctx context.Context, tenantID, id string) (QueueItem, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+queueColumns+` FROM in_cab_voice_queue WHERE id = $1 AND tenant_id = $2`, id, tenantID)
	q, err := scanQueue(row)
	if errors.Is(err, sql.ErrNoRows) {
		return QueueItem{}, ErrNotFound
	}
	if err != nil {
		return QueueItem{}, fmt.Errorf("load voice queue: %w", err)
	}
	return q, nil
}

func (r *Repository) ListQueue(ctx context.Context, tenantID, vehicleID, status string, limit int) ([]QueueItem, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT ` + queueColumns + ` FROM in_cab_voice_queue WHERE tenant_id = $1`
	args := []any{tenantID}
	if vehicleID != "" {
		query += ` AND vehicle_id = $2`
		args = append(args, vehicleID)
	}
	if status != "" {
		query += fmt.Sprintf(` AND status = $%d`, len(args)+1)
		args = append(args, status)
	}
	query += fmt.Sprintf(` ORDER BY scheduled_at DESC, created_at DESC LIMIT $%d`, len(args)+1)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list voice queue: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []QueueItem{}
	for rows.Next() {
		q, err := scanQueue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

func (r *Repository) expireStale(ctx context.Context, tx *sql.Tx, tenantID, vehicleID, now string) error {
	_, err := tx.ExecContext(ctx, `UPDATE in_cab_voice_queue SET status = 'EXPIRED', updated_at = $1
		WHERE tenant_id = $2 AND vehicle_id = $3 AND status IN ('PENDING','PLAYING')
		  AND expires_at IS NOT NULL AND expires_at != '' AND expires_at <= $1`, now, tenantID, vehicleID)
	if err != nil {
		return fmt.Errorf("expire voice queue: %w", err)
	}
	return nil
}

// FetchNext atomically expires stale rows, claims the highest-priority
// pending row for a vehicle and marks it PLAYING.
func (r *Repository) FetchNext(ctx context.Context, tenantID, vehicleID string, now time.Time) (QueueItem, error) {
	nowStr := DBTime(now)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return QueueItem{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := r.expireStale(ctx, tx, tenantID, vehicleID, nowStr); err != nil {
		return QueueItem{}, err
	}
	row := tx.QueryRowContext(ctx, `SELECT `+queueColumns+` FROM in_cab_voice_queue
		WHERE tenant_id = $1 AND vehicle_id = $2 AND status = 'PENDING'
		  AND scheduled_at <= $3
		ORDER BY CASE priority WHEN 'CRITICAL' THEN 4 WHEN 'HIGH' THEN 3 WHEN 'NORMAL' THEN 2 ELSE 1 END DESC,
		         scheduled_at ASC, created_at ASC
		LIMIT 1`, tenantID, vehicleID, nowStr)
	q, err := scanQueue(row)
	if errors.Is(err, sql.ErrNoRows) {
		// Expiry is durable even when nothing is deliverable.
		if cerr := tx.Commit(); cerr != nil {
			return QueueItem{}, cerr
		}
		return QueueItem{}, ErrNotFound
	}
	if err != nil {
		return QueueItem{}, fmt.Errorf("select next voice alert: %w", err)
	}
	res, err := tx.ExecContext(ctx, `UPDATE in_cab_voice_queue SET status = 'PLAYING', updated_at = $1
		WHERE id = $2 AND tenant_id = $3 AND status = 'PENDING'`, nowStr, q.ID, tenantID)
	if err != nil {
		return QueueItem{}, fmt.Errorf("claim voice alert: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return QueueItem{}, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return QueueItem{}, err
	}
	return r.GetQueueItem(ctx, tenantID, q.ID)
}

// UpdatePlayback appends one playback/ack transition with its timestamps.
func (r *Repository) UpdatePlayback(ctx context.Context, tenantID, id, from, to string, now time.Time) (QueueItem, error) {
	nowStr := DBTime(now)
	res, err := r.db.ExecContext(ctx, `UPDATE in_cab_voice_queue
		SET status = $1,
		    played_at = CASE WHEN $1 IN ('PLAYED','ACKED') AND played_at IS NULL THEN $2 ELSE played_at END,
		    acked_at = CASE WHEN $1 = 'ACKED' THEN $2 ELSE acked_at END,
		    updated_at = $2
		WHERE id = $3 AND tenant_id = $4 AND status = $5`, to, nowStr, id, tenantID, from)
	if err != nil {
		return QueueItem{}, fmt.Errorf("update voice playback: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return QueueItem{}, ErrIllegalAck
	}
	return r.GetQueueItem(ctx, tenantID, id)
}
