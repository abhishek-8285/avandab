package voiceescalation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Repository is the tenant-scoped SQL layer for the ladder and its log.
type Repository struct {
	db *sql.DB
}

func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// DBTime renders the UTC literal SQLite DATETIME and Postgres TIMESTAMPTZ
// both accept.
func DBTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

func nullable(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

const levelColumns = `id, tenant_id, alert_type, severity, level, after_seconds, action,
	template_id, target_role, enabled, created_at, updated_at`

func scanLevel(row interface{ Scan(...any) error }) (Level, error) {
	var l Level
	var templateID sql.NullString
	var enabled int
	err := row.Scan(&l.ID, &l.TenantID, &l.AlertType, &l.Severity, &l.Level,
		&l.AfterSeconds, &l.Action, &templateID, &l.TargetRole, &enabled, &l.CreatedAt, &l.UpdatedAt)
	if err != nil {
		return Level{}, err
	}
	l.TemplateID = templateID.String
	l.Enabled = enabled == 1
	return l, nil
}

// UpsertLevel writes one rung, keyed by (tenant, alert type, severity, level).
func (r *Repository) UpsertLevel(ctx context.Context, l *Level) (Level, error) {
	enabled := 0
	if l.Enabled {
		enabled = 1
	}
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx, `INSERT INTO voice_escalation_levels
		(id, tenant_id, alert_type, severity, level, after_seconds, action, template_id,
		 target_role, enabled, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)
		ON CONFLICT (tenant_id, alert_type, severity, level) DO UPDATE SET
			after_seconds = excluded.after_seconds, action = excluded.action,
			template_id = excluded.template_id, target_role = excluded.target_role,
			enabled = excluded.enabled, updated_at = excluded.updated_at`,
		l.ID, l.TenantID, l.AlertType, l.Severity, l.Level, l.AfterSeconds, l.Action,
		nullable(l.TemplateID), l.TargetRole, enabled, now)
	if err != nil {
		return Level{}, fmt.Errorf("upsert escalation level: %w", err)
	}
	return r.GetLevelByKey(ctx, l.TenantID, l.AlertType, l.Severity, l.Level)
}

// GetLevelByKey returns one rung or ErrNotFound.
func (r *Repository) GetLevelByKey(ctx context.Context, tenantID, alertType, severity string, level int) (Level, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+levelColumns+` FROM voice_escalation_levels
		WHERE tenant_id = $1 AND alert_type = $2 AND severity = $3 AND level = $4`,
		tenantID, alertType, severity, level)
	l, err := scanLevel(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Level{}, ErrNotFound
	}
	if err != nil {
		return Level{}, fmt.Errorf("load escalation level: %w", err)
	}
	return l, nil
}

// ListLevels returns the ladder ordered by level. Empty alertType/severity
// means every rung of the tenant.
func (r *Repository) ListLevels(ctx context.Context, tenantID, alertType, severity string, enabledOnly bool) ([]Level, error) {
	query := `SELECT ` + levelColumns + ` FROM voice_escalation_levels WHERE tenant_id = $1`
	args := []any{tenantID}
	if alertType != "" {
		args = append(args, alertType)
		query += fmt.Sprintf(` AND alert_type = $%d`, len(args))
	}
	if severity != "" {
		args = append(args, severity)
		query += fmt.Sprintf(` AND severity = $%d`, len(args))
	}
	if enabledOnly {
		query += ` AND enabled = 1`
	}
	query += ` ORDER BY alert_type, severity, level`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list escalation levels: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Level{}
	for rows.Next() {
		l, err := scanLevel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// GetAlert returns the tenant's canonical alert or ErrNotFound.
func (r *Repository) GetAlert(ctx context.Context, tenantID, alertID string) (*Alert, error) {
	var a Alert
	var entityType, entityID, metadata sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT id, tenant_id, alert_type, severity,
			COALESCE(entity_type,''), COALESCE(entity_id,''), title, COALESCE(metadata,'{}'), first_seen_at
		FROM alerts WHERE id = $1 AND tenant_id = $2`, alertID, tenantID).
		Scan(&a.ID, &a.TenantID, &a.AlertType, &a.Severity, &entityType, &entityID,
			&a.Title, &metadata, &a.FirstSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load alert: %w", err)
	}
	a.EntityType = entityType.String
	a.EntityID = entityID.String
	a.Metadata = metadata.String
	return &a, nil
}

const logColumns = `id, tenant_id, alert_id, level_id, level, driver_id, vehicle_id,
	language, action, status, voice_queue_id, details, triggered_at, created_at`

func scanLog(row interface{ Scan(...any) error }) (Log, error) {
	var l Log
	var alertID, levelID, driverID, vehicleID, queueID sql.NullString
	var triggered, created sql.NullTime
	err := row.Scan(&l.ID, &l.TenantID, &alertID, &levelID, &l.Level, &driverID,
		&vehicleID, &l.Language, &l.Action, &l.Status, &queueID, &l.Details,
		&triggered, &created)
	if err != nil {
		return Log{}, err
	}
	l.AlertID = alertID.String
	l.LevelID = levelID.String
	l.DriverID = driverID.String
	l.VehicleID = vehicleID.String
	l.VoiceQueueID = queueID.String
	if triggered.Valid {
		l.TriggeredAt = triggered.Time.UTC()
	}
	if created.Valid {
		l.CreatedAt = created.Time.UTC()
	}
	return l, nil
}

// FindAttempt returns the latest log row for one alert level, or nil.
func (r *Repository) FindAttempt(ctx context.Context, tenantID, alertID, levelID string) (*Log, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+logColumns+` FROM voice_escalation_log
		WHERE tenant_id = $1 AND alert_id = $2 AND level_id = $3
		ORDER BY triggered_at DESC, created_at DESC LIMIT 1`, tenantID, alertID, levelID)
	l, err := scanLog(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load escalation attempt: %w", err)
	}
	return &l, nil
}

// InsertLog appends one attempt only when no live attempt already owns the
// same alert+level; false means the one-live-attempt invariant won the race.
func (r *Repository) InsertLog(ctx context.Context, l *Log) (bool, error) {
	details := l.Details
	if details == "" {
		details = "{}"
	}
	res, err := r.db.ExecContext(ctx, `INSERT INTO voice_escalation_log
		(id, tenant_id, alert_id, level_id, level, driver_id, vehicle_id, language,
		 action, status, voice_queue_id, details, triggered_at, created_at)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$13
		WHERE NOT EXISTS (
			SELECT 1 FROM voice_escalation_log
			WHERE tenant_id = $2 AND alert_id = $3 AND level_id = $4
			  AND status IN ('PENDING','SENT','PLAYED'))`,
		l.ID, l.TenantID, nullable(l.AlertID), nullable(l.LevelID), l.Level,
		nullable(l.DriverID), nullable(l.VehicleID), l.Language, l.Action, l.Status,
		nullable(l.VoiceQueueID), details, DBTime(l.TriggeredAt))
	if err != nil {
		if isUniqueViolation(err) {
			// uq_voice_escalation_log_live: a concurrent evaluator opened the
			// live attempt first; false sends the caller to that attempt.
			return false, nil
		}
		return false, fmt.Errorf("insert escalation log: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// GetLog returns one attempt scoped to its tenant.
func (r *Repository) GetLog(ctx context.Context, tenantID, logID string) (Log, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+logColumns+` FROM voice_escalation_log
		WHERE id = $1 AND tenant_id = $2`, logID, tenantID)
	l, err := scanLog(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Log{}, ErrNotFound
	}
	if err != nil {
		return Log{}, fmt.Errorf("load escalation log: %w", err)
	}
	return l, nil
}

// ListLogs returns attempts, optionally filtered to one alert.
func (r *Repository) ListLogs(ctx context.Context, tenantID, alertID string, limit int) ([]Log, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `SELECT ` + logColumns + ` FROM voice_escalation_log WHERE tenant_id = $1`
	args := []any{tenantID}
	if alertID != "" {
		args = append(args, alertID)
		query += fmt.Sprintf(` AND alert_id = $%d`, len(args))
	}
	query += fmt.Sprintf(` ORDER BY triggered_at DESC, created_at DESC LIMIT $%d`, len(args)+1)
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list escalation log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Log{}
	for rows.Next() {
		l, err := scanLog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// UpdateLogStatus moves one attempt forward from a known status.
func (r *Repository) UpdateLogStatus(ctx context.Context, tenantID, logID, from, to string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE voice_escalation_log SET status = $1
		WHERE id = $2 AND tenant_id = $3 AND status = $4`, to, logID, tenantID, from)
	if err != nil {
		return false, fmt.Errorf("update escalation status: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Template resolves the frozen template for a step: by id when the rung pins
// one, else by alert type code with language preference.
func (r *Repository) Template(ctx context.Context, tenantID, templateID, alertType, language string) (*Template, error) {
	var tpl Template
	var row *sql.Row
	if strings.TrimSpace(templateID) != "" {
		row = r.db.QueryRowContext(ctx, `SELECT id, alert_code, language, title, body_template, priority
			FROM voice_alert_templates WHERE id = $1 AND tenant_id = $2 AND enabled = 1`,
			templateID, tenantID)
	} else {
		code := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(alertType), "-", "_"))
		row = r.db.QueryRowContext(ctx, `SELECT id, alert_code, language, title, body_template, priority
			FROM voice_alert_templates
			WHERE tenant_id = $1 AND alert_code = $2 AND enabled = 1
			ORDER BY CASE WHEN language = $3 THEN 0 ELSE 1 END, language
			LIMIT 1`, tenantID, code, language)
	}
	err := row.Scan(&tpl.ID, &tpl.AlertCode, &tpl.Language, &tpl.Title, &tpl.BodyTemplate, &tpl.Priority)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load voice template: %w", err)
	}
	return &tpl, nil
}

// DriverLanguage returns the driver's preferred language ("" when unset).
func (r *Repository) DriverLanguage(ctx context.Context, tenantID, driverID string) string {
	var lang string
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(preferred_language,'') FROM drivers
		WHERE id = $1 AND tenant_id = $2`, driverID, tenantID).Scan(&lang)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(lang)
}

// TenantDefaultLanguage reads voice.default_language from company_config.
func (r *Repository) TenantDefaultLanguage(ctx context.Context, tenantID string) string {
	var lang string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM company_config
		WHERE tenant_id = $1 AND key = 'voice.default_language'`, tenantID).Scan(&lang)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(lang)
}

// CallJobInput asks for an alert IVR call.
type CallJobInput struct {
	TenantID   string
	AlertID    string
	DriverID   string
	TargetRole string
}

// CreateAlertCallJob queues a purpose=alert_ivr call for the step's recipient
// and returns the job id. Driver steps dial the driver profile; other roles
// dial the first active user holding that role.
func (r *Repository) CreateAlertCallJob(ctx context.Context, in CallJobInput) (string, error) {
	role := strings.ToLower(strings.TrimSpace(in.TargetRole))
	var phone, name, recipientID, recipientType, source string
	if role == "" || role == RoleDriver {
		if strings.TrimSpace(in.DriverID) != "" {
			var emergency string
			err := r.db.QueryRowContext(ctx, `SELECT COALESCE(phone,''), TRIM(COALESCE(first_name,'')||' '||COALESCE(last_name,'')), COALESCE(emergency_contact_phone,'')
				FROM drivers WHERE id = $1 AND tenant_id = $2`, in.DriverID, in.TenantID).
				Scan(&phone, &name, &emergency)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", fmt.Errorf("load call recipient: %w", err)
			}
			if strings.TrimSpace(phone) == "" {
				phone = emergency
			}
			recipientID, recipientType, source = in.DriverID, "driver", "driver_profile"
		}
	}
	if strings.TrimSpace(phone) == "" {
		err := r.db.QueryRowContext(ctx, `SELECT COALESCE(u.phone,''), u.name, u.id
			FROM users u JOIN roles ro ON ro.id = u.role_id
			WHERE u.tenant_id = $1 AND u.status = 'active'
			  AND lower(ro.name) = lower($2) AND COALESCE(u.phone,'') != ''
			ORDER BY u.created_at LIMIT 1`, in.TenantID, role).
			Scan(&phone, &name, &recipientID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("load role recipient: %w", err)
		}
		recipientType, source = "dispatcher", "alert_target"
	}
	if strings.TrimSpace(phone) == "" {
		return "", ErrNoPhone
	}
	id := "cj_" + uuid.NewString()
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx, `INSERT INTO call_jobs
		(id, tenant_id, purpose, alert_id, recipient_type, recipient_id, recipient_name,
		 recipient_role, recipient_phone, phone_resolution_source, provider, status, created_at, updated_at)
		VALUES ($1,$2,'alert_ivr',$3,$4,$5,$6,$7,$8,$9,'','queued',$10,$10)`,
		id, in.TenantID, in.AlertID, recipientType, nullable(recipientID), name, role,
		phone, source, now)
	if err != nil {
		return "", fmt.Errorf("create alert call job: %w", err)
	}
	return id, nil
}

// InCabStatus returns the playback status of a linked queue row.
func (r *Repository) InCabStatus(ctx context.Context, tenantID, queueID string) (string, error) {
	var status string
	err := r.db.QueryRowContext(ctx, `SELECT status FROM in_cab_voice_queue
		WHERE id = $1 AND tenant_id = $2`, queueID, tenantID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load in-cab status: %w", err)
	}
	return status, nil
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
