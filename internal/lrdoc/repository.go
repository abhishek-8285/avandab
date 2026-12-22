package lrdoc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository is the persistence port for the transport document chain.
// Every method is tenant-scoped; callers pass the tenant from context.
type Repository interface {
	NextNumber(ctx context.Context, tenantID, noteType, financialYear, prefix string) (int, error)

	CreateLR(ctx context.Context, lr *LR) error
	GetLR(ctx context.Context, tenantID, id string) (*LR, error)
	ListLRs(ctx context.Context, tenantID string, f Filter) ([]LR, int, error)
	GetLRsByIDs(ctx context.Context, tenantID string, ids []string) ([]LR, error)
	UpdateStatus(ctx context.Context, tenantID string, kind Kind, id, status string) error
	LinkLRTrip(ctx context.Context, tenantID, lrID, tripID, userID string) error
	ListLRTrips(ctx context.Context, tenantID, lrID string) ([]string, error)

	CreateHireSlip(ctx context.Context, h *HireSlip) error
	GetHireSlip(ctx context.Context, tenantID, id string) (*HireSlip, error)
	ListHireSlips(ctx context.Context, tenantID string, f Filter) ([]HireSlip, int, error)

	CreateLoadingChallan(ctx context.Context, c *LoadingChallan, lrIDs []string) error
	GetLoadingChallan(ctx context.Context, tenantID, id string) (*LoadingChallan, error)
	ListLoadingChallans(ctx context.Context, tenantID string, f Filter) ([]LoadingChallan, int, error)
	HandoverChallan(ctx context.Context, tenantID, id, handedOverTo, receivedBy string) (*LoadingChallan, error)
	DetachChallanLRs(ctx context.Context, tenantID, challanID string) error

	CreateArrival(ctx context.Context, a *LorryArrival) error
	GetArrival(ctx context.Context, tenantID, id string) (*LorryArrival, error)
	ListArrivals(ctx context.Context, tenantID string, f Filter) ([]LorryArrival, int, error)

	BookingSnapshot(ctx context.Context, tenantID, bookingID string) (*BookingSnapshot, error)
	OpenYardVisitForTrip(ctx context.Context, tenantID, tripID string) (*YardVisitSnapshot, error)
	RelatedExists(ctx context.Context, tenantID, entity, id string) (bool, error)
}

// SQLRepository implements Repository for SQLite and PostgreSQL.
type SQLRepository struct {
	db *sql.DB
}

// NewSQLRepository builds a SQL-backed repository.
func NewSQLRepository(db *sql.DB) *SQLRepository { return &SQLRepository{db: db} }

func nullStr(p *string) any {
	if p == nil || *p == "" {
		return nil
	}
	return *p
}

func ptrStr(ns sql.NullString) *string {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	s := ns.String
	return &s
}

func normLimit(f Filter) Filter {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	return f
}

// NextNumber atomically allocates the next number for a document series.
// note_sequences PK is (financial_year, tenant_id, note_type) so each
// document type has an independent series per tenant and year.
func (r *SQLRepository) NextNumber(ctx context.Context, tenantID, noteType, financialYear, prefix string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO note_sequences (financial_year, tenant_id, note_type, last_number, prefix)
		VALUES ($1, $2, $3, 1, $4)
		ON CONFLICT (financial_year, tenant_id, note_type)
		DO UPDATE SET last_number = note_sequences.last_number + 1
		RETURNING last_number`,
		financialYear, tenantID, noteType, prefix).Scan(&n)
	return n, err
}

const lrColumns = `l.id, l.tenant_id, l.lr_number, l.booking_id, l.loading_challan_id,
	l.consignor_name, l.consignor_gstin, l.consignor_address,
	l.consignee_name, l.consignee_gstin, l.consignee_address,
	l.material_code, l.material_description, l.packages, l.weight_kg, l.declared_value,
	l.freight_amount, l.freight_paid_by, l.eway_bill_number, l.invoice_number,
	l.vehicle_id, l.driver_id, l.status, l.remarks, l.created_by, l.created_at, l.updated_at`

func scanLR(row interface{ Scan(...any) error }) (*LR, error) {
	var l LR
	var bookingID, challanID, vehicleID, driverID sql.NullString
	if err := row.Scan(
		&l.ID, &l.TenantID, &l.LRNumber, &bookingID, &challanID,
		&l.ConsignorName, &l.ConsignorGSTIN, &l.ConsignorAddress,
		&l.ConsigneeName, &l.ConsigneeGSTIN, &l.ConsigneeAddress,
		&l.MaterialCode, &l.MaterialDescription, &l.Packages, &l.WeightKg, &l.DeclaredValue,
		&l.FreightAmount, &l.FreightPaidBy, &l.EWayBillNumber, &l.InvoiceNumber,
		&vehicleID, &driverID, &l.Status, &l.Remarks, &l.CreatedBy, &l.CreatedAt, &l.UpdatedAt,
	); err != nil {
		return nil, err
	}
	l.BookingID = ptrStr(bookingID)
	l.LoadingChallanID = ptrStr(challanID)
	l.VehicleID = ptrStr(vehicleID)
	l.DriverID = ptrStr(driverID)
	return &l, nil
}

func (r *SQLRepository) CreateLR(ctx context.Context, l *LR) error {
	now := time.Now()
	l.CreatedAt, l.UpdatedAt = now, now
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO lrs (
			id, tenant_id, lr_number, booking_id, loading_challan_id,
			consignor_name, consignor_gstin, consignor_address,
			consignee_name, consignee_gstin, consignee_address,
			material_code, material_description, packages, weight_kg, declared_value,
			freight_amount, freight_paid_by, eway_bill_number, invoice_number,
			vehicle_id, driver_id, status, remarks, created_by, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27)`,
		l.ID, l.TenantID, l.LRNumber, nullStr(l.BookingID), nullStr(l.LoadingChallanID),
		l.ConsignorName, l.ConsignorGSTIN, l.ConsignorAddress,
		l.ConsigneeName, l.ConsigneeGSTIN, l.ConsigneeAddress,
		l.MaterialCode, l.MaterialDescription, l.Packages, l.WeightKg, l.DeclaredValue,
		l.FreightAmount, l.FreightPaidBy, l.EWayBillNumber, l.InvoiceNumber,
		nullStr(l.VehicleID), nullStr(l.DriverID), l.Status, l.Remarks, l.CreatedBy, l.CreatedAt, l.UpdatedAt)
	return err
}

func (r *SQLRepository) GetLR(ctx context.Context, tenantID, id string) (*LR, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+lrColumns+` FROM lrs l WHERE l.tenant_id = $1 AND l.id = $2`, tenantID, id)
	l, err := scanLR(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: lr %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	trips, err := r.ListLRTrips(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	l.TripIDs = trips
	return l, nil
}

func (r *SQLRepository) ListLRs(ctx context.Context, tenantID string, f Filter) ([]LR, int, error) {
	f = normLimit(f)
	where := "WHERE l.tenant_id = $1"
	args := []any{tenantID}
	add := func(clause string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(clause, len(args))
	}
	if f.Status != "" {
		add(" AND l.status = $%d", f.Status)
	}
	if f.BookingID != "" {
		add(" AND l.booking_id = $%d", f.BookingID)
	}
	if f.VehicleID != "" {
		add(" AND l.vehicle_id = $%d", f.VehicleID)
	}
	if f.TripID != "" {
		add(" AND EXISTS (SELECT 1 FROM lr_trip_links k WHERE k.lr_id = l.id AND k.trip_id = $%d)", f.TripID)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM lrs l `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, `SELECT `+lrColumns+` FROM lrs l `+where+
		fmt.Sprintf(` ORDER BY l.created_at DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]LR, 0)
	for rows.Next() {
		l, err := scanLR(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *l)
	}
	return out, total, rows.Err()
}

func (r *SQLRepository) GetLRsByIDs(ctx context.Context, tenantID string, ids []string) ([]LR, error) {
	if len(ids) == 0 {
		return []LR{}, nil
	}
	ph := make([]string, len(ids))
	args := []any{tenantID}
	for i, id := range ids {
		ph[i] = fmt.Sprintf("$%d", i+2)
		args = append(args, id)
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+lrColumns+` FROM lrs l WHERE l.tenant_id = $1 AND l.id IN (`+
		strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]LR, 0, len(ids))
	for rows.Next() {
		l, err := scanLR(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

// UpdateStatus moves one document to a new status. Table names come from the
// fixed Kind mapping, never from user input.
func (r *SQLRepository) UpdateStatus(ctx context.Context, tenantID string, kind Kind, id, status string) error {
	res, err := r.db.ExecContext(ctx, fmt.Sprintf(
		`UPDATE %s SET status = $1, updated_at = $2 WHERE tenant_id = $3 AND id = $4`, kind.Table()),
		status, time.Now(), tenantID, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %s %s", ErrNotFound, kind, id)
	}
	return nil
}

func (r *SQLRepository) LinkLRTrip(ctx context.Context, tenantID, lrID, tripID, userID string) error {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO lr_trip_links (tenant_id, lr_id, trip_id, linked_by, linked_at)
		SELECT $1, $2, $3, $4, $5
		WHERE EXISTS (SELECT 1 FROM lrs WHERE tenant_id = $1 AND id = $2)
		  AND EXISTS (SELECT 1 FROM trips WHERE tenant_id = $1 AND id = $3)
		ON CONFLICT (lr_id, trip_id) DO NOTHING`,
		tenantID, lrID, tripID, userID, time.Now())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var exists int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM lr_trip_links WHERE tenant_id = $1 AND lr_id = $2 AND trip_id = $3`,
		tenantID, lrID, tripID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return fmt.Errorf("%w: lr %s or trip %s", ErrNotFound, lrID, tripID)
	}
	return nil // already linked: idempotent
}

func (r *SQLRepository) ListLRTrips(ctx context.Context, tenantID, lrID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT trip_id FROM lr_trip_links WHERE tenant_id = $1 AND lr_id = $2 ORDER BY linked_at`, tenantID, lrID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

const hireColumns = `h.id, h.tenant_id, h.hire_slip_number, h.trip_id, h.vehicle_id,
	h.broker_name, h.broker_gstin, h.broker_contact, h.hire_rate, h.advance_amount,
	h.tds_rate, h.tds_amount, h.balance_amount, h.status, h.remarks, h.created_by, h.created_at, h.updated_at`

func scanHire(row interface{ Scan(...any) error }) (*HireSlip, error) {
	var h HireSlip
	var tripID, vehicleID sql.NullString
	if err := row.Scan(&h.ID, &h.TenantID, &h.HireSlipNumber, &tripID, &vehicleID,
		&h.BrokerName, &h.BrokerGSTIN, &h.BrokerContact, &h.HireRate, &h.AdvanceAmount,
		&h.TDSRate, &h.TDSAmount, &h.BalanceAmount, &h.Status, &h.Remarks, &h.CreatedBy, &h.CreatedAt, &h.UpdatedAt); err != nil {
		return nil, err
	}
	h.TripID, h.VehicleID = ptrStr(tripID), ptrStr(vehicleID)
	return &h, nil
}

func (r *SQLRepository) CreateHireSlip(ctx context.Context, h *HireSlip) error {
	now := time.Now()
	h.CreatedAt, h.UpdatedAt = now, now
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO hire_slips (
			id, tenant_id, hire_slip_number, trip_id, vehicle_id,
			broker_name, broker_gstin, broker_contact, hire_rate, advance_amount,
			tds_rate, tds_amount, balance_amount, status, remarks, created_by, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		h.ID, h.TenantID, h.HireSlipNumber, nullStr(h.TripID), nullStr(h.VehicleID),
		h.BrokerName, h.BrokerGSTIN, h.BrokerContact, h.HireRate, h.AdvanceAmount,
		h.TDSRate, h.TDSAmount, h.BalanceAmount, h.Status, h.Remarks, h.CreatedBy, h.CreatedAt, h.UpdatedAt)
	return err
}

func (r *SQLRepository) GetHireSlip(ctx context.Context, tenantID, id string) (*HireSlip, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+hireColumns+` FROM hire_slips h WHERE h.tenant_id = $1 AND h.id = $2`, tenantID, id)
	h, err := scanHire(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: hire slip %s", ErrNotFound, id)
	}
	return h, err
}

func (r *SQLRepository) ListHireSlips(ctx context.Context, tenantID string, f Filter) ([]HireSlip, int, error) {
	f = normLimit(f)
	where := "WHERE h.tenant_id = $1"
	args := []any{tenantID}
	add := func(clause string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(clause, len(args))
	}
	if f.Status != "" {
		add(" AND h.status = $%d", f.Status)
	}
	if f.TripID != "" {
		add(" AND h.trip_id = $%d", f.TripID)
	}
	if f.VehicleID != "" {
		add(" AND h.vehicle_id = $%d", f.VehicleID)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hire_slips h `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, `SELECT `+hireColumns+` FROM hire_slips h `+where+
		fmt.Sprintf(` ORDER BY h.created_at DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]HireSlip, 0)
	for rows.Next() {
		h, err := scanHire(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *h)
	}
	return out, total, rows.Err()
}

const challanColumns = `c.id, c.tenant_id, c.challan_number, c.trip_id, c.vehicle_id, c.driver_id,
	c.facility_id, c.loaded_at, c.handed_over_at, c.handed_over_to, c.received_by,
	c.total_packages, c.total_weight_kg, c.status, c.remarks, c.created_by, c.created_at, c.updated_at`

func scanChallan(row interface{ Scan(...any) error }) (*LoadingChallan, error) {
	var c LoadingChallan
	var tripID, vehicleID, driverID, facilityID sql.NullString
	var loadedAt, handedOverAt sql.NullTime
	if err := row.Scan(&c.ID, &c.TenantID, &c.ChallanNumber, &tripID, &vehicleID, &driverID,
		&facilityID, &loadedAt, &handedOverAt, &c.HandedOverTo, &c.ReceivedBy,
		&c.TotalPackages, &c.TotalWeightKg, &c.Status, &c.Remarks, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.TripID, c.VehicleID, c.DriverID, c.FacilityID = ptrStr(tripID), ptrStr(vehicleID), ptrStr(driverID), ptrStr(facilityID)
	if loadedAt.Valid {
		c.LoadedAt = &loadedAt.Time
	}
	if handedOverAt.Valid {
		c.HandedOverAt = &handedOverAt.Time
	}
	return &c, nil
}

// CreateLoadingChallan inserts the challan and attaches the LRs in one
// transaction. An LR already on another challan aborts the whole load.
func (r *SQLRepository) CreateLoadingChallan(ctx context.Context, c *LoadingChallan, lrIDs []string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now()
	c.CreatedAt, c.UpdatedAt = now, now
	_, err = tx.ExecContext(ctx, `
		INSERT INTO loading_challans (
			id, tenant_id, challan_number, trip_id, vehicle_id, driver_id, facility_id,
			loaded_at, handed_over_at, handed_over_to, received_by,
			total_packages, total_weight_kg, status, remarks, created_by, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		c.ID, c.TenantID, c.ChallanNumber, nullStr(c.TripID), nullStr(c.VehicleID), nullStr(c.DriverID), nullStr(c.FacilityID),
		c.LoadedAt, c.HandedOverAt, c.HandedOverTo, c.ReceivedBy,
		c.TotalPackages, c.TotalWeightKg, c.Status, c.Remarks, c.CreatedBy, c.CreatedAt, c.UpdatedAt)
	if err != nil {
		return err
	}
	for _, lrID := range lrIDs {
		res, err := tx.ExecContext(ctx, `
			UPDATE lrs SET loading_challan_id = $1,
			       status = CASE WHEN status = 'ISSUED' THEN 'IN_TRANSIT' ELSE status END,
			       updated_at = $2
			WHERE tenant_id = $3 AND id = $4 AND loading_challan_id IS NULL`,
			c.ID, now, c.TenantID, lrID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%w: lr %s is missing or already loaded", ErrConflict, lrID)
		}
	}
	return tx.Commit()
}

func (r *SQLRepository) GetLoadingChallan(ctx context.Context, tenantID, id string) (*LoadingChallan, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+challanColumns+` FROM loading_challans c WHERE c.tenant_id = $1 AND c.id = $2`, tenantID, id)
	c, err := scanChallan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: loading challan %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+lrColumns+` FROM lrs l WHERE l.tenant_id = $1 AND l.loading_challan_id = $2 ORDER BY l.lr_number`, tenantID, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		l, err := scanLR(rows)
		if err != nil {
			return nil, err
		}
		c.LRs = append(c.LRs, *l)
	}
	return c, rows.Err()
}

func (r *SQLRepository) ListLoadingChallans(ctx context.Context, tenantID string, f Filter) ([]LoadingChallan, int, error) {
	f = normLimit(f)
	where := "WHERE c.tenant_id = $1"
	args := []any{tenantID}
	add := func(clause string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(clause, len(args))
	}
	if f.Status != "" {
		add(" AND c.status = $%d", f.Status)
	}
	if f.TripID != "" {
		add(" AND c.trip_id = $%d", f.TripID)
	}
	if f.VehicleID != "" {
		add(" AND c.vehicle_id = $%d", f.VehicleID)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM loading_challans c `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, `SELECT `+challanColumns+` FROM loading_challans c `+where+
		fmt.Sprintf(` ORDER BY c.created_at DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]LoadingChallan, 0)
	for rows.Next() {
		c, err := scanChallan(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *c)
	}
	return out, total, rows.Err()
}

func (r *SQLRepository) HandoverChallan(ctx context.Context, tenantID, id, handedOverTo, receivedBy string) (*LoadingChallan, error) {
	now := time.Now()
	res, err := r.db.ExecContext(ctx, `
		UPDATE loading_challans
		SET status = 'HANDED_OVER', handed_over_at = $1, handed_over_to = $2, received_by = $3, updated_at = $1
		WHERE tenant_id = $4 AND id = $5 AND status = 'LOADED'`,
		now, handedOverTo, receivedBy, tenantID, id)
	if err != nil {
		return nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, fmt.Errorf("%w: challan %s is not LOADED", ErrLifecycle, id)
	}
	return r.GetLoadingChallan(ctx, tenantID, id)
}

// DetachChallanLRs returns a cancelled challan's LRs to the ISSUED pool so
// they can be loaded again.
func (r *SQLRepository) DetachChallanLRs(ctx context.Context, tenantID, challanID string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE lrs
		SET loading_challan_id = NULL,
		    status = CASE WHEN status = 'IN_TRANSIT' THEN 'ISSUED' ELSE status END,
		    updated_at = $1
		WHERE tenant_id = $2 AND loading_challan_id = $3`,
		time.Now(), tenantID, challanID)
	return err
}

const arrivalColumns = `a.id, a.tenant_id, a.arrival_number, a.trip_id, a.vehicle_id, a.facility_id,
	a.yard_visit_id, a.gate_pass_number, a.reported_at, a.detention_start_at,
	a.expected_packages, a.received_packages, a.shortage_packages, a.damaged_packages,
	a.status, a.remarks, a.created_by, a.created_at, a.updated_at`

func scanArrival(row interface{ Scan(...any) error }) (*LorryArrival, error) {
	var a LorryArrival
	var tripID, vehicleID, facilityID, yardVisitID sql.NullString
	var detention sql.NullTime
	if err := row.Scan(&a.ID, &a.TenantID, &a.ArrivalNumber, &tripID, &vehicleID, &facilityID,
		&yardVisitID, &a.GatePassNumber, &a.ReportedAt, &detention,
		&a.ExpectedPackages, &a.ReceivedPackages, &a.ShortagePackages, &a.DamagedPackages,
		&a.Status, &a.Remarks, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	a.TripID, a.VehicleID, a.FacilityID, a.YardVisitID = ptrStr(tripID), ptrStr(vehicleID), ptrStr(facilityID), ptrStr(yardVisitID)
	if detention.Valid {
		a.DetentionStartAt = &detention.Time
	}
	return &a, nil
}

func (r *SQLRepository) CreateArrival(ctx context.Context, a *LorryArrival) error {
	now := time.Now()
	a.CreatedAt, a.UpdatedAt = now, now
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO lorry_arrivals (
			id, tenant_id, arrival_number, trip_id, vehicle_id, facility_id, yard_visit_id,
			gate_pass_number, reported_at, detention_start_at,
			expected_packages, received_packages, shortage_packages, damaged_packages,
			status, remarks, created_by, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
		a.ID, a.TenantID, a.ArrivalNumber, nullStr(a.TripID), nullStr(a.VehicleID), nullStr(a.FacilityID), nullStr(a.YardVisitID),
		a.GatePassNumber, a.ReportedAt, a.DetentionStartAt,
		a.ExpectedPackages, a.ReceivedPackages, a.ShortagePackages, a.DamagedPackages,
		a.Status, a.Remarks, a.CreatedBy, a.CreatedAt, a.UpdatedAt)
	return err
}

func (r *SQLRepository) GetArrival(ctx context.Context, tenantID, id string) (*LorryArrival, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+arrivalColumns+` FROM lorry_arrivals a WHERE a.tenant_id = $1 AND a.id = $2`, tenantID, id)
	a, err := scanArrival(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: arrival %s", ErrNotFound, id)
	}
	return a, err
}

func (r *SQLRepository) ListArrivals(ctx context.Context, tenantID string, f Filter) ([]LorryArrival, int, error) {
	f = normLimit(f)
	where := "WHERE a.tenant_id = $1"
	args := []any{tenantID}
	add := func(clause string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(clause, len(args))
	}
	if f.Status != "" {
		add(" AND a.status = $%d", f.Status)
	}
	if f.TripID != "" {
		add(" AND a.trip_id = $%d", f.TripID)
	}
	if f.VehicleID != "" {
		add(" AND a.vehicle_id = $%d", f.VehicleID)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM lorry_arrivals a `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.Limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, `SELECT `+arrivalColumns+` FROM lorry_arrivals a `+where+
		fmt.Sprintf(` ORDER BY a.reported_at DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]LorryArrival, 0)
	for rows.Next() {
		a, err := scanArrival(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *a)
	}
	return out, total, rows.Err()
}

// BookingSnapshot reads the fields an LR inherits from a booking.
func (r *SQLRepository) BookingSnapshot(ctx context.Context, tenantID, bookingID string) (*BookingSnapshot, error) {
	var s BookingSnapshot
	var custName, custGST, custAddr, routeSrc, routeDst, pickupName, dropName, notes sql.NullString
	var cargo sql.NullFloat64
	err := r.db.QueryRowContext(ctx, `
		SELECT b.id, b.booking_number,
		       c.name, c.gst, c.address,
		       rt.source, rt.destination,
		       b.vehicle_type, b.cargo_weight, b.price, b.notes,
		       f1.name, f2.name
		FROM bookings b
		LEFT JOIN customers c ON c.id = b.customer_id AND c.tenant_id = b.tenant_id
		LEFT JOIN routes rt ON rt.id = b.route_id AND rt.tenant_id = b.tenant_id
		LEFT JOIN facilities f1 ON f1.id = b.pickup_facility_id AND f1.tenant_id = b.tenant_id
		LEFT JOIN facilities f2 ON f2.id = b.drop_facility_id AND f2.tenant_id = b.tenant_id
		WHERE b.tenant_id = $1 AND b.id = $2`, tenantID, bookingID).Scan(
		&s.BookingID, &s.BookingNumber, &custName, &custGST, &custAddr,
		&routeSrc, &routeDst, &s.VehicleType, &cargo, &s.Price, &notes, &pickupName, &dropName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: booking %s", ErrNotFound, bookingID)
	}
	if err != nil {
		return nil, err
	}
	s.CustomerName, s.CustomerGSTIN, s.CustomerAddress = custName.String, custGST.String, custAddr.String
	s.RouteSource, s.RouteDest, s.Notes = routeSrc.String, routeDst.String, notes.String
	if pickupName.Valid {
		s.CustomerName = pickupName.String
	}
	s.ConsigneeName = dropName.String
	if cargo.Valid {
		s.CargoWeight = cargo.Float64
	}
	return &s, nil
}

// OpenYardVisitForTrip finds the live gate visit so an arrival inherits its
// gate pass number instead of inventing one.
func (r *SQLRepository) OpenYardVisitForTrip(ctx context.Context, tenantID, tripID string) (*YardVisitSnapshot, error) {
	var v YardVisitSnapshot
	err := r.db.QueryRowContext(ctx, `
		SELECT id, gate_pass_number, facility_id FROM yard_visits
		WHERE tenant_id = $1 AND trip_id = $2 AND status = 'OPEN'
		ORDER BY entered_at DESC LIMIT 1`, tenantID, tripID).Scan(&v.VisitID, &v.GatePassNumber, &v.FacilityID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// RelatedExists checks a cross-document reference belongs to the tenant.
// Entity names are a fixed whitelist, never user input.
func (r *SQLRepository) RelatedExists(ctx context.Context, tenantID, entity, id string) (bool, error) {
	switch entity {
	case "bookings", "trips", "vehicles", "drivers", "facilities", "yard_visits":
	default:
		return false, fmt.Errorf("%w: unsupported entity %q", ErrInvalid, entity)
	}
	if strings.TrimSpace(id) == "" {
		return false, nil
	}
	var ok bool
	err := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE tenant_id = $1 AND id = $2)`, entity),
		tenantID, id).Scan(&ok)
	return ok, err
}
