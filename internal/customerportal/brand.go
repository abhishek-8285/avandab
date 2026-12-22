package customerportal

// White-label brand resolution for the shipper portal, extracted from
// internal/handlers/customer_portal.go (handlers-end-state ADR, Phase 2).
// The handler keeps App.tenantBrand/withBrand as thin delegating wrappers so
// its branding characterization tests and template rendering stay unchanged.

import (
	"context"
	"database/sql"

	appdb "transport-app/internal/database"
	"transport-app/internal/shared"
)

// Brand is the customer-facing identity for white-labelled shipper pages.
type Brand struct {
	Name  string
	Logo  string
	Color string
}

// TenantBrand resolves the transporter's own brand: tenant profile first,
// platform company settings second, product default last. White-label means
// the shipper must see the transporter, never the platform vendor.
func TenantBrand(ctx context.Context, db *sql.DB) Brand {
	b := Brand{Name: "Avandab"}
	if db == nil {
		return b
	}

	var name, logo sql.NullString
	if tid := string(shared.TenantIDFromContext(ctx)); tid != "" {
		if q, err := appdb.Rebind(`SELECT company_name, logo_path FROM tenant_company_profiles WHERE tenant_id = ?`); err == nil {
			_ = db.QueryRowContext(ctx, q, tid).Scan(&name, &logo)
		}
	}
	if !name.Valid || name.String == "" {
		if q, err := appdb.Rebind(`SELECT company_name, logo_path FROM company_settings WHERE id = 1`); err == nil {
			_ = db.QueryRowContext(ctx, q).Scan(&name, &logo)
		}
	}

	if name.Valid && name.String != "" {
		b.Name = name.String
	}
	if logo.Valid && logo.String != "" {
		b.Logo = logo.String
	}
	return b
}

// BrandForUser overlays the white-label identity of the 3PL client a portal
// user is pinned to (customer_users.client_id) on the transporter brand. A
// user without a client link keeps the tenant brand.
func BrandForUser(ctx context.Context, db *sql.DB, userID string) Brand {
	b := TenantBrand(ctx, db)
	if db == nil || userID == "" {
		return b
	}
	tenantID := string(shared.TenantIDFromContext(ctx))
	var name, logo, color sql.NullString
	q, err := appdb.Rebind(`SELECT cl.brand_name, cl.brand_logo_url, cl.brand_color
		FROM clients cl JOIN customer_users cu ON cu.client_id = cl.id
		WHERE cu.user_id = ? AND cl.tenant_id = ? LIMIT 1`)
	if err != nil {
		return b
	}
	if err := db.QueryRowContext(ctx, q, userID, tenantID).Scan(&name, &logo, &color); err != nil {
		return b
	}
	if name.Valid && name.String != "" {
		b.Name = name.String
	}
	if logo.Valid && logo.String != "" {
		b.Logo = logo.String
	}
	if color.Valid && color.String != "" {
		b.Color = color.String
	}
	return b
}
