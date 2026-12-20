package addressbook

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Service owns the address book invariants: tenant scoping, one default per
// party, active-entry de-duplication, tag normalization and the usage ledger
// whose counters move in the same transaction as the event insert.
type Service struct {
	db *sql.DB
}

func NewService(db *sql.DB) *Service { return &Service{db: db} }

// entryColumns is the canonical select list; scanEntry mirrors its order.
const entryColumns = `e.id, e.tenant_id, e.party_type, e.customer_id, e.facility_id,
	e.label, e.contact_name, e.contact_phone, e.contact_email,
	e.address_line1, e.address_line2, e.city, e.state, e.pincode, e.country,
	e.latitude, e.longitude, e.is_default, e.is_active, e.usage_count,
	e.last_used_at, e.created_at, e.updated_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanEntry(sc rowScanner) (Entry, error) {
	var (
		e                      Entry
		party                  string
		customerID, facilityID sql.NullString
		lat, lng               sql.NullFloat64
		isDefault, isActive    int64
		lastUsed, created, upd sql.NullString
	)
	err := sc.Scan(&e.ID, &e.TenantID, &party, &customerID, &facilityID,
		&e.Label, &e.ContactName, &e.ContactPhone, &e.ContactEmail,
		&e.AddressLine1, &e.AddressLine2, &e.City, &e.State, &e.Pincode, &e.Country,
		&lat, &lng, &isDefault, &isActive, &e.UsageCount,
		&lastUsed, &created, &upd)
	if err != nil {
		return Entry{}, err
	}
	e.PartyType = PartyType(party)
	e.CustomerID = customerID.String
	e.FacilityID = facilityID.String
	if lat.Valid {
		v := lat.Float64
		e.Latitude = &v
	}
	if lng.Valid {
		v := lng.Float64
		e.Longitude = &v
	}

	e.IsDefault = isDefault == 1
	e.IsActive = isActive == 1
	e.LastUsedAt = parseDBTime(lastUsed)
	if t := parseDBTime(created); t != nil {
		e.CreatedAt = *t
	}
	if t := parseDBTime(upd); t != nil {
		e.UpdatedAt = *t
	}
	return e, nil
}

func requireTenant(tenantID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return ErrTenantRequired
	}
	return nil
}

func nowDB() string { return time.Now().UTC().Format("2006-01-02 15:04:05") }

func parseDBTime(ns sql.NullString) *time.Time {
	if !ns.Valid || strings.TrimSpace(ns.String) == "" {
		return nil
	}
	s := strings.TrimSpace(ns.String)
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// Create inserts an entry, unless an active entry with the same party and
// address already exists (then that row is returned). The default flag is
// enforced transactionally.
func (s *Service) Create(ctx context.Context, tenantID string, in EntryInput) (*Entry, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if err := in.NormalizeAndValidate(); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := checkPartyRefs(ctx, tx, tenantID, in.CustomerID, in.FacilityID); err != nil {
		return nil, err
	}

	var existingID string
	if in.AddressLine1 != "" || in.ContactPhone != "" || in.ContactEmail != "" {
		err = tx.QueryRowContext(ctx, `SELECT id FROM address_book_entries
			WHERE tenant_id = $1 AND party_type = $2
			  AND COALESCE(customer_id, '') = $3 AND COALESCE(facility_id, '') = $4
			  AND lower(address_line1) = $5 AND lower(city) = $6 AND pincode = $7
			  AND is_active = 1
			LIMIT 1`,
			tenantID, string(in.PartyType), in.CustomerID, in.FacilityID,
			strings.ToLower(in.AddressLine1), strings.ToLower(in.City), in.Pincode).Scan(&existingID)
		switch {
		case err == nil:
			_ = tx.Rollback()
			return s.Get(ctx, tenantID, existingID)
		case err != sql.ErrNoRows:
			return nil, fmt.Errorf("address book dedupe: %w", err)
		}
	}

	if in.IsDefault {
		if err := clearDefaults(ctx, tx, tenantID, in.CustomerID, in.FacilityID, ""); err != nil {
			return nil, err
		}
	}

	id := "abe_" + uuid.NewString()
	now := nowDB()
	_, err = tx.ExecContext(ctx, `INSERT INTO address_book_entries
		(id, tenant_id, party_type, customer_id, facility_id, label, contact_name,
		 contact_phone, contact_email, address_line1, address_line2, city, state,
		 pincode, country, latitude, longitude, is_default, is_active, usage_count,
		 created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,1,0,$19,$19)`,
		id, tenantID, string(in.PartyType), nilIfEmpty(in.CustomerID), nilIfEmpty(in.FacilityID),
		in.Label, in.ContactName, in.ContactPhone, in.ContactEmail,
		in.AddressLine1, in.AddressLine2, in.City, in.State, in.Pincode, in.Country,
		in.Latitude, in.Longitude, boolInt(in.IsDefault), now)
	if err != nil {
		return nil, fmt.Errorf("create address book entry: %w", err)
	}
	if err := replaceTags(ctx, tx, id, in.Tags); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, id)
}

// Get returns a tenant-scoped entry with its tags; ErrNotFound otherwise.
func (s *Service) Get(ctx context.Context, tenantID, id string) (*Entry, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+entryColumns+`
		FROM address_book_entries e WHERE e.id = $1 AND e.tenant_id = $2`, id, tenantID)
	e, err := scanEntry(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.attachTags(ctx, []*Entry{&e}); err != nil {
		return nil, err
	}
	return &e, nil
}

// List searches the directory. Total is the unpaginated count.
func (s *Service) List(ctx context.Context, tenantID string, f ListFilter) ([]Entry, int, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	where := []string{"e.tenant_id = $1"}
	args := []any{tenantID}
	add := func(cond string, val any) {
		args = append(args, val)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if !f.IncludeArchived {
		where = append(where, "e.is_active = 1")
	}
	if f.PartyType != "" {
		add("e.party_type = $%d", string(f.PartyType))
	}
	if f.CustomerID != "" {
		add("e.customer_id = $%d", f.CustomerID)
	}
	if f.FacilityID != "" {
		add("e.facility_id = $%d", f.FacilityID)
	}
	if f.Tag != "" {
		add("EXISTS (SELECT 1 FROM address_book_tags t WHERE t.entry_id = e.id AND t.tag = $%d)", strings.ToLower(strings.TrimSpace(f.Tag)))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		pattern := "%" + strings.ToLower(q) + "%"
		args = append(args, pattern)
		n := len(args)
		where = append(where, fmt.Sprintf(`(lower(e.label) LIKE $%d OR lower(e.contact_name) LIKE $%d
			OR lower(e.contact_phone) LIKE $%d OR lower(e.address_line1) LIKE $%d
			OR lower(e.city) LIKE $%d OR lower(e.pincode) LIKE $%d)`, n, n, n, n, n, n))
	}
	clause := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM address_book_entries e WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count address book entries: %w", err)
	}

	args = append(args, limit, f.Offset)
	rows, err := s.db.QueryContext(ctx, `SELECT `+entryColumns+`
		FROM address_book_entries e WHERE `+clause+`
		ORDER BY e.is_active DESC, e.usage_count DESC, lower(e.label), e.created_at DESC
		LIMIT $`+fmt.Sprint(len(args)-1)+` OFFSET $`+fmt.Sprint(len(args)), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list address book entries: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := s.attachTags(ctx, entryPtrs(out)); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// Update edits the mutable fields of an existing entry. The party and its
// customer/facility reference are immutable; tags are replaced when supplied.
func (s *Service) Update(ctx context.Context, tenantID, id string, in EntryInput) (*Entry, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	existing, err := s.Get(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	in.PartyType = existing.PartyType
	in.CustomerID = existing.CustomerID
	in.FacilityID = existing.FacilityID
	if err := in.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	if in.IsDefault && !existing.IsActive {
		return nil, fmt.Errorf("%w: archived entries cannot be default", ErrValidation)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if in.IsDefault {
		if err := clearDefaults(ctx, tx, tenantID, in.CustomerID, in.FacilityID, id); err != nil {
			return nil, err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE address_book_entries SET
		label = $3, contact_name = $4, contact_phone = $5, contact_email = $6,
		address_line1 = $7, address_line2 = $8, city = $9, state = $10,
		pincode = $11, country = $12, latitude = $13, longitude = $14,
		is_default = $15, updated_at = $16
		WHERE id = $1 AND tenant_id = $2`,
		id, tenantID, in.Label, in.ContactName, in.ContactPhone, in.ContactEmail,
		in.AddressLine1, in.AddressLine2, in.City, in.State, in.Pincode, in.Country,
		in.Latitude, in.Longitude, boolInt(in.IsDefault), nowDB())
	if err != nil {
		return nil, fmt.Errorf("update address book entry: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	if err := replaceTags(ctx, tx, id, in.Tags); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, id)
}

// Archive soft-deletes: the row stays for the usage ledger, but it leaves the
// directory and loses its default flag.
func (s *Service) Archive(ctx context.Context, tenantID, id string) error {
	if err := requireTenant(tenantID); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE address_book_entries
		SET is_active = 0, is_default = 0, updated_at = $3
		WHERE id = $1 AND tenant_id = $2`, id, tenantID, nowDB())
	if err != nil {
		return fmt.Errorf("archive address book entry: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTags replaces an entry's tags.
func (s *Service) SetTags(ctx context.Context, tenantID, id string, tags []string) error {
	if err := requireTenant(tenantID); err != nil {
		return err
	}
	normalized, err := NormalizeTags(tags)
	if err != nil {
		return err
	}
	if _, err := s.Get(ctx, tenantID, id); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := replaceTags(ctx, tx, id, normalized); err != nil {
		return err
	}
	return tx.Commit()
}

// ListTags returns every tag used in the tenant, for the filter dropdown.
func (s *Service) ListTags(ctx context.Context, tenantID string) ([]string, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.tag
		FROM address_book_tags t
		JOIN address_book_entries e ON e.id = t.entry_id
		WHERE e.tenant_id = $1 ORDER BY t.tag`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		out = append(out, tag)
	}
	return out, rows.Err()
}

// RecordUsage appends a ledger event and bumps the entry counters in one
// transaction: a failed event insert must never leave usage_count advanced.
func (s *Service) RecordUsage(ctx context.Context, tenantID, entryID string, ev UsageEvent) (*Entry, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(entryID) == "" {
		return nil, ErrNotFound
	}
	if err := ev.NormalizeAndValidate(); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var one int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM address_book_entries
		WHERE id = $1 AND tenant_id = $2 AND is_active = 1`, entryID, tenantID).Scan(&one)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	usedAt := ev.UsedAt.UTC().Format("2006-01-02 15:04:05")
	_, err = tx.ExecContext(ctx, `INSERT INTO address_book_usage_events
		(id, tenant_id, entry_id, context_type, context_id, role, user_id, used_at, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8)`,
		"abue_"+uuid.NewString(), tenantID, entryID, ev.ContextType,
		nilIfEmpty(ev.ContextID), ev.Role, nilIfEmpty(ev.UserID), usedAt)
	if err != nil {
		return nil, fmt.Errorf("record address book usage: %w", err)
	}
	_, err = tx.ExecContext(ctx, `UPDATE address_book_entries
		SET usage_count = usage_count + 1, last_used_at = $3, updated_at = $3
		WHERE id = $1 AND tenant_id = $2`, entryID, tenantID, usedAt)
	if err != nil {
		return nil, fmt.Errorf("bump address book usage: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(ctx, tenantID, entryID)
}

// MostUsed ranks active entries by ledger usage.
func (s *Service) MostUsed(ctx context.Context, tenantID string, limit int) ([]Entry, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	return s.queryEntries(ctx, `SELECT `+entryColumns+`
		FROM address_book_entries e
		WHERE e.tenant_id = $1 AND e.is_active = 1
		ORDER BY e.usage_count DESC,
			CASE WHEN e.last_used_at IS NULL THEN 1 ELSE 0 END,
			e.last_used_at DESC, lower(e.label)
		LIMIT $2`, tenantID, limit)
}

// CustomerUsage aggregates active customer entries per customer.
func (s *Service) CustomerUsage(ctx context.Context, tenantID string) ([]CustomerUsage, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.customer_id, COALESCE(c.name, ''),
			COUNT(*), COALESCE(SUM(e.usage_count), 0), MAX(e.last_used_at)
		FROM address_book_entries e
		LEFT JOIN customers c ON c.id = e.customer_id AND c.tenant_id = e.tenant_id
		WHERE e.tenant_id = $1 AND e.party_type = 'customer' AND e.is_active = 1
		GROUP BY e.customer_id, c.name
		ORDER BY SUM(e.usage_count) DESC, COUNT(*) DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CustomerUsage
	for rows.Next() {
		var (
			u                        CustomerUsage
			customerID, customerName sql.NullString
			lastUsed                 sql.NullString
		)
		if err := rows.Scan(&customerID, &customerName, &u.EntryCount, &u.UsageCount, &lastUsed); err != nil {
			return nil, err
		}
		u.CustomerID = customerID.String
		u.CustomerName = customerName.String
		u.LastUsedAt = parseDBTime(lastUsed)
		out = append(out, u)
	}
	return out, rows.Err()
}

// Dormant lists active entries never used, or not used since the cutoff.
func (s *Service) Dormant(ctx context.Context, tenantID string, before time.Time, limit int) ([]Entry, error) {
	if err := requireTenant(tenantID); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return s.queryEntries(ctx, `SELECT `+entryColumns+`
		FROM address_book_entries e
		WHERE e.tenant_id = $1 AND e.is_active = 1
		  AND (e.usage_count = 0 OR e.last_used_at IS NULL OR e.last_used_at < $2)
		ORDER BY CASE WHEN e.last_used_at IS NULL THEN 0 ELSE 1 END,
			e.last_used_at ASC, lower(e.label)
		LIMIT $3`, tenantID, before.UTC().Format("2006-01-02 15:04:05"), limit)
}

// Summary is the analytics header; dormant uses the same cutoff as Dormant.
func (s *Service) Summary(ctx context.Context, tenantID string, dormantBefore time.Time) (Summary, error) {
	if err := requireTenant(tenantID); err != nil {
		return Summary{}, err
	}
	var out Summary
	var active, archived sql.NullInt64
	var usage sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT
			SUM(CASE WHEN is_active = 1 THEN 1 ELSE 0 END),
			SUM(CASE WHEN is_active = 0 THEN 1 ELSE 0 END),
			COALESCE(SUM(usage_count), 0),
			COALESCE(SUM(CASE WHEN is_active = 1 AND (usage_count = 0 OR last_used_at IS NULL OR last_used_at < $2) THEN 1 ELSE 0 END), 0)
		FROM address_book_entries WHERE tenant_id = $1`,
		tenantID, dormantBefore.UTC().Format("2006-01-02 15:04:05")).Scan(&active, &archived, &usage, &out.DormantEntries)
	if err != nil {
		return Summary{}, err
	}
	out.ActiveEntries = int(active.Int64)
	out.ArchivedEntries = int(archived.Int64)
	out.TotalUsage = usage.Int64
	tags, err := s.ListTags(ctx, tenantID)
	if err != nil {
		return Summary{}, err
	}
	out.TagCount = len(tags)
	return out, nil
}

// Parties lists the tenant's customers and facilities for the entry form.
func (s *Service) Parties(ctx context.Context, tenantID string) (Parties, error) {
	if err := requireTenant(tenantID); err != nil {
		return Parties{}, err
	}
	var out Parties
	var err error
	if out.Customers, err = s.partyOptions(ctx, `SELECT id, name FROM customers WHERE tenant_id = $1 ORDER BY name LIMIT 500`, tenantID); err != nil {
		return Parties{}, err
	}
	if out.Facilities, err = s.partyOptions(ctx, `SELECT id, name FROM facilities WHERE tenant_id = $1 ORDER BY name LIMIT 500`, tenantID); err != nil {
		return Parties{}, err
	}
	return out, nil
}

func (s *Service) partyOptions(ctx context.Context, query, tenantID string) ([]PartyOption, error) {
	rows, err := s.db.QueryContext(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PartyOption
	for rows.Next() {
		var o PartyOption
		if err := rows.Scan(&o.ID, &o.Name); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Service) queryEntries(ctx context.Context, query string, args ...any) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.attachTags(ctx, entryPtrs(out)); err != nil {
		return nil, err
	}
	return out, nil
}

func entryPtrs(entries []Entry) []*Entry {
	out := make([]*Entry, len(entries))
	for i := range entries {
		out[i] = &entries[i]
	}
	return out
}

func (s *Service) attachTags(ctx context.Context, entries []*Entry) error {
	if len(entries) == 0 {
		return nil
	}
	placeholders := make([]string, len(entries))
	args := make([]any, len(entries))
	for i, e := range entries {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = e.ID
	}
	rows, err := s.db.QueryContext(ctx, `SELECT entry_id, tag FROM address_book_tags
		WHERE entry_id IN (`+strings.Join(placeholders, ",")+`) ORDER BY tag`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	byID := make(map[string]*Entry, len(entries))
	for _, e := range entries {
		byID[e.ID] = e
	}
	for rows.Next() {
		var entryID, tag string
		if err := rows.Scan(&entryID, &tag); err != nil {
			return err
		}
		if e := byID[entryID]; e != nil {
			e.Tags = append(e.Tags, tag)
		}
	}
	return rows.Err()
}

func checkPartyRefs(ctx context.Context, tx *sql.Tx, tenantID, customerID, facilityID string) error {
	if customerID != "" {
		if err := checkRef(ctx, tx, "customers", customerID, tenantID); err != nil {
			return err
		}
	}
	if facilityID != "" {
		if err := checkRef(ctx, tx, "facilities", facilityID, tenantID); err != nil {
			return err
		}
	}
	return nil
}

func checkRef(ctx context.Context, tx *sql.Tx, table, id, tenantID string) error {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM `+table+` WHERE id = $1 AND tenant_id = $2`, id, tenantID).Scan(&one)
	if err == sql.ErrNoRows {
		return fmt.Errorf("%w: %s %q", ErrNotFound, strings.TrimSuffix(table, "s"), id)
	}
	return err
}

// clearDefaults keeps the partial unique indexes (one default per customer,
// one per facility) satisfied by demoting the previous default first.
func clearDefaults(ctx context.Context, tx *sql.Tx, tenantID, customerID, facilityID, excludeID string) error {
	now := nowDB()
	if customerID != "" {
		q := `UPDATE address_book_entries SET is_default = 0, updated_at = $3
			WHERE tenant_id = $1 AND customer_id = $2 AND is_default = 1`
		args := []any{tenantID, customerID, now}
		if excludeID != "" {
			q += ` AND id != $4`
			args = append(args, excludeID)
		}
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	if facilityID != "" {
		q := `UPDATE address_book_entries SET is_default = 0, updated_at = $3
			WHERE tenant_id = $1 AND facility_id = $2 AND is_default = 1`
		args := []any{tenantID, facilityID, now}
		if excludeID != "" {
			q += ` AND id != $4`
			args = append(args, excludeID)
		}
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	return nil
}

func replaceTags(ctx context.Context, tx *sql.Tx, entryID string, tags []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM address_book_tags WHERE entry_id = $1`, entryID); err != nil {
		return err
	}
	now := nowDB()
	for _, tag := range tags {
		if _, err := tx.ExecContext(ctx, `INSERT INTO address_book_tags (entry_id, tag, created_at)
			VALUES ($1, $2, $3)`, entryID, tag, now); err != nil {
			return err
		}
	}
	return nil
}
