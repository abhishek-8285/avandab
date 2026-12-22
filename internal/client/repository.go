package client

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	appdb "transport-app/internal/database"
)

// Repository is the tenant-scoped persistence for the client hierarchy.
type Repository struct {
	db *sql.DB
}

// NewRepository builds a repository over the application database.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

const clientColumns = `id, tenant_id, code, name, billing_name, billing_email,
	billing_address, gstin, billing_cycle, credit_limit, contract_valid_from,
	contract_valid_to, brand_name, brand_logo_url, brand_color, status,
	created_at, updated_at`

func rebind(query string) (string, error) { return appdb.Rebind(query) }

func scanClient(sc interface{ Scan(...any) error }) (*Client, error) {
	var c Client
	var validFrom, validTo sql.NullTime
	err := sc.Scan(
		&c.ID, &c.TenantID, &c.Code, &c.Name,
		&c.BillingProfile.Name, &c.BillingProfile.Email, &c.BillingProfile.Address,
		&c.BillingProfile.GSTIN, &c.BillingProfile.BillingCycle, &c.BillingProfile.CreditLimit,
		&validFrom, &validTo,
		&c.Branding.Name, &c.Branding.LogoURL, &c.Branding.Color,
		&c.Status, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if validFrom.Valid {
		c.ContractTerms.ValidFrom = &validFrom.Time
	}
	if validTo.Valid {
		c.ContractTerms.ValidTo = &validTo.Time
	}
	return &c, nil
}

// List returns the tenant's clients plus the unpaged total.
func (r *Repository) List(ctx context.Context, tenantID string, f Filter) ([]Client, int, error) {
	if r == nil || r.db == nil {
		return []Client{}, 0, nil
	}
	where := "tenant_id = ?"
	args := []any{tenantID}
	if f.Status != "" {
		where += " AND status = ?"
		args = append(args, f.Status)
	}
	if f.Search != "" {
		where += " AND (lower(name) LIKE '%' || lower(?) || '%' OR lower(code) LIKE '%' || lower(?) || '%')"
		args = append(args, f.Search, f.Search)
	}

	countQ, err := rebind("SELECT COUNT(*) FROM clients WHERE " + where)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := r.db.QueryRowContext(ctx, countQ, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	dataQ, err := rebind("SELECT " + clientColumns + " FROM clients WHERE " + where + " ORDER BY name LIMIT ? OFFSET ?")
	if err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, dataQ, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	out := []Client{}
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *c)
	}
	return out, total, rows.Err()
}

// Get returns one tenant-owned client or ErrNotFound.
func (r *Repository) Get(ctx context.Context, tenantID, id string) (*Client, error) {
	if r == nil || r.db == nil {
		return nil, ErrNotFound
	}
	q, err := rebind("SELECT " + clientColumns + " FROM clients WHERE tenant_id = ? AND id = ?")
	if err != nil {
		return nil, err
	}
	c, err := scanClient(r.db.QueryRowContext(ctx, q, tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// Create inserts a client for the tenant and returns the stored row.
func (r *Repository) Create(ctx context.Context, tenantID string, in CreateClientInput) (*Client, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}
	if r == nil || r.db == nil {
		return nil, ErrNotFound
	}
	id := uuid.NewString()
	now := time.Now().UTC()
	q, err := rebind(`INSERT INTO clients (
		id, tenant_id, code, name, billing_name, billing_email, billing_address,
		gstin, billing_cycle, credit_limit, contract_valid_from, contract_valid_to,
		brand_name, brand_logo_url, brand_color, status, created_at, updated_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	if _, err := r.db.ExecContext(ctx, q,
		id, tenantID, in.Code, in.Name, in.BillingName, in.BillingEmail, in.BillingAddress,
		in.GSTIN, in.BillingCycle, in.CreditLimit, in.ContractValidFrom, in.ContractValidTo,
		in.BrandName, in.BrandLogoURL, in.BrandColor, in.Status, now, now,
	); err != nil {
		return nil, err
	}
	return r.Get(ctx, tenantID, id)
}

// ListContacts returns a client's contacts, tenant-scoped.
func (r *Repository) ListContacts(ctx context.Context, tenantID, clientID string) ([]Contact, error) {
	if r == nil || r.db == nil {
		return []Contact{}, nil
	}
	q, err := rebind(`SELECT id, client_id, name, email, phone, role, user_id, created_at
		FROM client_contacts WHERE tenant_id = ? AND client_id = ? ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, q, tenantID, clientID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Contact{}
	for rows.Next() {
		var c Contact
		var userID sql.NullString
		if err := rows.Scan(&c.ID, &c.ClientID, &c.Name, &c.Email, &c.Phone, &c.Role, &userID, &c.CreatedAt); err != nil {
			return nil, err
		}
		if userID.Valid {
			c.UserID = &userID.String
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AddContact inserts a contact after verifying the client belongs to tenant.
func (r *Repository) AddContact(ctx context.Context, tenantID, clientID string, in CreateContactInput) (*Contact, error) {
	if _, err := r.Get(ctx, tenantID, clientID); err != nil {
		return nil, err
	}
	id := uuid.NewString()
	now := time.Now().UTC()
	var userID any
	if strings.TrimSpace(in.UserID) != "" {
		userID = strings.TrimSpace(in.UserID)
	}
	q, err := rebind(`INSERT INTO client_contacts (id, tenant_id, client_id, name, email, phone, role, user_id, created_at)
		VALUES (?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	if _, err := r.db.ExecContext(ctx, q, id, tenantID, clientID, in.Name, in.Email, in.Phone, in.Role, userID, now); err != nil {
		return nil, err
	}
	return &Contact{ID: id, ClientID: clientID, Name: in.Name, Email: in.Email, Phone: in.Phone, Role: in.Role, UserID: in.UserIDOrNil(), CreatedAt: now}, nil
}

// UserIDOrNil normalizes the optional portal link.
func (in CreateContactInput) UserIDOrNil() *string {
	u := strings.TrimSpace(in.UserID)
	if u == "" {
		return nil
	}
	return &u
}

// ListContracts returns a client's agreements, tenant-scoped.
func (r *Repository) ListContracts(ctx context.Context, tenantID, clientID string) ([]Contract, error) {
	if r == nil || r.db == nil {
		return []Contract{}, nil
	}
	q, err := rebind(`SELECT id, client_id, agreement_number, name, valid_from, valid_to,
		rate_card_id, status, notes, created_at, updated_at
		FROM client_contracts WHERE tenant_id = ? AND client_id = ? ORDER BY valid_from DESC`)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, q, tenantID, clientID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Contract{}
	for rows.Next() {
		var c Contract
		var validTo sql.NullTime
		var rateCard sql.NullString
		if err := rows.Scan(&c.ID, &c.ClientID, &c.AgreementNumber, &c.Name, &c.ValidFrom, &validTo,
			&rateCard, &c.Status, &c.Notes, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		if validTo.Valid {
			c.ValidTo = &validTo.Time
		}
		if rateCard.Valid {
			c.RateCardID = &rateCard.String
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// AddContract creates an agreement for a tenant-owned client.
func (r *Repository) AddContract(ctx context.Context, tenantID, clientID string, in CreateContractInput) (*Contract, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}
	if _, err := r.Get(ctx, tenantID, clientID); err != nil {
		return nil, err
	}
	id := uuid.NewString()
	now := time.Now().UTC()
	q, err := rebind(`INSERT INTO client_contracts (
		id, tenant_id, client_id, agreement_number, name, valid_from, valid_to,
		rate_card_id, status, notes, created_at, updated_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, err
	}
	if _, err := r.db.ExecContext(ctx, q, id, tenantID, clientID, in.AgreementNumber, in.Name,
		in.ValidFrom, in.ValidTo, in.RateCardID, ContractActive, in.Notes, now, now); err != nil {
		return nil, err
	}
	return &Contract{ID: id, ClientID: clientID, AgreementNumber: in.AgreementNumber, Name: in.Name,
		ValidFrom: in.ValidFrom, ValidTo: in.ValidTo, RateCardID: in.RateCardID,
		Status: ContractActive, Notes: in.Notes, CreatedAt: now, UpdatedAt: now}, nil
}

// HasAnyContract reports whether the client has agreements at all.
func (r *Repository) HasAnyContract(ctx context.Context, tenantID, clientID string) (bool, error) {
	return r.contractCount(ctx, tenantID, clientID, "", nil)
}

// HasValidContract reports whether an active agreement covers at.
func (r *Repository) HasValidContract(ctx context.Context, tenantID, clientID string, at time.Time) (bool, error) {
	return r.contractCount(ctx, tenantID, clientID,
		" AND valid_from <= ? AND (valid_to IS NULL OR valid_to >= ?)", []any{at, at})
}

func (r *Repository) contractCount(ctx context.Context, tenantID, clientID, extra string, args []any) (bool, error) {
	if r == nil || r.db == nil {
		return false, nil
	}
	q, err := rebind(`SELECT COUNT(*) FROM client_contracts
		WHERE tenant_id = ? AND client_id = ? AND status = 'active'` + extra)
	if err != nil {
		return false, err
	}
	full := append([]any{tenantID, clientID}, args...)
	var n int
	if err := r.db.QueryRowContext(ctx, q, full...).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// BrandForUser resolves the white-label brand of the client a portal user is
// pinned to. ok is false when the user has no client link.
func (r *Repository) BrandForUser(ctx context.Context, tenantID, userID string) (Branding, bool, error) {
	if r == nil || r.db == nil || userID == "" {
		return Branding{}, false, nil
	}
	q, err := rebind(`SELECT cl.brand_name, cl.brand_logo_url, cl.brand_color
		FROM clients cl JOIN customer_users cu ON cu.client_id = cl.id
		WHERE cu.user_id = ? AND cl.tenant_id = ? LIMIT 1`)
	if err != nil {
		return Branding{}, false, err
	}
	var b Branding
	if err := r.db.QueryRowContext(ctx, q, userID, tenantID).Scan(&b.Name, &b.LogoURL, &b.Color); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Branding{}, false, nil
		}
		return Branding{}, false, err
	}
	return b, true, nil
}

// LinkPortalUser pins an existing customer_users row to a client. The row's
// customer must belong to the same tenant as the client.
func (r *Repository) LinkPortalUser(ctx context.Context, tenantID, clientID, userID string) error {
	if _, err := r.Get(ctx, tenantID, clientID); err != nil {
		return err
	}
	q, err := rebind(`UPDATE customer_users SET client_id = ?
		WHERE user_id = ? AND customer_id IN (SELECT id FROM customers WHERE tenant_id = ?)`)
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, q, clientID, userID, tenantID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Margin groups revenue (booking price) and cost (driver expenses on the
// booking's trips) by client and lane. Dates are optional YYYY-MM-DD bounds on
// booking creation.
func (r *Repository) Margin(ctx context.Context, tenantID string, f MarginFilter) ([]MarginRow, error) {
	if r == nil || r.db == nil {
		return []MarginRow{}, nil
	}
	conds := []string{"b.tenant_id = ?", "b.client_id IS NOT NULL", "b.client_id <> ''"}
	// The cost subquery's tenant placeholder appears first in the SQL text.
	args := []any{tenantID, tenantID}
	if f.ClientID != "" {
		conds = append(conds, "b.client_id = ?")
		args = append(args, f.ClientID)
	}
	if f.From != "" {
		conds = append(conds, "date(b.created_at) >= date(?)")
		args = append(args, f.From)
	}
	if f.To != "" {
		conds = append(conds, "date(b.created_at) <= date(?)")
		args = append(args, f.To)
	}
	q := `SELECT b.client_id, COALESCE(cl.name,''),
			COALESCE(rc.source,'') || ' -> ' || COALESCE(rc.destination,''),
			COUNT(DISTINCT b.id), COALESCE(SUM(b.price),0), COALESCE(SUM(exp.cost),0)
		FROM bookings b
		LEFT JOIN clients cl ON cl.id = b.client_id AND cl.tenant_id = b.tenant_id
		LEFT JOIN routes rc ON rc.id = b.route_id
		LEFT JOIN (
			SELECT t.booking_id, SUM(de.amount) AS cost
			FROM trips t JOIN driver_expenses de ON de.trip_id = t.id
			WHERE t.tenant_id = ? GROUP BY t.booking_id
		) exp ON exp.booking_id = b.id
		WHERE ` + strings.Join(conds, " AND ") + `
		GROUP BY b.client_id, cl.name, rc.source, rc.destination
		ORDER BY (COALESCE(SUM(b.price),0) - COALESCE(SUM(exp.cost),0)) DESC`
	q, err := rebind(q)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []MarginRow{}
	for rows.Next() {
		var m MarginRow
		if err := rows.Scan(&m.ClientID, &m.ClientName, &m.Lane, &m.Bookings, &m.Revenue, &m.Cost); err != nil {
			return nil, err
		}
		m.Margin = m.Revenue - m.Cost
		out = append(out, m)
	}
	return out, rows.Err()
}

// BookingsForClient lists a client's bookings for the internal detail page.
func (r *Repository) BookingsForClient(ctx context.Context, tenantID, clientID string, limit, offset int) ([]BookingRow, int, error) {
	if r == nil || r.db == nil {
		return []BookingRow{}, 0, nil
	}
	if limit <= 0 {
		limit = 50
	}
	countQ, err := rebind(`SELECT COUNT(*) FROM bookings WHERE tenant_id = ? AND client_id = ?`)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := r.db.QueryRowContext(ctx, countQ, tenantID, clientID).Scan(&total); err != nil {
		return nil, 0, err
	}
	q, err := rebind(`SELECT b.id, b.booking_number, b.customer_id, b.route_id,
			COALESCE(rc.source,'') || ' -> ' || COALESCE(rc.destination,''),
			b.pickup_date, b.price, b.status, b.created_at
		FROM bookings b LEFT JOIN routes rc ON rc.id = b.route_id
		WHERE b.tenant_id = ? AND b.client_id = ?
		ORDER BY b.created_at DESC LIMIT ? OFFSET ?`)
	if err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, q, tenantID, clientID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []BookingRow{}
	for rows.Next() {
		var b BookingRow
		if err := rows.Scan(&b.ID, &b.BookingNumber, &b.CustomerID, &b.RouteID, &b.Lane,
			&b.PickupDate, &b.Price, &b.Status, &b.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, b)
	}
	return out, total, rows.Err()
}

// InvoicesForClient lists a client's invoices for the internal detail page.
func (r *Repository) InvoicesForClient(ctx context.Context, tenantID, clientID string, limit, offset int) ([]InvoiceRow, int, error) {
	if r == nil || r.db == nil {
		return []InvoiceRow{}, 0, nil
	}
	if limit <= 0 {
		limit = 50
	}
	countQ, err := rebind(`SELECT COUNT(*) FROM invoices WHERE tenant_id = ? AND client_id = ?`)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := r.db.QueryRowContext(ctx, countQ, tenantID, clientID).Scan(&total); err != nil {
		return nil, 0, err
	}
	q, err := rebind(`SELECT id, invoice_number, booking_id, total, payment_status, created_at
		FROM invoices WHERE tenant_id = ? AND client_id = ?
		ORDER BY created_at DESC LIMIT ? OFFSET ?`)
	if err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, q, tenantID, clientID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []InvoiceRow{}
	for rows.Next() {
		var i InvoiceRow
		if err := rows.Scan(&i.ID, &i.InvoiceNumber, &i.BookingID, &i.Total, &i.PaymentStatus, &i.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, i)
	}
	return out, total, rows.Err()
}

// Detail is the client list/detail read model.
type Detail struct {
	Client    Client       `json:"client"`
	Contacts  []Contact    `json:"contacts"`
	Contracts []Contract   `json:"contracts"`
	Bookings  []BookingRow `json:"bookings"`
	Invoices  []InvoiceRow `json:"invoices"`
	Margin    []MarginRow  `json:"margin"`
}

// Detail loads everything the internal client page shows, tenant-scoped.
func (r *Repository) Detail(ctx context.Context, tenantID, clientID string) (*Detail, error) {
	c, err := r.Get(ctx, tenantID, clientID)
	if err != nil {
		return nil, err
	}
	d := &Detail{Client: *c}
	if d.Contacts, err = r.ListContacts(ctx, tenantID, clientID); err != nil {
		return nil, err
	}
	if d.Contracts, err = r.ListContracts(ctx, tenantID, clientID); err != nil {
		return nil, err
	}
	if d.Bookings, _, err = r.BookingsForClient(ctx, tenantID, clientID, 50, 0); err != nil {
		return nil, err
	}
	if d.Invoices, _, err = r.InvoicesForClient(ctx, tenantID, clientID, 50, 0); err != nil {
		return nil, err
	}
	if d.Margin, err = r.Margin(ctx, tenantID, MarginFilter{ClientID: clientID}); err != nil {
		return nil, err
	}
	return d, nil
}
