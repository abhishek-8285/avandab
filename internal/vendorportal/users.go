package vendorportal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"transport-app/internal/auth"
)

// Portal roles mirror the vendor_users CHECK constraint. They are the only
// authorization input for portal routes: internal users.role_id is never
// consulted, so a vendor login can never inherit internal permissions.
const (
	PortalOwner      = "OWNER"
	PortalAdmin      = "ADMIN"
	PortalDispatcher = "DISPATCHER"
	PortalViewer     = "VIEWER"
	PortalDriver     = "DRIVER"
)

// Portal actions checked by handlers.
const (
	ActionBidWrite      = "bid:write"
	ActionDocumentWrite = "document:write"
	ActionProfileWrite  = "profile:write"
	ActionUserManage    = "user:manage"
)

var portalRoles = map[string]bool{
	PortalOwner: true, PortalAdmin: true, PortalDispatcher: true, PortalViewer: true, PortalDriver: true,
}

// ValidPortalRole reports whether role is one of the vendor_users CHECK values.
func ValidPortalRole(role string) bool { return portalRoles[strings.ToUpper(clean(role))] }

// PortalAllows reports whether a portal role may perform an action. Unknown
// roles and actions deny by default.
func PortalAllows(role, action string) bool {
	switch strings.ToUpper(role) {
	case PortalOwner, PortalAdmin:
		return action == ActionBidWrite || action == ActionDocumentWrite ||
			action == ActionProfileWrite || action == ActionUserManage
	case PortalDispatcher:
		return action == ActionBidWrite || action == ActionDocumentWrite
	case PortalDriver:
		return action == ActionDocumentWrite
	case PortalViewer:
		return false
	default:
		return false
	}
}

// Membership is the resolved vendor identity for one logged-in user. The
// vendor_id here is the only source of portal data scoping.
type Membership struct {
	VendorUserID string
	TenantID     string
	VendorID     string
	UserID       string
	PortalRole   string
	VendorName   string
	VendorStatus string
}

// Allows applies portal-role checks to this membership. A vendor that is
// suspended, blacklisted or deleted can perform no portal action.
func (m *Membership) Allows(action string) bool {
	if m == nil {
		return false
	}
	switch m.VendorStatus {
	case VendorStatusSuspended, VendorStatusBlacklisted, VendorStatusDeleted:
		return false
	}
	return PortalAllows(m.PortalRole, action)
}

// VendorUser is a portal login linked to a vendor.
type VendorUser struct {
	ID         string
	TenantID   string
	VendorID   string
	UserID     string
	Email      string
	Name       string
	PortalRole string
	Status     string
	CreatedAt  time.Time
}

// LinkVendorUser attaches a user to a vendor with a portal role. Re-linking
// updates the role instead of duplicating the UNIQUE(vendor_id, user_id) row.
func (s *Service) LinkVendorUser(ctx context.Context, tenantID, vendorID, userID, portalRole string) (string, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return "", err
	}
	portalRole = strings.ToUpper(clean(portalRole))
	if !portalRoles[portalRole] {
		return "", fmt.Errorf("%w: unknown portal role %q", ErrInvalidInput, portalRole)
	}
	if _, err := s.GetVendor(ctx, tenantID, vendorID); err != nil {
		return "", err
	}
	var id string
	err = s.db.QueryRowContext(ctx, `
		INSERT INTO vendor_users (id, tenant_id, vendor_id, user_id, portal_role, status, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,'ACTIVE',$6,$6)
		ON CONFLICT(vendor_id, user_id) DO UPDATE SET
			portal_role = excluded.portal_role, status = 'ACTIVE', updated_at = excluded.updated_at
		RETURNING id`,
		newID(), tenantID, vendorID, userID, portalRole, nowUTC()).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("link vendor user: %w", err)
	}
	return id, nil
}

// MembershipForUser resolves the active vendor link for a session user in a
// tenant. Missing tenants, users and vendors all report ErrNotFound so the
// guard cannot be used to probe other tenants.
func (s *Service) MembershipForUser(ctx context.Context, tenantID, userID string) (*Membership, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(userID) == "" {
		return nil, ErrNotFound
	}
	var m Membership
	err = s.db.QueryRowContext(ctx, `
		SELECT vu.id, vu.tenant_id, vu.vendor_id, vu.user_id, vu.portal_role, v.name, v.status
		FROM vendor_users vu
		JOIN vendors v ON v.id = vu.vendor_id AND v.tenant_id = vu.tenant_id
		WHERE vu.tenant_id = $1 AND vu.user_id = $2 AND vu.status = 'ACTIVE'
		ORDER BY vu.created_at ASC LIMIT 1`, tenantID, userID).
		Scan(&m.VendorUserID, &m.TenantID, &m.VendorID, &m.UserID, &m.PortalRole, &m.VendorName, &m.VendorStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("membership: %w", err)
	}
	return &m, nil
}

// ListVendorUsers returns the logins attached to a vendor inside the tenant.
func (s *Service) ListVendorUsers(ctx context.Context, tenantID, vendorID string) ([]VendorUser, error) {
	tenantID, err := requireTenant(tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT vu.id, vu.tenant_id, vu.vendor_id, vu.user_id, u.email, u.name,
			vu.portal_role, vu.status, vu.created_at
		FROM vendor_users vu JOIN users u ON u.id = vu.user_id
		WHERE vu.tenant_id = $1 AND vu.vendor_id = $2
		ORDER BY vu.created_at ASC`, tenantID, vendorID)
	if err != nil {
		return nil, fmt.Errorf("list vendor users: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []VendorUser
	for rows.Next() {
		var u VendorUser
		if err := rows.Scan(&u.ID, &u.TenantID, &u.VendorID, &u.UserID, &u.Email, &u.Name,
			&u.PortalRole, &u.Status, &u.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan vendor user: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// FindUserByEmail resolves a user for the invite flow. tenant_id is returned
// so the caller can refuse to link a user that belongs to another tenant.
func (s *Service) FindUserByEmail(ctx context.Context, email string) (id, name, tenantID string, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT id, name, tenant_id FROM users WHERE lower(email) = lower($1)`, clean(email)).
		Scan(&id, &name, &tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrNotFound
	}
	return id, name, tenantID, err
}

// UserHasVendorMembership guards invite redemption: only a user that an admin
// already linked to a vendor may set a password through an invite token.
func (s *Service) UserHasVendorMembership(ctx context.Context, userID string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM vendor_users WHERE user_id = $1`, userID).Scan(&n); err != nil {
		return false, fmt.Errorf("vendor membership lookup: %w", err)
	}
	return n > 0, nil
}

// SetUserPassword completes an invite: the token is the proof of identity, so
// no session is needed. Password policy comes from auth.ValidatePassword.
func (s *Service) SetUserPassword(ctx context.Context, userID, password string) error {
	if err := auth.ValidatePassword(password); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalidInput, err)
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET password_hash = $1, status = 'active', updated_at = $2 WHERE id = $3`,
		hash, nowUTC(), userID)
	if err != nil {
		return fmt.Errorf("set invite password: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ExternalPortalRoleID returns the seeded external-user role (customer) id.
// Vendor logins deliberately get the least-privileged external role; portal
// authority comes from vendor_users.portal_role, never from this role.
func (s *Service) ExternalPortalRoleID(ctx context.Context) (int64, error) {
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM roles WHERE name = 'customer'`).Scan(&id); err != nil {
		return 0, fmt.Errorf("customer role missing: %w", err)
	}
	return id, nil
}

// StripInternalRoles removes internal RBAC grants from a portal user so a
// vendor login inherits no internal permission even if it reaches an
// RBAC-guarded route. Portal authority is vendor_users.portal_role only.
func (s *Service) StripInternalRoles(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_roles WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("strip portal user roles: %w", err)
	}
	return nil
}
