package coaching

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func newID() string { return uuid.NewString() }

// Library persistence for coaching_modules, localizations, risk-event
// mappings and assets (00197/00199). Every statement carries tenant_id in its
// predicate; child rows are additionally keyed by module_id.

const moduleSelect = `
	SELECT id, tenant_id, code, title, description, category, source,
	       default_locale, duration_seconds, content_json, quiz_pass_percent,
	       acknowledgement_required, status
	FROM coaching_modules`

func (r *SQLRepository) GetModuleByCode(ctx context.Context, tenantID, code string) (*Module, error) {
	m, err := scanModule(r.db.QueryRowContext(ctx,
		moduleSelect+` WHERE tenant_id = $1 AND code = $2`, tenantID, code))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (r *SQLRepository) ListLibraryModules(ctx context.Context, tenantID string, f ModuleFilter) ([]Module, error) {
	q := moduleSelect + ` WHERE tenant_id = $1`
	args := []any{tenantID}
	if f.Status != "" {
		q += fmt.Sprintf(` AND status = $%d`, len(args)+1)
		args = append(args, f.Status)
	}
	if f.Category != "" {
		q += fmt.Sprintf(` AND category = $%d`, len(args)+1)
		args = append(args, f.Category)
	}
	if f.Source != "" {
		q += fmt.Sprintf(` AND source = $%d`, len(args)+1)
		args = append(args, f.Source)
	}
	if search := strings.TrimSpace(f.Search); search != "" {
		q += fmt.Sprintf(` AND (title LIKE $%d OR code LIKE $%d OR description LIKE $%d)`,
			len(args)+1, len(args)+1, len(args)+1)
		args = append(args, "%"+search+"%")
	}
	q += ` ORDER BY title, code`
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	q += fmt.Sprintf(` LIMIT $%d OFFSET $%d`, len(args)+1, len(args)+2)
	args = append(args, limit, max(f.Offset, 0))

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Module
	for rows.Next() {
		m, err := scanModule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func (r *SQLRepository) InsertModule(ctx context.Context, m *Module, createdBy string, now time.Time) error {
	ts := dbTimestamp(now)
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO coaching_modules
			(id, tenant_id, code, title, description, category, source, default_locale,
			 duration_seconds, content_json, quiz_pass_percent, acknowledgement_required,
			 status, created_by, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$15)`,
		m.ID, m.TenantID, m.Code, m.Title, m.Description, m.Category, m.Source,
		m.DefaultLocale, m.DurationSeconds, m.ContentJSON, m.QuizPassPercent,
		boolInt(m.AcknowledgementRequired), m.Status, createdBy, ts)
	return err
}

func (r *SQLRepository) UpdateModule(ctx context.Context, m *Module, now time.Time) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_modules
		SET code = $3, title = $4, description = $5, category = $6, default_locale = $7,
		    duration_seconds = $8, content_json = $9, quiz_pass_percent = $10,
		    acknowledgement_required = $11, updated_at = $12
		WHERE tenant_id = $1 AND id = $2`,
		m.TenantID, m.ID, m.Code, m.Title, m.Description, m.Category, m.DefaultLocale,
		m.DurationSeconds, m.ContentJSON, m.QuizPassPercent,
		boolInt(m.AcknowledgementRequired), dbTimestamp(now))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *SQLRepository) SetModuleStatus(ctx context.Context, tenantID, moduleID, status string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE coaching_modules SET status = $3, updated_at = $4
		WHERE tenant_id = $1 AND id = $2`, tenantID, moduleID, status, dbTimestamp(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---- localizations ----

func (r *SQLRepository) ListLocalizations(ctx context.Context, tenantID, moduleID string) ([]Localization, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT module_id, locale, title, description, content_json
		FROM coaching_module_localizations
		WHERE tenant_id = $1 AND module_id = $2 ORDER BY locale`, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Localization
	for rows.Next() {
		var l Localization
		if err := rows.Scan(&l.ModuleID, &l.Locale, &l.Title, &l.Description, &l.ContentJSON); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (r *SQLRepository) UpsertLocalization(ctx context.Context, tenantID, moduleID string, in LocalizationInput, now time.Time) error {
	// The UNIQUE (module_id, locale) constraint makes this one variant per
	// module+locale; ON CONFLICT updates in place on both SQLite and PG.
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO coaching_module_localizations
			(id, tenant_id, module_id, locale, title, description, content_json, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)
		ON CONFLICT (module_id, locale) DO UPDATE
		SET title = excluded.title, description = excluded.description,
		    content_json = excluded.content_json, updated_at = excluded.updated_at`,
		newID(), tenantID, moduleID, in.Locale, in.Title, in.Description, in.ContentJSON, dbTimestamp(now))
	return err
}

func (r *SQLRepository) DeleteLocalization(ctx context.Context, tenantID, moduleID, locale string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM coaching_module_localizations
		WHERE tenant_id = $1 AND module_id = $2 AND locale = $3`, tenantID, moduleID, locale)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---- risk-event mappings ----

func (r *SQLRepository) ListRiskEvents(ctx context.Context, tenantID, moduleID string) ([]ModuleRiskEvent, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, module_id, event_source, event_type
		FROM coaching_module_risk_events
		WHERE tenant_id = $1 AND module_id = $2 ORDER BY event_source, event_type`, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ModuleRiskEvent
	for rows.Next() {
		var e ModuleRiskEvent
		if err := rows.Scan(&e.ID, &e.TenantID, &e.ModuleID, &e.EventSource, &e.EventType); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// InsertRiskEvent is idempotent: the NOT EXISTS predicate plus the UNIQUE
// (module_id, event_source, event_type) constraint dedupe without a race.
func (r *SQLRepository) InsertRiskEvent(ctx context.Context, tenantID, moduleID, source, eventType string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO coaching_module_risk_events (id, tenant_id, module_id, event_source, event_type)
		SELECT $1, $2, $3, $4, $5
		WHERE NOT EXISTS (
			SELECT 1 FROM coaching_module_risk_events
			WHERE module_id = $3 AND event_source = $4 AND event_type = $5)`,
		newID(), tenantID, moduleID, source, eventType)
	if err != nil {
		if isDuplicateErr(err) {
			return false, nil // lost a concurrent race: already mapped
		}
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLRepository) DeleteRiskEvent(ctx context.Context, tenantID, moduleID, source, eventType string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM coaching_module_risk_events
		WHERE tenant_id = $1 AND module_id = $2 AND event_source = $3 AND event_type = $4`,
		tenantID, moduleID, source, eventType)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ---- assets ----

func (r *SQLRepository) ListAssets(ctx context.Context, tenantID, moduleID string) ([]ModuleAsset, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, tenant_id, module_id, asset_type, storage_key, mime_type,
		       size_bytes, duration_seconds, checksum, locale, created_at
		FROM coaching_module_assets
		WHERE tenant_id = $1 AND module_id = $2 ORDER BY asset_type, locale, storage_key`, tenantID, moduleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ModuleAsset
	for rows.Next() {
		var a ModuleAsset
		if err := rows.Scan(&a.ID, &a.TenantID, &a.ModuleID, &a.AssetType, &a.StorageKey,
			&a.MimeType, &a.SizeBytes, &a.DurationSeconds, &a.Checksum, &a.Locale, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// InsertAsset enforces the UNIQUE (module_id, storage_key) rule atomically and
// reports false when the key is already registered.
func (r *SQLRepository) InsertAsset(ctx context.Context, a *ModuleAsset) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO coaching_module_assets
			(id, tenant_id, module_id, asset_type, storage_key, mime_type,
			 size_bytes, duration_seconds, checksum, locale)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10
		WHERE NOT EXISTS (
			SELECT 1 FROM coaching_module_assets WHERE module_id = $3 AND storage_key = $5)`,
		a.ID, a.TenantID, a.ModuleID, a.AssetType, a.StorageKey, a.MimeType,
		a.SizeBytes, a.DurationSeconds, a.Checksum, a.Locale)
	if err != nil {
		if isDuplicateErr(err) {
			return false, nil // UNIQUE (module_id, storage_key)
		}
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *SQLRepository) DeleteAsset(ctx context.Context, tenantID, moduleID, assetID string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM coaching_module_assets
		WHERE tenant_id = $1 AND module_id = $2 AND id = $3`, tenantID, moduleID, assetID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// RegisterUploadedFile records a stored coaching asset blob in the shared
// files table so the tenant-scoped /uploads ACL can serve it back.
func (r *SQLRepository) RegisterUploadedFile(ctx context.Context, tenantID, moduleID, name, originalName, relPath, mime string, size int64) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO files (id, filename, original_name, path, size, mime_type, uploadable_type, uploadable_id, tenant_id)
		VALUES ($1,$2,$3,$4,$5,$6,'general',$7,$8)`,
		uuid.NewString(), name, originalName, relPath, size, mime, moduleID, tenantID)
	return err
}
