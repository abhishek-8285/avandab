package yard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Repository is the tenant-scoped SQL store for the yard tables. Every
// statement carries tenant_id in its WHERE clause (or INSERT values); a row
// from another tenant is indistinguishable from a missing row.
type Repository struct {
	db *sql.DB
}

// NewRepository builds the yard store over an opened database.
func NewRepository(db *sql.DB) *Repository { return &Repository{db: db} }

// ── read models shared with the board and templates ────────────────────────

// Lookup is a compact option for a form select.
type Lookup struct {
	ID   string `json:"id"`
	Code string `json:"code"`
	Name string `json:"name"`
}

// VisitRow is a visit joined with the labels the board displays.
type VisitRow struct {
	Visit
	VehicleNumber string `json:"vehicle_number"`
	VehicleType   string `json:"vehicle_type"`
	FacilityName  string `json:"facility_name"`
	SlotCode      string `json:"slot_code"`
}

// SlotRow is a slot plus its live occupant, if any.
type SlotRow struct {
	Slot
	AssignmentID    *string `json:"assignment_id,omitempty"`
	OccupiedVisitID *string `json:"occupied_visit_id,omitempty"`
	OccupiedVehicle *string `json:"occupied_vehicle_id,omitempty"`
	OccupiedRegNo   string  `json:"occupied_registration_number,omitempty"`
}

// GateEventRow is a gate ledger row joined with the vehicle label.
type GateEventRow struct {
	GateEvent
	VehicleNumber string `json:"vehicle_number"`
}

type rowScanner interface {
	Scan(dest ...any) error
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unique constraint") || strings.Contains(s, "unique") || strings.Contains(s, "duplicate key")
}

func strPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

func timePtr(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	v := nt.Time
	return &v
}

func nullStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// ── slot master ────────────────────────────────────────────────────────────

const slotCols = `id, tenant_id, facility_id, slot_code, zone, slot_type, status, max_vehicle_length_mm, notes, created_at, updated_at`

func scanSlot(sc rowScanner) (*Slot, error) {
	var s Slot
	var maxLen sql.NullFloat64
	if err := sc.Scan(&s.ID, &s.TenantID, &s.FacilityID, &s.SlotCode, &s.Zone, &s.SlotType, &s.Status,
		&maxLen, &s.Notes, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, err
	}
	if maxLen.Valid {
		v := maxLen.Float64
		s.MaxVehicleLengthMM = &v
	}
	return &s, nil
}

func (r *Repository) CreateSlot(ctx context.Context, s *Slot) error {
	var maxLen any
	if s.MaxVehicleLengthMM != nil {
		maxLen = *s.MaxVehicleLengthMM
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO yard_slots (`+slotCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID, s.TenantID, s.FacilityID, s.SlotCode, s.Zone, s.SlotType, s.Status, maxLen, s.Notes, s.CreatedAt, s.UpdatedAt)
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: slot_code %q already exists at this facility", ErrConflict, s.SlotCode)
	}
	return err
}

func (r *Repository) UpdateSlot(ctx context.Context, s *Slot) (bool, error) {
	var maxLen any
	if s.MaxVehicleLengthMM != nil {
		maxLen = *s.MaxVehicleLengthMM
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE yard_slots SET slot_code = ?, zone = ?, slot_type = ?, status = ?, max_vehicle_length_mm = ?, notes = ?, updated_at = ?
		 WHERE id = ? AND tenant_id = ?`,
		s.SlotCode, s.Zone, s.SlotType, s.Status, maxLen, s.Notes, s.UpdatedAt, s.ID, s.TenantID)
	if isUniqueViolation(err) {
		return false, fmt.Errorf("%w: slot_code %q already exists at this facility", ErrConflict, s.SlotCode)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *Repository) DeleteSlot(ctx context.Context, tenantID, id string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM yard_slots WHERE id = ? AND tenant_id = ?`, id, tenantID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *Repository) GetSlot(ctx context.Context, tenantID, id string) (*Slot, error) {
	s, err := scanSlot(r.db.QueryRowContext(ctx,
		`SELECT `+slotCols+` FROM yard_slots WHERE tenant_id = ? AND id = ?`, tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

func (r *Repository) GetSlotByCode(ctx context.Context, tenantID, facilityID, code string) (*Slot, error) {
	s, err := scanSlot(r.db.QueryRowContext(ctx,
		`SELECT `+slotCols+` FROM yard_slots WHERE tenant_id = ? AND facility_id = ? AND slot_code = ?`,
		tenantID, facilityID, code))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

func (r *Repository) ListSlots(ctx context.Context, tenantID string, f SlotFilter) ([]Slot, error) {
	q := `SELECT ` + slotCols + ` FROM yard_slots WHERE tenant_id = ?`
	args := []any{tenantID}
	if f.FacilityID != "" {
		q += ` AND facility_id = ?`
		args = append(args, f.FacilityID)
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	if f.SlotType != "" {
		q += ` AND slot_type = ?`
		args = append(args, f.SlotType)
	}
	q += ` ORDER BY zone ASC, slot_code ASC`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Slot
	for rows.Next() {
		s, err := scanSlot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// ListSlotRows returns slots with their live occupant (if any) for the board.
func (r *Repository) ListSlotRows(ctx context.Context, tenantID, facilityID string) ([]SlotRow, error) {
	q := `SELECT s.` + strings.ReplaceAll(slotCols, ", ", ", s.") + `,
	             a.id, a.visit_id, a.vehicle_id, COALESCE(v.registration_number, '')
	      FROM yard_slots s
	      LEFT JOIN yard_slot_assignments a ON a.slot_id = s.id AND a.released_at IS NULL
	      LEFT JOIN vehicles v ON v.id = a.vehicle_id
	      WHERE s.tenant_id = ?`
	args := []any{tenantID}
	if facilityID != "" {
		q += ` AND s.facility_id = ?`
		args = append(args, facilityID)
	}
	q += ` ORDER BY s.zone ASC, s.slot_code ASC`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SlotRow
	for rows.Next() {
		var row SlotRow
		var maxLen sql.NullFloat64
		var assignmentID, visitID, vehicleID sql.NullString
		if err := rows.Scan(&row.ID, &row.TenantID, &row.FacilityID, &row.SlotCode, &row.Zone, &row.SlotType,
			&row.Status, &maxLen, &row.Notes, &row.CreatedAt, &row.UpdatedAt,
			&assignmentID, &visitID, &vehicleID, &row.OccupiedRegNo); err != nil {
			return nil, err
		}
		if maxLen.Valid {
			v := maxLen.Float64
			row.MaxVehicleLengthMM = &v
		}
		row.AssignmentID = strPtr(assignmentID)
		row.OccupiedVisitID = strPtr(visitID)
		row.OccupiedVehicle = strPtr(vehicleID)
		out = append(out, row)
	}
	return out, rows.Err()
}

// CountSlotAssignments counts every assignment (live or released) so a slot
// with occupancy history is never deleted and its audit trail lost.
func (r *Repository) CountSlotAssignments(ctx context.Context, tenantID, slotID string) (int64, error) {
	var n int64
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM yard_slot_assignments WHERE tenant_id = ? AND slot_id = ?`, tenantID, slotID).Scan(&n)
	return n, err
}

// ── gate visits ────────────────────────────────────────────────────────────

const visitCols = `id, tenant_id, facility_id, vehicle_id, driver_id, trip_id, booking_id, purpose, status, gate_pass_number, entered_at, exited_at, created_at, updated_at`

func scanVisit(sc rowScanner) (*Visit, error) {
	var v Visit
	var driverID, tripID, bookingID sql.NullString
	var exitedAt sql.NullTime
	if err := sc.Scan(&v.ID, &v.TenantID, &v.FacilityID, &v.VehicleID, &driverID, &tripID, &bookingID,
		&v.Purpose, &v.Status, &v.GatePassNumber, &v.EnteredAt, &exitedAt, &v.CreatedAt, &v.UpdatedAt); err != nil {
		return nil, err
	}
	v.DriverID = strPtr(driverID)
	v.TripID = strPtr(tripID)
	v.BookingID = strPtr(bookingID)
	if exitedAt.Valid {
		t := exitedAt.Time
		m := TurnaroundMinutes(v.EnteredAt, t)
		v.ExitedAt = &t
		v.TurnaroundMinutes = &m
	}
	return &v, nil
}

func (r *Repository) GetVisit(ctx context.Context, tenantID, id string) (*Visit, error) {
	v, err := scanVisit(r.db.QueryRowContext(ctx,
		`SELECT `+visitCols+` FROM yard_visits WHERE tenant_id = ? AND id = ?`, tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

// GetOpenVisitByVehicle returns nil (no error) when the vehicle is not in the
// yard. The partial unique index idx_yard_visits_vehicle_open is the race
// backstop for this check.
func (r *Repository) GetOpenVisitByVehicle(ctx context.Context, tenantID, vehicleID string) (*Visit, error) {
	v, err := scanVisit(r.db.QueryRowContext(ctx,
		`SELECT `+visitCols+` FROM yard_visits
		 WHERE tenant_id = ? AND vehicle_id = ? AND status = 'OPEN'
		 ORDER BY entered_at DESC LIMIT 1`, tenantID, vehicleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

func (r *Repository) ListVisits(ctx context.Context, tenantID string, f VisitFilter) ([]Visit, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	q := `SELECT ` + visitCols + ` FROM yard_visits WHERE tenant_id = ?`
	args := []any{tenantID}
	if f.FacilityID != "" {
		q += ` AND facility_id = ?`
		args = append(args, f.FacilityID)
	}
	if f.Status != "" {
		q += ` AND status = ?`
		args = append(args, f.Status)
	}
	q += ` ORDER BY entered_at DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Visit
	for rows.Next() {
		v, err := scanVisit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

// ListVisitRows returns visits with vehicle, facility and live slot labels
// for the board. status empty lists every state.
func (r *Repository) ListVisitRows(ctx context.Context, tenantID, facilityID, status string, limit int) ([]VisitRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	q := `SELECT v.` + strings.ReplaceAll(visitCols, ", ", ", v.") + `,
	             veh.registration_number, COALESCE(veh.vehicle_type, ''), f.name, COALESCE(s.slot_code, '')
	      FROM yard_visits v
	      JOIN vehicles veh ON veh.id = v.vehicle_id
	      JOIN facilities f ON f.id = v.facility_id
	      LEFT JOIN yard_slot_assignments a ON a.visit_id = v.id AND a.released_at IS NULL
	      LEFT JOIN yard_slots s ON s.id = a.slot_id
	      WHERE v.tenant_id = ?`
	args := []any{tenantID}
	if facilityID != "" {
		q += ` AND v.facility_id = ?`
		args = append(args, facilityID)
	}
	if status != "" {
		q += ` AND v.status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY v.entered_at ASC LIMIT ?`
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VisitRow
	for rows.Next() {
		var row VisitRow
		var driverID, tripID, bookingID sql.NullString
		var exitedAt sql.NullTime
		if err := rows.Scan(&row.ID, &row.TenantID, &row.FacilityID, &row.VehicleID, &driverID, &tripID, &bookingID,
			&row.Purpose, &row.Status, &row.GatePassNumber, &row.EnteredAt, &exitedAt,
			&row.CreatedAt, &row.UpdatedAt, &row.VehicleNumber, &row.VehicleType, &row.FacilityName, &row.SlotCode); err != nil {
			return nil, err
		}
		row.DriverID = strPtr(driverID)
		row.TripID = strPtr(tripID)
		row.BookingID = strPtr(bookingID)
		if exitedAt.Valid {
			t := exitedAt.Time
			m := TurnaroundMinutes(row.EnteredAt, t)
			row.ExitedAt = &t
			row.TurnaroundMinutes = &m
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// CreateVisitWithEvent opens a visit and appends its ENTRY event atomically.
func (r *Repository) CreateVisitWithEvent(ctx context.Context, v *Visit, e *GateEvent) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx,
		`INSERT INTO yard_visits (`+visitCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.TenantID, v.FacilityID, v.VehicleID, nullStr(v.DriverID), nullStr(v.TripID), nullStr(v.BookingID),
		v.Purpose, v.Status, v.GatePassNumber, v.EnteredAt, nil, v.CreatedAt, v.UpdatedAt)
	if isUniqueViolation(err) {
		return ErrVehicleAlreadyInYard
	}
	if err != nil {
		return err
	}
	if err := insertGateEvent(ctx, tx, e); err != nil {
		return err
	}
	return tx.Commit()
}

// CloseVisitWithEvent closes an OPEN visit, frees its live slot occupancy and
// appends the EXIT event, all in one transaction. It reports false when the
// visit was already closed (or is another tenant's).
func (r *Repository) CloseVisitWithEvent(ctx context.Context, tenantID, visitID string, exitedAt time.Time, e *GateEvent) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE yard_visits SET status = 'CLOSED', exited_at = ?, updated_at = ?
		 WHERE id = ? AND tenant_id = ? AND status = 'OPEN'`, exitedAt, exitedAt, visitID, tenantID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE yard_slot_assignments SET released_at = ?
		 WHERE tenant_id = ? AND visit_id = ? AND released_at IS NULL`, exitedAt, tenantID, visitID); err != nil {
		return false, err
	}
	if err := insertGateEvent(ctx, tx, e); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// ── gate event ledger (append-only) ────────────────────────────────────────

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertGateEvent(ctx context.Context, ex execer, e *GateEvent) error {
	_, err := ex.ExecContext(ctx,
		`INSERT INTO yard_gate_events
		 (id, tenant_id, facility_id, visit_id, vehicle_id, driver_id, event_type, gate_code, gate_pass_number, occurred_at, recorded_by, notes, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ID, e.TenantID, e.FacilityID, nullStr(e.VisitID), nullStr(e.VehicleID), nullStr(e.DriverID),
		e.EventType, e.GateCode, e.GatePassNumber, e.OccurredAt, nullStr(e.RecordedBy), e.Notes, e.CreatedAt)
	return err
}

// AppendGateEvent adds one ledger row. There is deliberately no update or
// delete: corrections are new MANUAL_OVERRIDE events.
func (r *Repository) AppendGateEvent(ctx context.Context, e *GateEvent) error {
	return insertGateEvent(ctx, r.db, e)
}

const gateEventCols = `id, tenant_id, facility_id, visit_id, vehicle_id, driver_id, event_type, gate_code, gate_pass_number, occurred_at, recorded_by, notes, created_at`

func scanGateEventRow(sc rowScanner) (*GateEventRow, error) {
	var e GateEventRow
	var visitID, vehicleID, driverID, recordedBy sql.NullString
	if err := sc.Scan(&e.ID, &e.TenantID, &e.FacilityID, &visitID, &vehicleID, &driverID, &e.EventType,
		&e.GateCode, &e.GatePassNumber, &e.OccurredAt, &recordedBy, &e.Notes, &e.CreatedAt, &e.VehicleNumber); err != nil {
		return nil, err
	}
	e.VisitID = strPtr(visitID)
	e.VehicleID = strPtr(vehicleID)
	e.DriverID = strPtr(driverID)
	e.RecordedBy = strPtr(recordedBy)
	return &e, nil
}

func (r *Repository) ListGateEventRows(ctx context.Context, tenantID, facilityID string, limit int) ([]GateEventRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	q := `SELECT e.` + strings.ReplaceAll(gateEventCols, ", ", ", e.") + `, COALESCE(v.registration_number, '')
	      FROM yard_gate_events e
	      LEFT JOIN vehicles v ON v.id = e.vehicle_id
	      WHERE e.tenant_id = ?`
	args := []any{tenantID}
	if facilityID != "" {
		q += ` AND e.facility_id = ?`
		args = append(args, facilityID)
	}
	q += ` ORDER BY e.occurred_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []GateEventRow
	for rows.Next() {
		e, err := scanGateEventRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

// CountGateEntriesSince counts ENTRY events at/after since (board KPI).
func (r *Repository) CountGateEntriesSince(ctx context.Context, tenantID, facilityID string, since time.Time) (int64, error) {
	q := `SELECT COUNT(*) FROM yard_gate_events WHERE tenant_id = ? AND event_type = 'ENTRY' AND occurred_at >= ?`
	args := []any{tenantID, since}
	if facilityID != "" {
		q += ` AND facility_id = ?`
		args = append(args, facilityID)
	}
	var n int64
	err := r.db.QueryRowContext(ctx, q, args...).Scan(&n)
	return n, err
}

// ── slot occupancy ─────────────────────────────────────────────────────────

const assignmentCols = `id, tenant_id, slot_id, visit_id, vehicle_id, assigned_at, released_at, assigned_by, created_at`

func scanAssignment(sc rowScanner) (*SlotAssignment, error) {
	var a SlotAssignment
	var visitID, assignedBy sql.NullString
	var releasedAt sql.NullTime
	if err := sc.Scan(&a.ID, &a.TenantID, &a.SlotID, &visitID, &a.VehicleID, &a.AssignedAt, &releasedAt, &assignedBy, &a.CreatedAt); err != nil {
		return nil, err
	}
	a.VisitID = strPtr(visitID)
	a.AssignedBy = strPtr(assignedBy)
	a.ReleasedAt = timePtr(releasedAt)
	return &a, nil
}

func (r *Repository) GetAssignment(ctx context.Context, tenantID, id string) (*SlotAssignment, error) {
	a, err := scanAssignment(r.db.QueryRowContext(ctx,
		`SELECT `+assignmentCols+` FROM yard_slot_assignments WHERE tenant_id = ? AND id = ?`, tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// GetLiveAssignmentBySlot returns nil (no error) when the slot is free.
func (r *Repository) GetLiveAssignmentBySlot(ctx context.Context, tenantID, slotID string) (*SlotAssignment, error) {
	a, err := scanAssignment(r.db.QueryRowContext(ctx,
		`SELECT `+assignmentCols+` FROM yard_slot_assignments
		 WHERE tenant_id = ? AND slot_id = ? AND released_at IS NULL
		 ORDER BY assigned_at DESC LIMIT 1`, tenantID, slotID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

// GetLiveAssignmentByVehicle returns nil (no error) when the vehicle has no slot.
func (r *Repository) GetLiveAssignmentByVehicle(ctx context.Context, tenantID, vehicleID string) (*SlotAssignment, error) {
	a, err := scanAssignment(r.db.QueryRowContext(ctx,
		`SELECT `+assignmentCols+` FROM yard_slot_assignments
		 WHERE tenant_id = ? AND vehicle_id = ? AND released_at IS NULL
		 ORDER BY assigned_at DESC LIMIT 1`, tenantID, vehicleID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return a, err
}

func (r *Repository) CreateAssignment(ctx context.Context, a *SlotAssignment) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO yard_slot_assignments (`+assignmentCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.TenantID, a.SlotID, nullStr(a.VisitID), a.VehicleID, a.AssignedAt, nil, nullStr(a.AssignedBy), a.CreatedAt)
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: slot or vehicle already occupied", ErrConflict)
	}
	return err
}

// ReleaseAssignment frees a live assignment. Releasing an already-released
// row is a no-op that reports true (idempotent).
func (r *Repository) ReleaseAssignment(ctx context.Context, tenantID, id string, at time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE yard_slot_assignments SET released_at = ?
		 WHERE id = ? AND tenant_id = ? AND released_at IS NULL`, at, id, tenantID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	var one int
	err = r.db.QueryRowContext(ctx, `SELECT 1 FROM yard_slot_assignments WHERE id = ? AND tenant_id = ?`, id, tenantID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ── weighbridge tickets ────────────────────────────────────────────────────

const weighCols = `id, tenant_id, facility_id, visit_id, vehicle_id, trip_id, ticket_number, external_ref, gross_weight_kg, tare_weight_kg, net_weight_kg, tolerance_kg, uom, weighed_at, weighed_by, notes, created_at`

func scanWeighTicket(sc rowScanner) (*WeighTicket, error) {
	var t WeighTicket
	var facilityID, visitID, vehicleID, tripID, externalRef, weighedBy sql.NullString
	if err := sc.Scan(&t.ID, &t.TenantID, &facilityID, &visitID, &vehicleID, &tripID, &t.TicketNumber, &externalRef,
		&t.GrossWeightKg, &t.TareWeightKg, &t.NetWeightKg, &t.ToleranceKg, &t.UOM, &t.WeighedAt, &weighedBy,
		&t.Notes, &t.CreatedAt); err != nil {
		return nil, err
	}
	t.FacilityID = strPtr(facilityID)
	t.VisitID = strPtr(visitID)
	t.VehicleID = strPtr(vehicleID)
	t.TripID = strPtr(tripID)
	t.ExternalRef = strPtr(externalRef)
	t.WeighedBy = strPtr(weighedBy)
	return &t, nil
}

func (r *Repository) CreateWeighTicket(ctx context.Context, t *WeighTicket) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO weigh_tickets (`+weighCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.TenantID, nullStr(t.FacilityID), nullStr(t.VisitID), nullStr(t.VehicleID), nullStr(t.TripID),
		t.TicketNumber, nullStr(t.ExternalRef), t.GrossWeightKg, t.TareWeightKg, t.NetWeightKg, t.ToleranceKg,
		t.UOM, t.WeighedAt, nullStr(t.WeighedBy), t.Notes, t.CreatedAt)
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: ticket_number or external_ref already exists", ErrConflict)
	}
	return err
}

func (r *Repository) GetWeighTicket(ctx context.Context, tenantID, id string) (*WeighTicket, error) {
	t, err := scanWeighTicket(r.db.QueryRowContext(ctx,
		`SELECT `+weighCols+` FROM weigh_tickets WHERE tenant_id = ? AND id = ?`, tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return t, err
}

// GetWeighTicketByExternalRef returns nil (no error) when the ref is unknown.
func (r *Repository) GetWeighTicketByExternalRef(ctx context.Context, tenantID, ref string) (*WeighTicket, error) {
	t, err := scanWeighTicket(r.db.QueryRowContext(ctx,
		`SELECT `+weighCols+` FROM weigh_tickets WHERE tenant_id = ? AND external_ref = ?`, tenantID, ref))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// UpdateWeighTicketWeights writes the finalized weights. The tenant-scoped
// WHERE is the isolation boundary; the DB CHECK re-verifies tolerance.
func (r *Repository) UpdateWeighTicketWeights(ctx context.Context, tenantID, id string, gross, tare, net, tolerance float64, notes string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE weigh_tickets SET gross_weight_kg = ?, tare_weight_kg = ?, net_weight_kg = ?, tolerance_kg = ?, notes = ?
		 WHERE id = ? AND tenant_id = ?`, gross, tare, net, tolerance, notes, id, tenantID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "check constraint") {
			return false, ErrWeighTolerance
		}
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *Repository) ListWeighTickets(ctx context.Context, tenantID string, f WeighFilter) ([]WeighTicket, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	q := `SELECT ` + weighCols + ` FROM weigh_tickets WHERE tenant_id = ?`
	args := []any{tenantID}
	if f.FacilityID != "" {
		q += ` AND facility_id = ?`
		args = append(args, f.FacilityID)
	}
	if f.VehicleID != "" {
		q += ` AND vehicle_id = ?`
		args = append(args, f.VehicleID)
	}
	if f.VisitID != "" {
		q += ` AND visit_id = ?`
		args = append(args, f.VisitID)
	}
	q += ` ORDER BY weighed_at DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WeighTicket
	for rows.Next() {
		t, err := scanWeighTicket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ── tenant-scoped existence checks and form lookups ───────────────────────

// refQueries are fixed statements per reference kind; the kind is never
// interpolated into SQL.
var refQueries = map[string]string{
	"facility": `SELECT 1 FROM facilities WHERE tenant_id = ? AND id = ?`,
	"vehicle":  `SELECT 1 FROM vehicles WHERE tenant_id = ? AND id = ?`,
	"driver":   `SELECT 1 FROM drivers WHERE tenant_id = ? AND id = ?`,
	"trip":     `SELECT 1 FROM trips WHERE tenant_id = ? AND id = ?`,
	"booking":  `SELECT 1 FROM bookings WHERE tenant_id = ? AND id = ?`,
	"visit":    `SELECT 1 FROM yard_visits WHERE tenant_id = ? AND id = ?`,
	"slot":     `SELECT 1 FROM yard_slots WHERE tenant_id = ? AND id = ?`,
}

// RefExists reports whether id names a row of kind inside the tenant. It is
// the cross-tenant guard for every FK a yard record accepts: the DB FK alone
// would happily accept another tenant's id.
func (r *Repository) RefExists(ctx context.Context, tenantID, kind, id string) (bool, error) {
	q, ok := refQueries[kind]
	if !ok {
		return false, fmt.Errorf("%w: unknown reference kind %q", ErrInvalid, kind)
	}
	var one int
	err := r.db.QueryRowContext(ctx, q, tenantID, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (r *Repository) ListFacilityLookups(ctx context.Context, tenantID string) ([]Lookup, error) {
	return r.listLookups(ctx,
		`SELECT id, facility_code, name FROM facilities WHERE tenant_id = ? ORDER BY name ASC LIMIT 500`, tenantID)
}

func (r *Repository) ListVehicleLookups(ctx context.Context, tenantID string) ([]Lookup, error) {
	return r.listLookups(ctx,
		`SELECT id, registration_number, vehicle_number FROM vehicles WHERE tenant_id = ? ORDER BY registration_number ASC LIMIT 500`, tenantID)
}

func (r *Repository) ListDriverLookups(ctx context.Context, tenantID string) ([]Lookup, error) {
	return r.listLookups(ctx,
		`SELECT id, driver_id, first_name || ' ' || last_name FROM drivers WHERE tenant_id = ? ORDER BY first_name ASC LIMIT 500`, tenantID)
}

func (r *Repository) listLookups(ctx context.Context, q, tenantID string) ([]Lookup, error) {
	rows, err := r.db.QueryContext(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Lookup
	for rows.Next() {
		var l Lookup
		if err := rows.Scan(&l.ID, &l.Code, &l.Name); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
