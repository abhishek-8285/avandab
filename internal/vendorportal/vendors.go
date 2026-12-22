package vendorportal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Vendor statuses mirror the CHECK constraint in migration 00215.
const (
	VendorStatusActive      = "ACTIVE"
	VendorStatusInactive    = "INACTIVE"
	VendorStatusSuspended   = "SUSPENDED"
	VendorStatusBlacklisted = "BLACKLISTED"
	VendorStatusDeleted     = "DELETED"
)

var vendorTypes = map[string]bool{
	"CARRIER": true, "BROKER": true, "SUPPLIER": true, "WORKSHOP": true, "OTHER": true,
}

var vendorStatuses = map[string]bool{
	VendorStatusActive: true, VendorStatusInactive: true, VendorStatusSuspended: true,
	VendorStatusBlacklisted: true, VendorStatusDeleted: true,
}

// Vendor is the tenant-owned master record. Status doubles as the soft-delete
// and blacklist state; rows are never hard-deleted from the portal.
type Vendor struct {
	ID              string
	TenantID        string
	VendorCode      string
	Name            string
	VendorType      string
	Status          string
	BlacklistReason string
	BlacklistedAt   *time.Time
	ContactPerson   string
	ContactEmail    string
	ContactPhone    string
	GSTIN           string
	PAN             string
	Address         string
	City            string
	State           string
	Pincode         string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// VendorInput carries the editable master fields.
type VendorInput struct {
	VendorCode    string
	Name          string
	VendorType    string
	ContactPerson string
	ContactEmail  string
	ContactPhone  string
	GSTIN         string
	PAN           string
	Address       string
	City          string
	State         string
	Pincode       string
}

const vendorColumns = `id, tenant_id, vendor_code, name, vendor_type, status,
	blacklist_reason, blacklisted_at, contact_person, contact_email, contact_phone,
	gstin, pan, address, city, state, pincode, created_at, updated_at`

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanVendor(r rowScanner) (Vendor, error) {
	var (
		v           Vendor
		blacklisted sql.NullTime
	)
	err := r.Scan(&v.ID, &v.TenantID, &v.VendorCode, &v.Name, &v.VendorType, &v.Status,
		&v.BlacklistReason, &blacklisted, &v.ContactPerson, &v.ContactEmail, &v.ContactPhone,
		&v.GSTIN, &v.PAN, &v.Address, &v.City, &v.State, &v.Pincode, &v.CreatedAt, &v.UpdatedAt)
	if blacklisted.Valid {
		t := blacklisted.Time
		v.BlacklistedAt = &t
	}
	return v, err
}

// CreateVendor inserts a tenant-scoped vendor. A blank code is generated so
// the unique (tenant_id, vendor_code) constraint never blocks a quick create.
func (s *Service) CreateVendor(ctx context.Context, tenantID string, in VendorInput) (*Vendor, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	in.Name = clean(in.Name)
	if in.Name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	in.VendorCode = clean(in.VendorCode)
	if in.VendorCode == "" {
		in.VendorCode = "VND-" + strings.ToUpper(newID()[:8])
	}
	in.VendorType = strings.ToUpper(clean(in.VendorType))
	if in.VendorType == "" {
		in.VendorType = "CARRIER"
	}
	if !vendorTypes[in.VendorType] {
		return nil, fmt.Errorf("%w: unknown vendor type %q", ErrInvalidInput, in.VendorType)
	}

	id := newID()
	now := nowUTC()
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO vendors (id, tenant_id, vendor_code, name, vendor_type, status,
			contact_person, contact_email, contact_phone, gstin, pan, address, city, state,
			pincode, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
		id, tenantID, in.VendorCode, in.Name, in.VendorType, VendorStatusActive,
		clean(in.ContactPerson), strings.ToLower(clean(in.ContactEmail)), clean(in.ContactPhone),
		strings.ToUpper(clean(in.GSTIN)), strings.ToUpper(clean(in.PAN)), clean(in.Address),
		clean(in.City), clean(in.State), clean(in.Pincode), now, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, fmt.Errorf("%w: vendor code %q already exists", ErrDuplicate, in.VendorCode)
		}
		return nil, fmt.Errorf("create vendor: %w", err)
	}
	return s.GetVendor(ctx, tenantID, id)
}

// UpdateVendor edits the master fields of an existing vendor.
func (s *Service) UpdateVendor(ctx context.Context, tenantID, vendorID string, in VendorInput) error {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return err
	}
	in.Name = clean(in.Name)
	if in.Name == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE vendors SET name=$1, contact_person=$2, contact_email=$3, contact_phone=$4,
			gstin=$5, pan=$6, address=$7, city=$8, state=$9, pincode=$10, updated_at=$11
		WHERE id=$12 AND tenant_id=$13 AND status != $14`,
		in.Name, clean(in.ContactPerson), strings.ToLower(clean(in.ContactEmail)), clean(in.ContactPhone),
		strings.ToUpper(clean(in.GSTIN)), strings.ToUpper(clean(in.PAN)), clean(in.Address),
		clean(in.City), clean(in.State), clean(in.Pincode), nowUTC(), vendorID, tenantID, VendorStatusDeleted)
	if err != nil {
		return fmt.Errorf("update vendor: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetVendorStatus applies activate / suspend / blacklist / soft-delete.
// Blacklisting records the reason and timestamp; reactivation clears them.
func (s *Service) SetVendorStatus(ctx context.Context, tenantID, vendorID, status, reason string) error {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return err
	}
	status = strings.ToUpper(clean(status))
	if !vendorStatuses[status] {
		return fmt.Errorf("%w: unknown vendor status %q", ErrInvalidInput, status)
	}
	var blacklistedAt interface{}
	reason = clean(reason)
	if status == VendorStatusBlacklisted {
		blacklistedAt = nowUTC()
	} else {
		reason = ""
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE vendors SET status=$1, blacklist_reason=$2, blacklisted_at=$3, updated_at=$4
		WHERE id=$5 AND tenant_id=$6`,
		status, reason, blacklistedAt, nowUTC(), vendorID, tenantID)
	if err != nil {
		return fmt.Errorf("set vendor status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetVendor returns one vendor inside the tenant. Cross-tenant ids are
// indistinguishable from missing ids (ErrNotFound → handler 404).
func (s *Service) GetVendor(ctx context.Context, tenantID, vendorID string) (*Vendor, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+vendorColumns+` FROM vendors WHERE id=$1 AND tenant_id=$2`, vendorID, tenantID)
	v, err := scanVendor(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get vendor: %w", err)
	}
	return &v, nil
}

// ContactInput is the subset a vendor portal user may edit on its own profile.
type ContactInput struct {
	ContactPerson string
	ContactEmail  string
	ContactPhone  string
	Address       string
	City          string
	State         string
	Pincode       string
}

// UpdateContact edits the vendor's own contact block. It is scoped by tenant
// and vendor id resolved from the portal membership.
func (s *Service) UpdateContact(ctx context.Context, tenantID, vendorID string, in ContactInput) error {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE vendors SET contact_person=$1, contact_email=$2, contact_phone=$3,
			address=$4, city=$5, state=$6, pincode=$7, updated_at=$8
		WHERE id=$9 AND tenant_id=$10 AND status != $11`,
		clean(in.ContactPerson), strings.ToLower(clean(in.ContactEmail)), clean(in.ContactPhone),
		clean(in.Address), clean(in.City), clean(in.State), clean(in.Pincode), nowUTC(),
		vendorID, tenantID, VendorStatusDeleted)
	if err != nil {
		return fmt.Errorf("update vendor contact: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListVendors pages through the tenant's vendors. Deleted rows stay hidden
// unless explicitly requested by status.
func (s *Service) ListVendors(ctx context.Context, tenantID, query, status string, limit, offset int) ([]Vendor, int64, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	where := " WHERE tenant_id = $1"
	args := []interface{}{tenantID}
	status = strings.ToUpper(clean(status))
	if status != "" {
		where += fmt.Sprintf(" AND status = $%d", len(args)+1)
		args = append(args, status)
	} else {
		where += " AND status != 'DELETED'"
	}
	if q := clean(query); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		where += fmt.Sprintf(` AND (lower(name) LIKE $%d OR lower(vendor_code) LIKE $%d
			OR lower(contact_email) LIKE $%d OR lower(gstin) LIKE $%d)`,
			len(args)+1, len(args)+2, len(args)+3, len(args)+4)
		args = append(args, like, like, like, like)
	}

	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM vendors"+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count vendors: %w", err)
	}

	listSQL := fmt.Sprintf("SELECT %s FROM vendors%s ORDER BY name LIMIT $%d OFFSET $%d",
		vendorColumns, where, len(args)+1, len(args)+2)
	rows, err := s.db.QueryContext(ctx, listSQL, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list vendors: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Vendor, 0, limit)
	for rows.Next() {
		v, err := scanVendor(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan vendor: %w", err)
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}
