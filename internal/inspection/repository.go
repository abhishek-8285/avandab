package inspection

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Repository is the persistence seam for inspection templates, runs, media
// and the work-order auto-open hook. Every method is tenant-scoped.
type Repository interface {
	CreateTemplate(ctx context.Context, t *Template) error
	UpdateTemplate(ctx context.Context, t *Template) error
	GetTemplate(ctx context.Context, tenantID, id string) (*Template, error)
	ListTemplates(ctx context.Context, tenantID, assetClass, inspectionType string, activeOnly bool) ([]Template, error)
	TemplateUsed(ctx context.Context, tenantID, templateID string) (bool, error)
	VehicleExists(ctx context.Context, tenantID, vehicleID string) (bool, error)
	DriverExists(ctx context.Context, tenantID, driverID string) (bool, error)
	TripExists(ctx context.Context, tenantID, tripID string) (bool, error)
	VehicleOptions(ctx context.Context, tenantID string) ([]Option, error)
	DriverOptions(ctx context.Context, tenantID string) ([]Option, error)

	CreateInspection(ctx context.Context, i *Inspection) error
	GetInspection(ctx context.Context, tenantID, id string) (*Inspection, error)
	ListInspections(ctx context.Context, f InspectionFilter) ([]Inspection, int, error)
	SaveInspectionDraft(ctx context.Context, i *Inspection) error
	SubmitInspection(ctx context.Context, i *Inspection) error
	ReviewInspection(ctx context.Context, tenantID, id, reviewerID, status, notes string) error

	AddMedia(ctx context.Context, m *Media) error
	ListMedia(ctx context.Context, tenantID, inspectionID string) ([]Media, error)

	FindOpenWorkOrder(ctx context.Context, tenantID, vehicleID string) (string, error)
	CreateWorkOrder(ctx context.Context, tenantID, vehicleID, title, description string) (string, error)
}

// SQLRepository is the SQLite/Postgres implementation of Repository.
type SQLRepository struct {
	db *sql.DB
}

// NewSQLRepository wires the repository against the database.
func NewSQLRepository(db *sql.DB) *SQLRepository {
	return &SQLRepository{db: db}
}

const templateColumns = `id, tenant_id, name, asset_class, inspection_type, version, active,
	description, COALESCE(created_by, ''), created_at, updated_at`

// CreateTemplate stores a new version: the next version number for the name is
// allocated, any other active template for the same tenant+asset class+type is
// deactivated, then the template and its items are inserted atomically.
func (r *SQLRepository) CreateTemplate(ctx context.Context, t *Template) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	if t.Version < 1 {
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(version), 0) + 1 FROM inspection_templates WHERE tenant_id = $1 AND name = $2`,
			t.TenantID, t.Name).Scan(&t.Version); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE inspection_templates SET active = 0, updated_at = $1
		 WHERE tenant_id = $2 AND asset_class = $3 AND inspection_type = $4 AND active = 1 AND id <> $5`,
		now, t.TenantID, t.AssetClass, t.InspectionType, t.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO inspection_templates (id, tenant_id, name, asset_class, inspection_type, version, active, description, created_by, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		t.ID, t.TenantID, t.Name, t.AssetClass, t.InspectionType, t.Version, boolInt(t.Active),
		t.Description, nullStr(t.CreatedBy), t.CreatedAt, t.UpdatedAt); err != nil {
		return err
	}
	if err := insertTemplateItems(ctx, tx, t); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateTemplate rewrites an unused template's header and items. The service
// refuses templates already referenced by an inspection.
func (r *SQLRepository) UpdateTemplate(ctx context.Context, t *Template) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	t.UpdatedAt = time.Now().UTC()
	res, err := tx.ExecContext(ctx,
		`UPDATE inspection_templates SET name = $1, description = $2, updated_at = $3
		 WHERE tenant_id = $4 AND id = $5`,
		t.Name, t.Description, t.UpdatedAt, t.TenantID, t.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM inspection_template_items WHERE tenant_id = $1 AND template_id = $2`,
		t.TenantID, t.ID); err != nil {
		return err
	}
	if err := insertTemplateItems(ctx, tx, t); err != nil {
		return err
	}
	return tx.Commit()
}

func insertTemplateItems(ctx context.Context, tx *sql.Tx, t *Template) error {
	now := time.Now().UTC()
	for i := range t.Items {
		it := &t.Items[i]
		if it.ID == "" {
			it.ID = uuid.NewString()
		}
		it.TenantID = t.TenantID
		it.TemplateID = t.ID
		if it.CreatedAt.IsZero() {
			it.CreatedAt = now
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO inspection_template_items
			 (id, tenant_id, template_id, seq, label, item_type, mandatory, photo_required, fail_severity, help_text, created_at)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
			it.ID, it.TenantID, it.TemplateID, it.Seq, it.Label, it.ItemType,
			boolInt(it.Mandatory), boolInt(it.PhotoRequired), it.FailSeverity, it.HelpText, it.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}

// GetTemplate returns one template with items, or ErrNotFound for a foreign id.
func (r *SQLRepository) GetTemplate(ctx context.Context, tenantID, id string) (*Template, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+templateColumns+` FROM inspection_templates WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	t, err := scanTemplate(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, tenant_id, template_id, seq, label, item_type, mandatory, photo_required, fail_severity, help_text, created_at
		 FROM inspection_template_items WHERE tenant_id = $1 AND template_id = $2 ORDER BY seq`, tenantID, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var it TemplateItem
		var mandatory, photo int
		if err := rows.Scan(&it.ID, &it.TenantID, &it.TemplateID, &it.Seq, &it.Label, &it.ItemType,
			&mandatory, &photo, &it.FailSeverity, &it.HelpText, &it.CreatedAt); err != nil {
			return nil, err
		}
		it.Mandatory = mandatory == 1
		it.PhotoRequired = photo == 1
		t.Items = append(t.Items, it)
	}
	return t, rows.Err()
}

// ListTemplates returns the tenant's templates, newest version first.
func (r *SQLRepository) ListTemplates(ctx context.Context, tenantID, assetClass, inspectionType string, activeOnly bool) ([]Template, error) {
	if tenantID == "" {
		return nil, nil
	}
	query := `SELECT ` + templateColumns + ` FROM inspection_templates WHERE tenant_id = $1`
	args := []interface{}{tenantID}
	if assetClass != "" {
		query += ` AND asset_class = $` + placeholders(len(args)+1)
		args = append(args, assetClass)
	}
	if inspectionType != "" {
		query += ` AND inspection_type = $` + placeholders(len(args)+1)
		args = append(args, inspectionType)
	}
	if activeOnly {
		query += ` AND active = 1`
	}
	query += ` ORDER BY name, version DESC`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Template
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// TemplateUsed reports whether any inspection references the template.
func (r *SQLRepository) TemplateUsed(ctx context.Context, tenantID, templateID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM inspections WHERE tenant_id = $1 AND template_id = $2`,
		tenantID, templateID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// VehicleExists checks the vehicle belongs to the caller's tenant (a foreign
// vehicle must never be inspectable).
func (r *SQLRepository) VehicleExists(ctx context.Context, tenantID, vehicleID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM vehicles WHERE tenant_id = $1 AND id = $2`,
		tenantID, vehicleID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// DriverExists checks the driver belongs to the caller's tenant.
func (r *SQLRepository) DriverExists(ctx context.Context, tenantID, driverID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM drivers WHERE tenant_id = $1 AND id = $2`,
		tenantID, driverID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// TripExists checks the trip belongs to the caller's tenant.
func (r *SQLRepository) TripExists(ctx context.Context, tenantID, tripID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM trips WHERE tenant_id = $1 AND id = $2`,
		tenantID, tripID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// VehicleOptions lists the tenant's vehicles for the inspection form pickers.
func (r *SQLRepository) VehicleOptions(ctx context.Context, tenantID string) ([]Option, error) {
	return r.options(ctx,
		`SELECT id, COALESCE(NULLIF(registration_number,''), vehicle_number, id) FROM vehicles WHERE tenant_id = $1 ORDER BY vehicle_number`,
		tenantID)
}

// DriverOptions lists the tenant's drivers for the inspection form pickers.
func (r *SQLRepository) DriverOptions(ctx context.Context, tenantID string) ([]Option, error) {
	return r.options(ctx,
		`SELECT id, TRIM(first_name || ' ' || last_name) FROM drivers WHERE tenant_id = $1 ORDER BY first_name, last_name`,
		tenantID)
}

func (r *SQLRepository) options(ctx context.Context, query, tenantID string) ([]Option, error) {
	rows, err := r.db.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Option{}
	for rows.Next() {
		var o Option
		if rows.Scan(&o.ID, &o.Label) == nil {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

// CreateInspection inserts a draft run plus one snapshot row per template item.
func (r *SQLRepository) CreateInspection(ctx context.Context, i *Inspection) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	if i.StartedAt.IsZero() {
		i.StartedAt = now
	}
	i.CreatedAt = now
	i.UpdatedAt = now
	if i.Status == "" {
		i.Status = "draft"
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO inspections (id, tenant_id, template_id, vehicle_id, driver_id, trip_id, status, result,
			odometer_km, engine_hours, gps_lat, gps_lng, driver_signature_url, inspector_signature_url,
			started_at, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,NULL,$8,$9,$10,$11,'','',$12,$13,$14)`,
		i.ID, i.TenantID, i.TemplateID, i.VehicleID, nullStrPtr(i.DriverID), nullStrPtr(i.TripID), i.Status,
		nullFloatPtr(i.OdometerKM), nullFloatPtr(i.EngineHours), nullFloatPtr(i.GPSLat), nullFloatPtr(i.GPSLng),
		i.StartedAt, i.CreatedAt, i.UpdatedAt); err != nil {
		return err
	}
	for k := range i.Items {
		it := &i.Items[k]
		if it.ID == "" {
			it.ID = uuid.NewString()
		}
		it.TenantID = i.TenantID
		it.InspectionID = i.ID
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO inspection_items (id, tenant_id, inspection_id, template_item_id, seq, label, item_type, severity)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			it.ID, it.TenantID, it.InspectionID, nullStrPtr(it.TemplateItemID), it.Seq, it.Label, it.ItemType,
			nullStrPtr(it.Severity)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const inspectionSelect = `SELECT i.id, i.tenant_id, i.template_id, COALESCE(t.name, ''), i.vehicle_id,
	i.driver_id, i.trip_id, i.status, i.result, i.odometer_km, i.engine_hours, i.gps_lat, i.gps_lng,
	i.driver_signature_url, i.inspector_signature_url, i.signed_at, i.reviewed_by, i.reviewed_at,
	i.review_notes, i.started_at, i.submitted_at, i.created_at, i.updated_at
	FROM inspections i LEFT JOIN inspection_templates t ON t.id = i.template_id AND t.tenant_id = i.tenant_id`

// GetInspection returns a run with items and media, or ErrNotFound.
func (r *SQLRepository) GetInspection(ctx context.Context, tenantID, id string) (*Inspection, error) {
	row := r.db.QueryRowContext(ctx, inspectionSelect+` WHERE i.tenant_id = $1 AND i.id = $2`, tenantID, id)
	insp, err := scanInspection(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	items, err := r.listItems(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	insp.Items = items
	media, err := r.ListMedia(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	insp.Media = media
	return insp, nil
}

func (r *SQLRepository) listItems(ctx context.Context, tenantID, inspectionID string) ([]InspectionItem, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, tenant_id, inspection_id, template_item_id, seq, label, item_type, answer, passed,
			severity, notes, work_order_id
		 FROM inspection_items WHERE tenant_id = $1 AND inspection_id = $2 ORDER BY seq`, tenantID, inspectionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []InspectionItem
	for rows.Next() {
		var it InspectionItem
		var tmplItem, severity, woID sql.NullString
		var passed sql.NullInt64
		if err := rows.Scan(&it.ID, &it.TenantID, &it.InspectionID, &tmplItem, &it.Seq, &it.Label, &it.ItemType,
			&it.Answer, &passed, &severity, &it.Notes, &woID); err != nil {
			return nil, err
		}
		if tmplItem.Valid {
			it.TemplateItemID = &tmplItem.String
		}
		if passed.Valid {
			b := passed.Int64 == 1
			it.Passed = &b
		}
		if severity.Valid {
			it.Severity = &severity.String
		}
		if woID.Valid {
			it.WorkOrderID = &woID.String
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListInspections returns a page of runs plus the total for the filter.
func (r *SQLRepository) ListInspections(ctx context.Context, f InspectionFilter) ([]Inspection, int, error) {
	if f.TenantID == "" {
		return nil, 0, nil
	}
	where := ` WHERE i.tenant_id = $1`
	args := []interface{}{f.TenantID}
	if f.Status != "" {
		where += ` AND i.status = $` + placeholders(len(args)+1)
		args = append(args, f.Status)
	}
	if f.VehicleID != "" {
		where += ` AND i.vehicle_id = $` + placeholders(len(args)+1)
		args = append(args, f.VehicleID)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM inspections i`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := inspectionSelect + where + ` ORDER BY i.started_at DESC LIMIT $` + placeholders(len(args)+1) +
		` OFFSET $` + placeholders(len(args)+2)
	args = append(args, limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var out []Inspection
	for rows.Next() {
		insp, err := scanInspection(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *insp)
	}
	return out, total, rows.Err()
}

// SaveInspectionDraft persists header readings/answers while the run is a draft.
func (r *SQLRepository) SaveInspectionDraft(ctx context.Context, i *Inspection) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	i.UpdatedAt = time.Now().UTC()
	res, err := tx.ExecContext(ctx,
		`UPDATE inspections SET odometer_km = $1, engine_hours = $2, gps_lat = $3, gps_lng = $4,
			driver_signature_url = $5, inspector_signature_url = $6, updated_at = $7
		 WHERE tenant_id = $8 AND id = $9 AND status = 'draft'`,
		nullFloatPtr(i.OdometerKM), nullFloatPtr(i.EngineHours), nullFloatPtr(i.GPSLat), nullFloatPtr(i.GPSLng),
		i.DriverSignatureURL, i.InspectorSignatureURL, i.UpdatedAt, i.TenantID, i.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrInvalidState
	}
	if err := updateItems(ctx, tx, i); err != nil {
		return err
	}
	return tx.Commit()
}

// SubmitInspection finalizes a draft: status/result/signatures and every item
// answer (including auto-opened work-order links) land in one transaction.
func (r *SQLRepository) SubmitInspection(ctx context.Context, i *Inspection) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	i.UpdatedAt = time.Now().UTC()
	res, err := tx.ExecContext(ctx,
		`UPDATE inspections SET status = 'submitted', result = $1, odometer_km = $2, engine_hours = $3,
			gps_lat = $4, gps_lng = $5, driver_signature_url = $6, inspector_signature_url = $7,
			signed_at = $8, submitted_at = $8, updated_at = $8
		 WHERE tenant_id = $9 AND id = $10 AND status = 'draft'`,
		nullStrPtr(i.Result), nullFloatPtr(i.OdometerKM), nullFloatPtr(i.EngineHours),
		nullFloatPtr(i.GPSLat), nullFloatPtr(i.GPSLng), i.DriverSignatureURL, i.InspectorSignatureURL,
		i.UpdatedAt, i.TenantID, i.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrInvalidState
	}
	i.Status = "submitted"
	i.SubmittedAt = &i.UpdatedAt
	i.SignedAt = &i.UpdatedAt
	if err := updateItems(ctx, tx, i); err != nil {
		return err
	}
	return tx.Commit()
}

func updateItems(ctx context.Context, tx *sql.Tx, i *Inspection) error {
	for k := range i.Items {
		it := &i.Items[k]
		if _, err := tx.ExecContext(ctx,
			`UPDATE inspection_items SET answer = $1, passed = $2, notes = $3, work_order_id = $4
			 WHERE id = $5 AND inspection_id = $6 AND tenant_id = $7`,
			it.Answer, nullBoolPtr(it.Passed), it.Notes, nullStrPtr(it.WorkOrderID),
			it.ID, i.ID, i.TenantID); err != nil {
			return err
		}
	}
	return nil
}

// ReviewInspection approves or rejects a submitted run.
func (r *SQLRepository) ReviewInspection(ctx context.Context, tenantID, id, reviewerID, status, notes string) error {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx,
		`UPDATE inspections SET status = $1, reviewed_by = $2, reviewed_at = $3, review_notes = $4, updated_at = $3
		 WHERE tenant_id = $5 AND id = $6 AND status = 'submitted'`,
		status, nullStr(reviewerID), now, notes, tenantID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrInvalidState
	}
	return nil
}

// AddMedia stores an evidence reference; the insert is guarded by tenant
// ownership of the parent inspection.
func (r *SQLRepository) AddMedia(ctx context.Context, m *Media) error {
	if m.ID == "" {
		m.ID = uuid.NewString()
	}
	m.CreatedAt = time.Now().UTC()
	res, err := r.db.ExecContext(ctx,
		`INSERT INTO inspection_media (id, tenant_id, inspection_id, inspection_item_id, file_url, media_type, captured_at, created_at)
		 SELECT $1,$2,$3,$4,$5,$6,$7,$8
		 WHERE EXISTS (SELECT 1 FROM inspections WHERE id = $3 AND tenant_id = $2)`,
		m.ID, m.TenantID, m.InspectionID, nullStrPtr(m.InspectionItemID), m.FileURL, m.MediaType,
		nullTimePtr(m.CapturedAt), m.CreatedAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListMedia returns evidence captured for a run, newest first.
func (r *SQLRepository) ListMedia(ctx context.Context, tenantID, inspectionID string) ([]Media, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, tenant_id, inspection_id, inspection_item_id, file_url, media_type, captured_at, created_at
		 FROM inspection_media WHERE tenant_id = $1 AND inspection_id = $2 ORDER BY created_at DESC`,
		tenantID, inspectionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Media
	for rows.Next() {
		var m Media
		var itemID sql.NullString
		var captured sql.NullTime
		if err := rows.Scan(&m.ID, &m.TenantID, &m.InspectionID, &itemID, &m.FileURL, &m.MediaType,
			&captured, &m.CreatedAt); err != nil {
			return nil, err
		}
		if itemID.Valid {
			m.InspectionItemID = &itemID.String
		}
		if captured.Valid {
			m.CapturedAt = &captured.Time
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// FindOpenWorkOrder returns the newest non-terminal card for the vehicle, or
// "" when none exists. One card per vehicle is reused across inspection
// failures instead of opening duplicates.
func (r *SQLRepository) FindOpenWorkOrder(ctx context.Context, tenantID, vehicleID string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM work_orders
		 WHERE tenant_id = $1 AND vehicle_id = $2 AND status NOT IN ('done','cancelled')
		 ORDER BY created_at DESC LIMIT 1`, tenantID, vehicleID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// CreateWorkOrder opens a job card. A concurrent opener may win the partial
// unique index (00194); callers re-find the winner on error.
func (r *SQLRepository) CreateWorkOrder(ctx context.Context, tenantID, vehicleID, title, description string) (string, error) {
	id := uuid.NewString()
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO work_orders (id, tenant_id, vehicle_id, title, description, status, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,'open',$6,$6)`,
		id, tenantID, vehicleID, title, description, now)
	if err != nil {
		return "", err
	}
	return id, nil
}

// --- scanning / conversion helpers ---

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanTemplate(row rowScanner) (*Template, error) {
	var t Template
	var active int
	if err := row.Scan(&t.ID, &t.TenantID, &t.Name, &t.AssetClass, &t.InspectionType, &t.Version,
		&active, &t.Description, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, err
	}
	t.Active = active == 1
	return &t, nil
}

func scanInspection(row rowScanner) (*Inspection, error) {
	var i Inspection
	var driverID, tripID, result, reviewedBy sql.NullString
	var odo, engine, lat, lng sql.NullFloat64
	var signedAt, reviewedAt, submittedAt sql.NullTime
	if err := row.Scan(&i.ID, &i.TenantID, &i.TemplateID, &i.TemplateName, &i.VehicleID,
		&driverID, &tripID, &i.Status, &result, &odo, &engine, &lat, &lng,
		&i.DriverSignatureURL, &i.InspectorSignatureURL, &signedAt, &reviewedBy, &reviewedAt,
		&i.ReviewNotes, &i.StartedAt, &submittedAt, &i.CreatedAt, &i.UpdatedAt); err != nil {
		return nil, err
	}
	if driverID.Valid {
		i.DriverID = &driverID.String
	}
	if tripID.Valid {
		i.TripID = &tripID.String
	}
	if result.Valid {
		i.Result = &result.String
	}
	if odo.Valid {
		i.OdometerKM = &odo.Float64
	}
	if engine.Valid {
		i.EngineHours = &engine.Float64
	}
	if lat.Valid {
		i.GPSLat = &lat.Float64
	}
	if lng.Valid {
		i.GPSLng = &lng.Float64
	}
	if signedAt.Valid {
		i.SignedAt = &signedAt.Time
	}
	if reviewedBy.Valid {
		i.ReviewedBy = &reviewedBy.String
	}
	if reviewedAt.Valid {
		i.ReviewedAt = &reviewedAt.Time
	}
	if submittedAt.Valid {
		i.SubmittedAt = &submittedAt.Time
	}
	return &i, nil
}

func placeholders(n int) string {
	return strconv.Itoa(n)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullStr(s string) sql.NullString {
	if strings.TrimSpace(s) == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func nullStrPtr(s *string) sql.NullString {
	if s == nil || strings.TrimSpace(*s) == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

func nullFloatPtr(f *float64) sql.NullFloat64 {
	if f == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *f, Valid: true}
}

func nullBoolPtr(b *bool) sql.NullInt64 {
	if b == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(boolInt(*b)), Valid: true}
}

func nullTimePtr(t *time.Time) sql.NullTime {
	if t == nil || t.IsZero() {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: *t, Valid: true}
}
