package loadplan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"transport-app/internal/database"
)

// Service is the tenant-scoped application layer over the load building tables.
type Service struct {
	db *sql.DB
}

// NewService wires the service to a database handle.
func NewService(db *sql.DB) *Service { return &Service{db: db} }

// querier is satisfied by *sql.DB and *sql.Tx.
type querier interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type rowScanner interface{ Scan(...any) error }

// CreatePlanInput opens a plan, optionally from a trip. Bay dimensions given
// here override the vehicle_load_profiles snapshot.
type CreatePlanInput struct {
	TripID       string   `json:"trip_id"`
	VehicleID    string   `json:"vehicle_id"`
	FacilityID   string   `json:"facility_id"`
	BayCode      string   `json:"bay_code"`
	BayLengthMM  *float64 `json:"bay_length_mm"`
	BayWidthMM   *float64 `json:"bay_width_mm"`
	BayHeightMM  *float64 `json:"bay_height_mm"`
	MaxPayloadKG *float64 `json:"max_payload_kg"`
	Notes        string   `json:"notes"`
	CreatedBy    string   `json:"created_by"`
}

// ListFilter narrows the plan list.
type ListFilter struct {
	Status Status
	TripID string
	Limit  int
	Offset int
}

const planColumns = `id, tenant_id, plan_number, status, facility_id, bay_code,
	bay_length_mm, bay_width_mm, bay_height_mm, max_payload_kg,
	payload_weight_kg, payload_volume_m3, utilization_pct,
	trip_id, vehicle_id, notes, created_by, planned_at, dispatched_at,
	created_at, updated_at`

const itemColumns = `id, tenant_id, load_plan_id, handling_unit_code, source_type,
	source_booking_id, source_sto_id, material_code, description,
	length_mm, width_mm, height_mm, weight_kg,
	position_x_mm, position_y_mm, position_z_mm,
	rotation_deg, stack_level, unload_sequence, created_at`

func scanPlan(sc rowScanner) (*Plan, error) {
	var (
		p                                     Plan
		status                                string
		facilityID, tripID, vehicleID, by     sql.NullString
		bayL, bayW, bayH, maxPayload          sql.NullFloat64
		plannedAt, dispatchedAt, created, upd sql.NullTime
	)
	err := sc.Scan(&p.ID, &p.TenantID, &p.PlanNumber, &status, &facilityID, &p.BayCode,
		&bayL, &bayW, &bayH, &maxPayload, &p.PayloadWeightKG, &p.PayloadVolumeM3, &p.UtilizationPct,
		&tripID, &vehicleID, &p.Notes, &by, &plannedAt, &dispatchedAt, &created, &upd)
	if err != nil {
		return nil, err
	}
	p.Status = Status(status)
	p.FacilityID = facilityID.String
	p.TripID = tripID.String
	p.VehicleID = vehicleID.String
	p.CreatedBy = by.String
	p.BayLengthMM = floatPtr(bayL)
	p.BayWidthMM = floatPtr(bayW)
	p.BayHeightMM = floatPtr(bayH)
	p.MaxPayloadKG = floatPtr(maxPayload)
	p.PlannedAt = timePtr(plannedAt)
	p.DispatchedAt = timePtr(dispatchedAt)
	if created.Valid {
		p.CreatedAt = created.Time
	}
	if upd.Valid {
		p.UpdatedAt = upd.Time
	}
	return &p, nil
}

func floatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

func timePtr(n sql.NullTime) *time.Time {
	if !n.Valid {
		return nil
	}
	v := n.Time
	return &v
}

func scanItem(sc rowScanner) (Item, error) {
	var (
		it               Item
		src              string
		bookingID, stoID sql.NullString
		created          sql.NullTime
	)
	err := sc.Scan(&it.ID, &it.TenantID, &it.LoadPlanID, &it.HandlingUnitCode, &src,
		&bookingID, &stoID, &it.MaterialCode, &it.Description,
		&it.LengthMM, &it.WidthMM, &it.HeightMM, &it.WeightKG,
		&it.PositionXMM, &it.PositionYMM, &it.PositionZMM,
		&it.RotationDeg, &it.StackLevel, &it.UnloadSequence, &created)
	if err != nil {
		return Item{}, err
	}
	it.SourceType = SourceType(src)
	it.SourceBookingID = bookingID.String
	it.SourceSTOID = stoID.String
	if created.Valid {
		it.CreatedAt = created.Time
	}
	return it, nil
}

func loadPlan(ctx context.Context, q querier, tenantID, id string) (*Plan, error) {
	row := q.QueryRowContext(ctx,
		`SELECT `+planColumns+` FROM load_plans WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	p, err := scanPlan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func loadItems(ctx context.Context, q querier, tenantID, planID string) ([]Item, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+itemColumns+` FROM load_plan_items
		 WHERE tenant_id = $1 AND load_plan_id = $2
		 ORDER BY unload_sequence, created_at, id`, tenantID, planID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var items []Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func loadPlanWithItems(ctx context.Context, q querier, tenantID, id string) (*Plan, error) {
	p, err := loadPlan(ctx, q, tenantID, id)
	if err != nil {
		return nil, err
	}
	p.Items, err = loadItems(ctx, q, tenantID, id)
	if err != nil {
		return nil, err
	}
	p.ApplyUtilization()
	return p, nil
}

// GetPlan returns one tenant-scoped plan with its items.
func (s *Service) GetPlan(ctx context.Context, tenantID, id string) (*Plan, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	return loadPlanWithItems(ctx, s.db, tenantID, id)
}

// ListPlans returns plans newest first.
func (s *Service) ListPlans(ctx context.Context, tenantID string, f ListFilter) ([]Plan, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	where := "WHERE tenant_id = $1"
	args := []any{tenantID}
	if f.Status != "" {
		args = append(args, string(f.Status))
		where += fmt.Sprintf(" AND status = $%d", len(args))
	}
	if f.TripID != "" {
		args = append(args, f.TripID)
		where += fmt.Sprintf(" AND trip_id = $%d", len(args))
	}
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+planColumns+` FROM load_plans `+where+
			fmt.Sprintf(` ORDER BY created_at DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)),
		args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var plans []Plan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		plans = append(plans, *p)
	}
	return plans, rows.Err()
}

// ListTrips feeds the create-from-trip picker.
func (s *Service) ListTrips(ctx context.Context, tenantID string, limit int) ([]TripOption, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, trip_number, status, COALESCE(vehicle_id, ''), COALESCE(booking_id, '')
		 FROM trips WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []TripOption
	for rows.Next() {
		var t TripOption
		if err := rows.Scan(&t.ID, &t.TripNumber, &t.Status, &t.VehicleID, &t.BookingID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func newPlanNumber() string {
	return fmt.Sprintf("LP-%s-%s", time.Now().UTC().Format("20060102"),
		strings.ToUpper(uuid.NewString()[:6]))
}

// CreatePlan opens a plan and snapshots the bay envelope.
func (s *Service) CreatePlan(ctx context.Context, tenantID string, in CreatePlanInput) (*Plan, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	p, err := s.createPlanTx(ctx, tx, tenantID, in)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Service) createPlanTx(ctx context.Context, q querier, tenantID string, in CreatePlanInput) (*Plan, error) {
	vehicleID := strings.TrimSpace(in.VehicleID)
	tripID := strings.TrimSpace(in.TripID)

	if tripID != "" {
		var veh sql.NullString
		err := q.QueryRowContext(ctx,
			`SELECT vehicle_id FROM trips WHERE id = $1 AND tenant_id = $2`, tripID, tenantID).Scan(&veh)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if vehicleID == "" && veh.Valid {
			vehicleID = veh.String
		}

		// One live plan per trip. This pre-check gives the fast typed answer;
		// the partial unique index uq_load_plans_trip_live (00233) is the
		// authoritative guard against concurrent creators.
		var live int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM load_plans
			 WHERE tenant_id = $1 AND trip_id = $2 AND status NOT IN ('COMPLETED','CANCELLED')`,
			tenantID, tripID).Scan(&live); err != nil {
			return nil, err
		}
		if live > 0 {
			return nil, ErrLivePlanExists
		}
	}

	// FK columns are tenant-scoped by hand: a bare EXISTS would accept
	// another tenant's vehicle or facility id.
	if vehicleID != "" {
		if err := requireRef(ctx, q, tenantID, `SELECT 1 FROM vehicles WHERE tenant_id = $1 AND id = $2`, vehicleID); err != nil {
			return nil, err
		}
	}
	if facilityID := strings.TrimSpace(in.FacilityID); facilityID != "" {
		if err := requireRef(ctx, q, tenantID, `SELECT 1 FROM facilities WHERE tenant_id = $1 AND id = $2`, facilityID); err != nil {
			return nil, err
		}
	}

	// Bay snapshot from the vehicle satellite table; explicit input wins.
	var (
		bayL, bayW, bayH sql.NullInt64
		payload          sql.NullFloat64
	)
	if vehicleID != "" {
		err := q.QueryRowContext(ctx,
			`SELECT cargo_length_mm, cargo_width_mm, cargo_height_mm, payload_capacity_kg
			 FROM vehicle_load_profiles WHERE vehicle_id = $1 AND tenant_id = $2`,
			vehicleID, tenantID).Scan(&bayL, &bayW, &bayH, &payload)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	bayLength := in.BayLengthMM
	if bayLength == nil && bayL.Valid {
		v := float64(bayL.Int64)
		bayLength = &v
	}
	bayWidth := in.BayWidthMM
	if bayWidth == nil && bayW.Valid {
		v := float64(bayW.Int64)
		bayWidth = &v
	}
	bayHeight := in.BayHeightMM
	if bayHeight == nil && bayH.Valid {
		v := float64(bayH.Int64)
		bayHeight = &v
	}
	maxPayload := in.MaxPayloadKG
	if maxPayload == nil && payload.Valid {
		v := payload.Float64
		maxPayload = &v
	}
	for name, v := range map[string]*float64{"bay_length_mm": bayLength, "bay_width_mm": bayWidth, "bay_height_mm": bayHeight, "max_payload_kg": maxPayload} {
		if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v <= 0) {
			return nil, fmt.Errorf("%w: %s must be a positive number", ErrInvalidItem, name)
		}
	}

	now := time.Now()
	id := uuid.NewString()
	_, err := q.ExecContext(ctx,
		`INSERT INTO load_plans (id, tenant_id, plan_number, status, facility_id, bay_code,
			bay_length_mm, bay_width_mm, bay_height_mm, max_payload_kg,
			payload_weight_kg, payload_volume_m3, utilization_pct, trip_id, vehicle_id,
			notes, created_by, created_at, updated_at)
		 VALUES ($1,$2,$3,'DRAFT',$4,$5,$6,$7,$8,$9,0,0,0,$10,$11,$12,$13,$14,$14)`,
		id, tenantID, newPlanNumber(), nullString(in.FacilityID), in.BayCode,
		bayLength, bayWidth, bayHeight, maxPayload,
		nullString(tripID), nullString(vehicleID), in.Notes, nullString(in.CreatedBy), now)
	if err != nil {
		// uq_load_plans_trip_live: a concurrent creator opened the live plan
		// between the check above and this insert.
		if isUniqueViolation(err) && strings.Contains(strings.ToLower(err.Error()), "trip") {
			return nil, ErrLivePlanExists
		}
		return nil, err
	}
	return loadPlan(ctx, q, tenantID, id)
}

// CreateFromTrip opens a plan for a trip and seeds an item from its booking.
func (s *Service) CreateFromTrip(ctx context.Context, tenantID, tripID, createdBy string) (*Plan, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	if strings.TrimSpace(tripID) == "" {
		return nil, fmt.Errorf("%w: trip_id required", ErrInvalidItem)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	p, err := s.createPlanTx(ctx, tx, tenantID, CreatePlanInput{TripID: tripID, CreatedBy: createdBy})
	if err != nil {
		return nil, err
	}
	var bookingID sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT booking_id FROM trips WHERE id = $1 AND tenant_id = $2`, tripID, tenantID).Scan(&bookingID); err != nil {
		return nil, err
	}
	if bookingID.Valid && bookingID.String != "" {
		if _, err := s.addItemTx(ctx, tx, tenantID, p.ID, ItemInput{
			SourceType:      SourceBooking,
			SourceBookingID: bookingID.String,
		}); err != nil {
			return nil, err
		}
	}
	p, err = loadPlanWithItems(ctx, tx, tenantID, p.ID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return p, nil
}

func (in *ItemInput) normalize() error {
	if in.SourceType == "" {
		in.SourceType = SourceManual
	}
	switch in.SourceType {
	case SourceBooking:
		if strings.TrimSpace(in.SourceBookingID) == "" {
			return fmt.Errorf("%w: booking id required", ErrInvalidItem)
		}
		in.SourceSTOID = ""
	case SourceSTO:
		if strings.TrimSpace(in.SourceSTOID) == "" {
			return fmt.Errorf("%w: sto id required", ErrInvalidItem)
		}
		in.SourceBookingID = ""
	case SourceManual:
		in.SourceBookingID, in.SourceSTOID = "", ""
	default:
		return fmt.Errorf("%w: unknown source type %q", ErrInvalidItem, in.SourceType)
	}
	if in.LengthMM < 0 || in.WidthMM < 0 || in.HeightMM < 0 || in.WeightKG < 0 {
		return fmt.Errorf("%w: negative dimension or weight", ErrInvalidItem)
	}
	return nil
}

func resolveSource(ctx context.Context, q querier, tenantID string, in *ItemInput) error {
	switch in.SourceType {
	case SourceBooking:
		var number string
		var weight sql.NullFloat64
		err := q.QueryRowContext(ctx,
			`SELECT booking_number, cargo_weight FROM bookings WHERE id = $1 AND tenant_id = $2`,
			in.SourceBookingID, tenantID).Scan(&number, &weight)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.HandlingUnitCode == "" {
			in.HandlingUnitCode = number
		}
		if in.Description == "" {
			in.Description = "Booking " + number
		}
		if in.WeightKG == 0 && weight.Valid {
			in.WeightKG = weight.Float64
		}
	case SourceSTO:
		var material, desc string
		err := q.QueryRowContext(ctx,
			`SELECT material_code, material_description FROM stock_transfer_orders
			 WHERE id = $1 AND tenant_id = $2`, in.SourceSTOID, tenantID).Scan(&material, &desc)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.MaterialCode == "" {
			in.MaterialCode = material
		}
		if in.Description == "" {
			in.Description = desc
		}
	}
	return nil
}

// AddItem appends a placed handling unit and recomputes utilization.
func (s *Service) AddItem(ctx context.Context, tenantID, planID string, in ItemInput) (*Item, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	it, err := s.addItemTx(ctx, tx, tenantID, planID, in)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return it, nil
}

func (s *Service) addItemTx(ctx context.Context, q querier, tenantID, planID string, in ItemInput) (*Item, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	// Serialize placement against concurrent adds: the validation below
	// reads a snapshot, so an unlocked peer could insert an overlapping item.
	if err := lockPlanRow(ctx, q, s.db, tenantID, planID); err != nil {
		return nil, err
	}
	plan, err := loadPlanWithItems(ctx, q, tenantID, planID)
	if err != nil {
		return nil, err
	}
	if plan.Status.Terminal() {
		return nil, fmt.Errorf("%w: plan is %s", ErrInvalidTransition, plan.Status)
	}
	if err := resolveSource(ctx, q, tenantID, &in); err != nil {
		return nil, err
	}

	rot, err := NormalizeRotation(in.RotationDeg)
	if err != nil {
		return nil, err
	}
	it := Item{
		ID:               uuid.NewString(),
		TenantID:         tenantID,
		LoadPlanID:       planID,
		HandlingUnitCode: in.HandlingUnitCode,
		SourceType:       in.SourceType,
		SourceBookingID:  in.SourceBookingID,
		SourceSTOID:      in.SourceSTOID,
		MaterialCode:     in.MaterialCode,
		Description:      in.Description,
		LengthMM:         in.LengthMM,
		WidthMM:          in.WidthMM,
		HeightMM:         in.HeightMM,
		WeightKG:         in.WeightKG,
		PositionXMM:      in.PositionXMM,
		PositionYMM:      in.PositionYMM,
		PositionZMM:      in.PositionZMM,
		RotationDeg:      rot,
		StackLevel:       in.StackLevel,
		CreatedAt:        time.Now(),
	}
	plan.Items = append(plan.Items, it)
	if err := plan.ValidatePlacement(it); err != nil {
		return nil, err
	}
	_, err = q.ExecContext(ctx,
		`INSERT INTO load_plan_items (id, tenant_id, load_plan_id, handling_unit_code,
			source_type, source_booking_id, source_sto_id, material_code, description,
			length_mm, width_mm, height_mm, weight_kg,
			position_x_mm, position_y_mm, position_z_mm,
			rotation_deg, stack_level, unload_sequence, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,0,$19)`,
		it.ID, it.TenantID, it.LoadPlanID, it.HandlingUnitCode, it.SourceType,
		nullString(it.SourceBookingID), nullString(it.SourceSTOID), it.MaterialCode, it.Description,
		it.LengthMM, it.WidthMM, it.HeightMM, it.WeightKG,
		it.PositionXMM, it.PositionYMM, it.PositionZMM,
		it.RotationDeg, it.StackLevel, it.CreatedAt)
	if err != nil {
		return nil, err
	}
	if err := persistUtilization(ctx, q, plan); err != nil {
		return nil, err
	}
	return &it, nil
}

// PlaceItem moves, rotates, re-levels or re-sizes an item and revalidates.
func (s *Service) PlaceItem(ctx context.Context, tenantID, planID, itemID string, pl Placement) (*Item, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if err := lockPlanRow(ctx, tx, s.db, tenantID, planID); err != nil {
		return nil, err
	}
	plan, err := loadPlanWithItems(ctx, tx, tenantID, planID)
	if err != nil {
		return nil, err
	}
	if plan.Status.Terminal() {
		return nil, fmt.Errorf("%w: plan is %s", ErrInvalidTransition, plan.Status)
	}
	idx := -1
	for i := range plan.Items {
		if plan.Items[i].ID == itemID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, ErrNotFound
	}
	candidate := plan.Items[idx]
	candidate.PositionXMM = pl.PositionXMM
	candidate.PositionYMM = pl.PositionYMM
	candidate.PositionZMM = pl.PositionZMM
	candidate.RotationDeg = pl.RotationDeg
	candidate.StackLevel = pl.StackLevel
	if pl.LengthMM > 0 {
		candidate.LengthMM = pl.LengthMM
	}
	if pl.WidthMM > 0 {
		candidate.WidthMM = pl.WidthMM
	}
	if pl.HeightMM > 0 {
		candidate.HeightMM = pl.HeightMM
	}
	rot, err := NormalizeRotation(candidate.RotationDeg)
	if err != nil {
		return nil, err
	}
	candidate.RotationDeg = rot
	plan.Items[idx] = candidate
	if err := plan.ValidateAll(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE load_plan_items SET length_mm=$1, width_mm=$2, height_mm=$3,
			position_x_mm=$4, position_y_mm=$5, position_z_mm=$6,
			rotation_deg=$7, stack_level=$8
		 WHERE tenant_id=$9 AND load_plan_id=$10 AND id=$11`,
		candidate.LengthMM, candidate.WidthMM, candidate.HeightMM,
		candidate.PositionXMM, candidate.PositionYMM, candidate.PositionZMM,
		candidate.RotationDeg, candidate.StackLevel, tenantID, planID, itemID); err != nil {
		return nil, err
	}
	if err := persistUtilization(ctx, tx, plan); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &candidate, nil
}

// RemoveItem deletes an item and recomputes utilization.
func (s *Service) RemoveItem(ctx context.Context, tenantID, planID, itemID string) error {
	if strings.TrimSpace(tenantID) == "" {
		return ErrTenantRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	plan, err := loadPlanWithItems(ctx, tx, tenantID, planID)
	if err != nil {
		return err
	}
	if plan.Status.Terminal() {
		return fmt.Errorf("%w: plan is %s", ErrInvalidTransition, plan.Status)
	}
	idx := -1
	for i := range plan.Items {
		if plan.Items[i].ID == itemID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ErrNotFound
	}
	plan.Items = append(plan.Items[:idx], plan.Items[idx+1:]...)
	if err := plan.ValidateAll(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM load_plan_items WHERE tenant_id=$1 AND load_plan_id=$2 AND id=$3`,
		tenantID, planID, itemID); err != nil {
		return err
	}
	if err := persistUtilization(ctx, tx, plan); err != nil {
		return err
	}
	return tx.Commit()
}

// Transition advances the plan lifecycle.
func (s *Service) Transition(ctx context.Context, tenantID, planID string, to Status) (*Plan, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	plan, err := loadPlan(ctx, tx, tenantID, planID)
	if err != nil {
		return nil, err
	}
	if !CanTransition(plan.Status, to) {
		return nil, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, plan.Status, to)
	}
	now := time.Now()
	if err := updatePlanStatus(ctx, tx, tenantID, planID, plan.Status, to, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetPlan(ctx, tenantID, planID)
}

// updatePlanStatus applies a lifecycle move only while the row is still in
// from; a concurrent transition that already moved it loses here instead of
// silently overwriting.
func updatePlanStatus(ctx context.Context, q querier, tenantID, planID string, from, to Status, now time.Time) error {
	res, err := q.ExecContext(ctx,
		`UPDATE load_plans SET status=$1, updated_at=$2,
			planned_at = CASE WHEN $1='PLANNED' AND planned_at IS NULL THEN $2 ELSE planned_at END,
			dispatched_at = CASE WHEN $1='DISPATCHED' AND dispatched_at IS NULL THEN $2 ELSE dispatched_at END
		 WHERE tenant_id=$3 AND id=$4 AND status=$5`, string(to), now, tenantID, planID, string(from))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: plan status changed concurrently", ErrInvalidTransition)
	}
	return nil
}

func persistUtilization(ctx context.Context, q querier, plan *Plan) error {
	u := plan.ApplyUtilization()
	_, err := q.ExecContext(ctx,
		`UPDATE load_plans SET payload_weight_kg=$1, payload_volume_m3=$2,
			utilization_pct=$3, updated_at=$4 WHERE tenant_id=$5 AND id=$6`,
		u.WeightKG, u.VolumeM3, u.StoredPct, time.Now(), plan.TenantID, plan.ID)
	return err
}

// Sequence recomputes and persists the unload order (stopSeq*1000 + rank).
func (s *Service) Sequence(ctx context.Context, tenantID, planID string) ([]SequenceGroup, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	plan, stops, err := s.sequenceInputs(ctx, tx, tenantID, planID)
	if err != nil {
		return nil, err
	}
	if plan.Status.Terminal() {
		return nil, fmt.Errorf("%w: plan is %s", ErrInvalidTransition, plan.Status)
	}
	groups := BuildSequence(plan.Items, stops)
	for _, g := range groups {
		for _, it := range g.Items {
			if _, err := tx.ExecContext(ctx,
				`UPDATE load_plan_items SET unload_sequence=$1
				 WHERE tenant_id=$2 AND load_plan_id=$3 AND id=$4`,
				it.UnloadSequence, tenantID, planID, it.ID); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return groups, nil
}

// PreviewSequence computes the order without writing it (safe for GET pages).
func (s *Service) PreviewSequence(ctx context.Context, tenantID, planID string) ([]SequenceGroup, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	plan, stops, err := s.sequenceInputs(ctx, s.db, tenantID, planID)
	if err != nil {
		return nil, err
	}
	return BuildSequence(plan.Items, stops), nil
}

func (s *Service) sequenceInputs(ctx context.Context, q querier, tenantID, planID string) (*Plan, []Stop, error) {
	plan, err := loadPlanWithItems(ctx, q, tenantID, planID)
	if err != nil {
		return nil, nil, err
	}
	if plan.TripID == "" {
		return plan, nil, nil
	}
	rows, err := q.QueryContext(ctx,
		`SELECT id, stop_sequence, stop_type, location_name FROM trip_stops
		 WHERE trip_id=$1 AND tenant_id=$2 ORDER BY stop_sequence`, plan.TripID, tenantID)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	var stops []Stop
	for rows.Next() {
		var st Stop
		if err := rows.Scan(&st.ID, &st.Sequence, &st.Type, &st.Name); err != nil {
			return nil, nil, err
		}
		stops = append(stops, st)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return plan, stops, nil
}

func nullString(v string) any {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	return v
}

// isUniqueViolation normalizes SQLite and Postgres unique errors.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "23505")
}

// requireRef checks id exists in the tenant through query (which must select
// from a tenant-scoped table with $1 tenant and $2 id).
func requireRef(ctx context.Context, q querier, tenantID, query, id string) error {
	var one int
	err := q.QueryRowContext(ctx, query, tenantID, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return err
}

// lockPlanRow serializes item writes on one plan. Postgres takes a row lock;
// SQLite has no FOR UPDATE, so a no-op write upgrades the transaction to a
// write lock and the peer waits instead of validating a stale snapshot.
func lockPlanRow(ctx context.Context, q querier, db *sql.DB, tenantID, planID string) error {
	if database.IsPostgres(db) {
		var id string
		err := q.QueryRowContext(ctx,
			`SELECT id FROM load_plans WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
			tenantID, planID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	_, err := q.ExecContext(ctx,
		`UPDATE load_plans SET updated_at = updated_at WHERE tenant_id = $1 AND id = $2`,
		tenantID, planID)
	return err
}
