package orderintake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository persists the intake staging inbox. Every statement is
// tenant-scoped; a foreign tenant's id is indistinguishable from a missing one.
type Repository struct {
	db *sql.DB
}

// NewRepository builds the intake store over an opened database.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

const stagingCols = `id, tenant_id, channel, external_reference, idempotency_key, content_hash,
	raw_payload, mapping_json, normalized_json, status, errors_json, booking_id, reject_reason,
	source_meta, created_by, received_at, validated_at, converted_at, created_at, updated_at`

func marshalJSON(v any, empty string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return empty
	}
	return string(b)
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

func scanStaging(sc interface{ Scan(...any) error }) (*StagingOrder, error) {
	var o StagingOrder
	var raw, mapping, normalized, errs, source string
	var validated, converted sql.NullTime
	if err := sc.Scan(&o.ID, &o.TenantID, &o.Channel, &o.ExternalReference, &o.IdempotencyKey, &o.ContentHash,
		&raw, &mapping, &normalized, &o.Status, &errs, &o.BookingID, &o.RejectReason,
		&source, &o.CreatedBy, &o.ReceivedAt, &validated, &converted, &o.CreatedAt, &o.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(raw), &o.RawPayload)
	_ = json.Unmarshal([]byte(mapping), &o.Mapping)
	if strings.TrimSpace(normalized) != "" && normalized != "null" {
		var env Envelope
		if json.Unmarshal([]byte(normalized), &env) == nil {
			o.Normalized = &env
		}
	}
	_ = json.Unmarshal([]byte(errs), &o.Errors)
	_ = json.Unmarshal([]byte(source), &o.SourceMeta)
	if validated.Valid {
		o.ValidatedAt = &validated.Time
	}
	if converted.Valid {
		o.ConvertedAt = &converted.Time
	}
	return &o, nil
}

// Insert stages one row. Unique indexes are the race guard; callers treat a
// unique violation as "someone else staged it first".
func (r *Repository) Insert(ctx context.Context, o *StagingOrder) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO order_intake_staging
		 (id, tenant_id, channel, external_reference, idempotency_key, content_hash,
		  raw_payload, mapping_json, normalized_json, status, errors_json, booking_id, reject_reason,
		  source_meta, created_by, received_at, validated_at, converted_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		o.ID, o.TenantID, o.Channel, o.ExternalReference, o.IdempotencyKey, o.ContentHash,
		marshalJSON(o.RawPayload, "{}"), marshalJSON(o.Mapping, "{}"), marshalJSON(o.Normalized, "{}"),
		o.Status, marshalJSON(o.Errors, "[]"), o.BookingID, o.RejectReason,
		marshalJSON(o.SourceMeta, "{}"), o.CreatedBy, o.ReceivedAt, nullTime(o.ValidatedAt),
		nullTime(o.ConvertedAt), o.CreatedAt, o.UpdatedAt)
	return err
}

// Update writes the mutable staging state, tenant-scoped.
func (r *Repository) Update(ctx context.Context, o *StagingOrder) error {
	if o.UpdatedAt.IsZero() {
		o.UpdatedAt = time.Now().UTC()
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE order_intake_staging
		 SET status = ?, normalized_json = ?, errors_json = ?, booking_id = ?, reject_reason = ?,
		     validated_at = ?, converted_at = ?, updated_at = ?
		 WHERE tenant_id = ? AND id = ?`,
		o.Status, marshalJSON(o.Normalized, "{}"), marshalJSON(o.Errors, "[]"), o.BookingID, o.RejectReason,
		nullTime(o.ValidatedAt), nullTime(o.ConvertedAt), o.UpdatedAt, o.TenantID, o.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Get is tenant-scoped: another tenant's id is ErrNotFound.
func (r *Repository) Get(ctx context.Context, tenantID, id string) (*StagingOrder, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+stagingCols+` FROM order_intake_staging WHERE tenant_id = ? AND id = ?`, tenantID, id)
	o, err := scanStaging(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

func (r *Repository) findOne(ctx context.Context, where string, args ...any) (*StagingOrder, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+stagingCols+` FROM order_intake_staging WHERE tenant_id = ? AND `+where+
			` ORDER BY created_at ASC LIMIT 1`, args...)
	o, err := scanStaging(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

// FindByIdempotencyKey returns the row a replay must resolve to.
func (r *Repository) FindByIdempotencyKey(ctx context.Context, tenantID, key string) (*StagingOrder, error) {
	return r.findOne(ctx, `idempotency_key = ?`, tenantID, key)
}

// FindActiveByExternalReference dedupes one source document. Rejected rows
// are excluded so a corrected retry with the same reference is allowed.
func (r *Repository) FindActiveByExternalReference(ctx context.Context, tenantID, channel, ref string) (*StagingOrder, error) {
	return r.findOne(ctx, `channel = ? AND external_reference = ? AND status <> 'rejected'`, tenantID, channel, ref)
}

// FindActiveByContentHash dedupes identical payloads even without a reference.
func (r *Repository) FindActiveByContentHash(ctx context.Context, tenantID, hash string) (*StagingOrder, error) {
	return r.findOne(ctx, `content_hash = ? AND status <> 'rejected'`, tenantID, hash)
}

// List returns the inbox, newest first, optionally filtered by status.
func (r *Repository) List(ctx context.Context, tenantID, status string, limit, offset int) ([]*StagingOrder, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	q := `SELECT ` + stagingCols + ` FROM order_intake_staging WHERE tenant_id = ?`
	args := []any{tenantID}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*StagingOrder
	for rows.Next() {
		o, err := scanStaging(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// CountByStatus feeds the inbox summary strip.
func (r *Repository) CountByStatus(ctx context.Context, tenantID string) (map[string]int, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM order_intake_staging WHERE tenant_id = ? GROUP BY status`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

// ResolveCustomer maps an intake reference to a tenant-owned customer: exact
// id first, then name (case-insensitive), then phone.
func (r *Repository) ResolveCustomer(ctx context.Context, tenantID, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("%w: customer is empty", ErrUnresolved)
	}
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM customers
		 WHERE tenant_id = ? AND (id = ? OR lower(name) = lower(?) OR phone = ?)
		 ORDER BY CASE WHEN id = ? THEN 0 WHEN lower(name) = lower(?) THEN 1 ELSE 2 END, id
		 LIMIT 1`, tenantID, ref, ref, ref, ref, ref).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: customer %q", ErrUnresolved, ref)
	}
	return id, err
}

// ResolveRoute maps a route reference (id when given) plus pickup/drop
// addresses to a tenant-owned route: an explicit id must belong to the
// tenant, otherwise source/destination are matched case-insensitively.
func (r *Repository) ResolveRoute(ctx context.Context, tenantID, ref, pickup, drop string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref != "" {
		var id string
		err := r.db.QueryRowContext(ctx,
			`SELECT id FROM routes WHERE tenant_id = ? AND id = ?`, tenantID, ref).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("%w: route %q", ErrUnresolved, ref)
		}
		return id, err
	}
	pickup, drop = strings.TrimSpace(pickup), strings.TrimSpace(drop)
	if pickup == "" || drop == "" {
		return "", fmt.Errorf("%w: pickup and drop addresses are required", ErrUnresolved)
	}
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM routes
		 WHERE tenant_id = ? AND lower(source) = lower(?) AND lower(destination) = lower(?)
		 ORDER BY id LIMIT 1`, tenantID, pickup, drop).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: route %q -> %q", ErrUnresolved, pickup, drop)
	}
	return id, err
}

// isUniqueViolation matches SQLite and Postgres unique errors by message.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unique constraint") || strings.Contains(s, "duplicate key")
}
