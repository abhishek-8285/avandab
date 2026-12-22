package masterimport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Repository persists templates, jobs and staged rows. Every statement is
// tenant-scoped; it never writes a master table (masters go through
// MasterWriter), only reads them for natural-key dedupe.
type Repository struct {
	db *sql.DB
}

// NewRepository builds the import store over an opened database.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

func nowUTC() time.Time { return time.Now().UTC() }

func marshalMap(m map[string]string) string {
	if m == nil {
		m = map[string]string{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func unmarshalMap(s string) map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// ── Templates ──────────────────────────────────────────────────────────────

const templateCols = `id, tenant_id, name, entity_type, file_format, column_map, options_json, version, is_active, created_by, created_at, updated_at`

func scanTemplate(sc interface{ Scan(...any) error }) (*Template, error) {
	var t Template
	var colMap, opts string
	var active int
	if err := sc.Scan(&t.ID, &t.TenantID, &t.Name, &t.EntityType, &t.FileFormat, &colMap, &opts, &t.Version, &active, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, err
	}
	t.ColumnMap = unmarshalMap(colMap)
	_ = json.Unmarshal([]byte(opts), &t.Options)
	t.Options = t.Options.Normalized()
	t.IsActive = active == 1
	return &t, nil
}

// CreateTemplate inserts a template, allocating the next version for its
// (tenant, name) and retrying once if another writer took it.
func (r *Repository) CreateTemplate(ctx context.Context, t *Template) error {
	if t.CreatedAt.IsZero() {
		t.CreatedAt = nowUTC()
	}
	t.UpdatedAt = t.CreatedAt
	colMap := marshalMap(t.ColumnMap)
	opts, _ := json.Marshal(t.Options.Normalized())
	for attempt := 0; attempt < 3; attempt++ {
		var next int
		if err := r.db.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(version), 0) + 1 FROM import_templates WHERE tenant_id = ? AND name = ?`,
			t.TenantID, t.Name).Scan(&next); err != nil {
			return err
		}
		t.Version = next
		_, err := r.db.ExecContext(ctx,
			`INSERT INTO import_templates (id, tenant_id, name, entity_type, file_format, column_map, options_json, version, is_active, created_by, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			t.ID, t.TenantID, t.Name, string(t.EntityType), t.FileFormat, colMap, string(opts), t.Version, 1, t.CreatedBy, t.CreatedAt, t.UpdatedAt)
		if err == nil {
			t.IsActive = true
			return nil
		}
		if !isUniqueViolation(err) {
			return err
		}
	}
	return errors.New("could not allocate a template version")
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unique constraint") || strings.Contains(s, "unique") || strings.Contains(s, "duplicate key")
}

// GetTemplate is tenant-scoped: another tenant's id is ErrNotFound.
func (r *Repository) GetTemplate(ctx context.Context, tenantID, id string) (*Template, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+templateCols+` FROM import_templates WHERE tenant_id = ? AND id = ?`, tenantID, id)
	t, err := scanTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// ListTemplates returns active templates, optionally filtered by entity.
func (r *Repository) ListTemplates(ctx context.Context, tenantID, entityType string) ([]*Template, error) {
	q := `SELECT ` + templateCols + ` FROM import_templates WHERE tenant_id = ? AND is_active = 1`
	args := []any{tenantID}
	if entityType != "" {
		q += ` AND entity_type = ?`
		args = append(args, entityType)
	}
	q += ` ORDER BY updated_at DESC, name ASC`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Template
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateTemplateMapping replaces the mapping and options of one template.
func (r *Repository) UpdateTemplateMapping(ctx context.Context, tenantID, id string, columnMap map[string]string, opts Options) error {
	optsJSON, _ := json.Marshal(opts.Normalized())
	res, err := r.db.ExecContext(ctx,
		`UPDATE import_templates SET column_map = ?, options_json = ?, updated_at = ? WHERE tenant_id = ? AND id = ?`,
		marshalMap(columnMap), string(optsJSON), nowUTC(), tenantID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ── Jobs ───────────────────────────────────────────────────────────────────

const jobCols = `id, tenant_id, template_id, entity_type, source_file, status, total_rows, valid_rows, error_rows, imported_rows, error_message, started_at, finished_at, created_by, created_at, updated_at`

func scanJob(sc interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var templateID, errMsg sql.NullString
	var started, finished sql.NullTime
	if err := sc.Scan(&j.ID, &j.TenantID, &templateID, &j.EntityType, &j.SourceFile, &j.Status,
		&j.TotalRows, &j.ValidRows, &j.ErrorRows, &j.ImportedRows, &errMsg,
		&started, &finished, &j.CreatedBy, &j.CreatedAt, &j.UpdatedAt); err != nil {
		return nil, err
	}
	j.TemplateID = templateID.String
	j.ErrorMessage = errMsg.String
	if started.Valid {
		j.StartedAt = &started.Time
	}
	if finished.Valid {
		j.FinishedAt = &finished.Time
	}
	return &j, nil
}

// CreateJobWithRows stages a job and its validated rows atomically.
func (r *Repository) CreateJobWithRows(ctx context.Context, j *Job, rows []*Row) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO import_jobs (id, tenant_id, template_id, entity_type, source_file, status, total_rows, valid_rows, error_rows, imported_rows, error_message, started_at, finished_at, created_by, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, j.TenantID, nullString(j.TemplateID), string(j.EntityType), j.SourceFile, j.Status,
		j.TotalRows, j.ValidRows, j.ErrorRows, j.ImportedRows, nullString(j.ErrorMessage),
		j.StartedAt, j.FinishedAt, j.CreatedBy, j.CreatedAt, j.UpdatedAt); err != nil {
		return err
	}

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO import_rows (id, tenant_id, job_id, row_number, status, raw_json, normalized_json, validation_errors, entity_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, row := range rows {
		errsJSON, _ := json.Marshal(row.Errors)
		if row.Errors == nil {
			errsJSON = []byte("[]")
		}
		var normalized any
		if row.Normalized != nil {
			normalized = marshalMap(row.Normalized)
		}
		if _, err := stmt.ExecContext(ctx, row.ID, row.TenantID, row.JobID, row.RowNumber, row.Status,
			marshalMap(row.Raw), normalized, string(errsJSON), row.EntityID, row.CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// GetJob is tenant-scoped: another tenant's id is ErrNotFound.
func (r *Repository) GetJob(ctx context.Context, tenantID, id string) (*Job, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM import_jobs WHERE tenant_id = ? AND id = ?`, tenantID, id)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return j, err
}

// ListJobs returns newest jobs first.
func (r *Repository) ListJobs(ctx context.Context, tenantID string, limit, offset int) ([]*Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+jobCols+` FROM import_jobs WHERE tenant_id = ? ORDER BY created_at DESC LIMIT ? OFFSET ?`,
		tenantID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// UpdateJob writes the mutable job state.
func (r *Repository) UpdateJob(ctx context.Context, j *Job) error {
	j.UpdatedAt = nowUTC()
	res, err := r.db.ExecContext(ctx,
		`UPDATE import_jobs SET template_id = ?, status = ?, total_rows = ?, valid_rows = ?, error_rows = ?, imported_rows = ?, error_message = ?, started_at = ?, finished_at = ?, updated_at = ?
		 WHERE tenant_id = ? AND id = ?`,
		nullString(j.TemplateID), j.Status, j.TotalRows, j.ValidRows, j.ErrorRows, j.ImportedRows,
		nullString(j.ErrorMessage), j.StartedAt, j.FinishedAt, j.UpdatedAt, j.TenantID, j.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TransitionJob is a compare-and-set so only one committer (or canceller) can
// move the job out of a given state.
func (r *Repository) TransitionJob(ctx context.Context, tenantID, id, from, to string, started, finished *time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE import_jobs SET status = ?, started_at = COALESCE(?, started_at),
		        finished_at = COALESCE(?, finished_at), updated_at = ?
		 WHERE tenant_id = ? AND id = ? AND status = ?`,
		to, started, finished, nowUTC(), tenantID, id, from)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ── Rows ───────────────────────────────────────────────────────────────────

const rowCols = `id, tenant_id, job_id, row_number, status, raw_json, normalized_json, validation_errors, entity_id, created_at`

func scanRow(sc interface{ Scan(...any) error }) (*Row, error) {
	var row Row
	var raw, errs string
	var normalized, entityID sql.NullString
	if err := sc.Scan(&row.ID, &row.TenantID, &row.JobID, &row.RowNumber, &row.Status, &raw, &normalized, &errs, &entityID, &row.CreatedAt); err != nil {
		return nil, err
	}
	row.Raw = unmarshalMap(raw)
	if normalized.Valid {
		row.Normalized = unmarshalMap(normalized.String)
	}
	row.EntityID = entityID.String
	_ = json.Unmarshal([]byte(errs), &row.Errors)
	return &row, nil
}

// ListRows returns staged rows, optionally filtered by status.
func (r *Repository) ListRows(ctx context.Context, tenantID, jobID, status string, limit int) ([]*Row, error) {
	q := `SELECT ` + rowCols + ` FROM import_rows WHERE tenant_id = ? AND job_id = ?`
	args := []any{tenantID, jobID}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY row_number ASC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*Row
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// UpdateRow persists one row after validation or commit.
func (r *Repository) UpdateRow(ctx context.Context, row *Row) error {
	errsJSON, _ := json.Marshal(row.Errors)
	if row.Errors == nil {
		errsJSON = []byte("[]")
	}
	var normalized any
	if row.Normalized != nil {
		normalized = marshalMap(row.Normalized)
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE import_rows SET status = ?, normalized_json = ?, validation_errors = ?, entity_id = ? WHERE tenant_id = ? AND id = ?`,
		row.Status, normalized, string(errsJSON), row.EntityID, row.TenantID, row.ID)
	return err
}

// UpdateRows persists a batch in one transaction.
func (r *Repository) UpdateRows(ctx context.Context, rows []*Row) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, row := range rows {
		errsJSON, _ := json.Marshal(row.Errors)
		if row.Errors == nil {
			errsJSON = []byte("[]")
		}
		var normalized any
		if row.Normalized != nil {
			normalized = marshalMap(row.Normalized)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE import_rows SET status = ?, normalized_json = ?, validation_errors = ?, entity_id = ? WHERE tenant_id = ? AND id = ?`,
			row.Status, normalized, string(errsJSON), row.EntityID, row.TenantID, row.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResetRowsForRevalidation clears every not-yet-imported row.
func (r *Repository) ResetRowsForRevalidation(ctx context.Context, tenantID, jobID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE import_rows SET status = ?, normalized_json = NULL, validation_errors = '[]', entity_id = ''
		 WHERE tenant_id = ? AND job_id = ? AND status IN (?, ?, ?)`,
		RowPending, tenantID, jobID, RowPending, RowValid, RowInvalid)
	return err
}

// ── Master dedupe lookup (read-only) ───────────────────────────────────────

type masterTable struct {
	table string
	cols  map[string]bool
}

var masterTables = map[EntityType]masterTable{
	EntityVehicle:     {table: "vehicles", cols: map[string]bool{"registration_number": true, "vehicle_number": true}},
	EntityDriver:      {table: "drivers", cols: map[string]bool{"phone": true, "license_number": true}},
	EntityCustomer:    {table: "customers", cols: map[string]bool{"phone": true, "customer_code": true}},
	EntityRoute:       {table: "routes", cols: map[string]bool{"source": true, "destination": true}},
	EntityFreightRate: {table: "freight_rate_cards", cols: map[string]bool{"contract_number": true}},
}

// DedupeFields lists the columns a template may use as an explicit dedupe key.
func DedupeFields(e EntityType) []string {
	mt, ok := masterTables[e]
	if !ok {
		return nil
	}
	out := make([]string, 0, len(mt.cols))
	for c := range mt.cols {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// FindMasterID looks up an existing master by natural key inside the tenant.
// It is a read: master writes still go through the domain services.
func (r *Repository) FindMasterID(ctx context.Context, tenantID string, entity EntityType, fields map[string]string) (string, bool, error) {
	mt, ok := masterTables[entity]
	if !ok {
		return "", false, fmt.Errorf("no master table for %s", entity)
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		if !mt.cols[k] {
			return "", false, fmt.Errorf("column %s is not a dedupe key for %s", k, entity)
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return "", false, errors.New("empty dedupe key")
	}
	sort.Strings(keys)
	where := []string{"tenant_id = ?"}
	args := []any{tenantID}
	for _, k := range keys {
		where = append(where, "lower("+k+") = lower(?)")
		args = append(args, fields[k])
	}
	q := `SELECT id FROM ` + mt.table + ` WHERE ` + strings.Join(where, " AND ") + ` LIMIT 1`
	var id string
	err := r.db.QueryRowContext(ctx, q, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}
