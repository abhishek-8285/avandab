package loadplan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// OptimizeRequest feeds the fill-rate optimizer from the tenant database.
// Explicit Candidates/Vehicles are merged with the rows referenced by
// BookingIDs/STOIDs/VehicleIDs; PlanID contributes its placed items (when
// IncludePlanItems) and its bay snapshot (when no vehicle is given).
type OptimizeRequest struct {
	PlanID           string          `json:"plan_id,omitempty"`
	IncludePlanItems bool            `json:"include_plan_items"`
	Candidates       []Candidate     `json:"candidates,omitempty"`
	BookingIDs       []string        `json:"booking_ids,omitempty"`
	STOIDs           []string        `json:"sto_ids,omitempty"`
	Vehicles         []VehicleOption `json:"vehicles,omitempty"`
	VehicleIDs       []string        `json:"vehicle_ids,omitempty"`
}

// CandidateFromItem turns a placed handling unit into an optimizer candidate.
func CandidateFromItem(it Item) Candidate {
	return Candidate{
		Reference:        it.ID,
		HandlingUnitCode: it.HandlingUnitCode,
		SourceType:       it.SourceType,
		SourceBookingID:  it.SourceBookingID,
		SourceSTOID:      it.SourceSTOID,
		MaterialCode:     it.MaterialCode,
		Description:      it.Description,
		LengthMM:         it.LengthMM,
		WidthMM:          it.WidthMM,
		HeightMM:         it.HeightMM,
		WeightKG:         it.WeightKG,
	}
}

// ListLoadVehicles returns the tenant's vehicles that have a bay envelope.
func (s *Service) ListLoadVehicles(ctx context.Context, tenantID string) ([]VehicleOption, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT v.id, COALESCE(v.registration_number, ''), p.cargo_length_mm, p.cargo_width_mm,
			p.cargo_height_mm, COALESCE(p.payload_capacity_kg, 0)
		 FROM vehicle_load_profiles p
		 JOIN vehicles v ON v.id = p.vehicle_id AND v.tenant_id = p.tenant_id
		 WHERE p.tenant_id = $1
		 ORDER BY v.registration_number, v.id`, tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []VehicleOption
	for rows.Next() {
		var (
			v          VehicleOption
			bayL, bayW sql.NullInt64
			bayH       sql.NullInt64
			maxPayload sql.NullFloat64
		)
		if err := rows.Scan(&v.ID, &v.BayCode, &bayL, &bayW, &bayH, &maxPayload); err != nil {
			return nil, err
		}
		v.BayLengthMM = float64(bayL.Int64)
		v.BayWidthMM = float64(bayW.Int64)
		v.BayHeightMM = float64(bayH.Int64)
		v.MaxPayloadKG = maxPayload.Float64
		if v.BayLengthMM <= 0 || v.BayWidthMM <= 0 || v.BayHeightMM <= 0 {
			continue
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Service) optimizeInput(ctx context.Context, tenantID string, req OptimizeRequest) (OptimizeInput, *Plan, error) {
	var (
		in       OptimizeInput
		srcPlan  *Plan
		vehicles = map[string]VehicleOption{}
		refs     = map[string]bool{}
	)

	if strings.TrimSpace(req.PlanID) != "" {
		plan, err := loadPlanWithItems(ctx, s.db, tenantID, req.PlanID)
		if err != nil {
			return in, nil, err
		}
		srcPlan = plan
		if req.IncludePlanItems {
			for _, it := range plan.Items {
				c := CandidateFromItem(it)
				if refs[c.Reference] {
					continue
				}
				refs[c.Reference] = true
				in.Candidates = append(in.Candidates, c)
			}
		}
		if len(req.VehicleIDs) == 0 && len(req.Vehicles) == 0 && plan.BayLengthMM != nil &&
			plan.BayWidthMM != nil && plan.BayHeightMM != nil && *plan.BayLengthMM > 0 && *plan.BayWidthMM > 0 && *plan.BayHeightMM > 0 {
			id := plan.VehicleID
			if id == "" {
				id = "plan:" + plan.ID
			}
			opt := VehicleOption{
				ID:          id,
				BayCode:     plan.BayCode,
				BayLengthMM: *plan.BayLengthMM,
				BayWidthMM:  *plan.BayWidthMM,
				BayHeightMM: *plan.BayHeightMM,
			}
			if plan.MaxPayloadKG != nil {
				opt.MaxPayloadKG = *plan.MaxPayloadKG
			}
			vehicles[opt.ID] = opt
		}
	}

	for _, id := range req.BookingIDs {
		id = strings.TrimSpace(id)
		if id == "" || refs["booking:"+id] {
			continue
		}
		c := Candidate{Reference: "booking:" + id, SourceType: SourceBooking, SourceBookingID: id}
		var number string
		var weight sql.NullFloat64
		err := s.db.QueryRowContext(ctx,
			`SELECT booking_number, cargo_weight FROM bookings WHERE tenant_id = $1 AND id = $2`,
			tenantID, id).Scan(&number, &weight)
		if errors.Is(err, sql.ErrNoRows) {
			return in, nil, ErrNotFound
		}
		if err != nil {
			return in, nil, err
		}
		c.HandlingUnitCode = number
		c.Description = "Booking " + number
		if weight.Valid {
			c.WeightKG = weight.Float64
		}
		refs[c.Reference] = true
		in.Candidates = append(in.Candidates, c)
	}

	for _, id := range req.STOIDs {
		id = strings.TrimSpace(id)
		if id == "" || refs["sto:"+id] {
			continue
		}
		c := Candidate{Reference: "sto:" + id, SourceType: SourceSTO, SourceSTOID: id}
		var number, material, desc, uom string
		var qty float64
		err := s.db.QueryRowContext(ctx,
			`SELECT sto_number, material_code, material_description, quantity, uom
			 FROM stock_transfer_orders WHERE tenant_id = $1 AND id = $2`,
			tenantID, id).Scan(&number, &material, &desc, &qty, &uom)
		if errors.Is(err, sql.ErrNoRows) {
			return in, nil, ErrNotFound
		}
		if err != nil {
			return in, nil, err
		}
		c.HandlingUnitCode = number
		c.MaterialCode = material
		c.Description = desc
		// Only kg is a real weight; other units stay weightless and need
		// explicit dimensions/weight from the caller.
		if strings.EqualFold(uom, "kg") {
			c.WeightKG = qty
		}
		refs[c.Reference] = true
		in.Candidates = append(in.Candidates, c)
	}

	for _, id := range req.VehicleIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		var (
			v          VehicleOption
			reg        string
			bayL, bayW sql.NullInt64
			bayH       sql.NullInt64
			payload    sql.NullFloat64
		)
		err := s.db.QueryRowContext(ctx,
			`SELECT v.id, COALESCE(v.registration_number, ''), p.cargo_length_mm, p.cargo_width_mm,
				p.cargo_height_mm, COALESCE(p.payload_capacity_kg, 0)
			 FROM vehicle_load_profiles p
			 JOIN vehicles v ON v.id = p.vehicle_id AND v.tenant_id = p.tenant_id
			 WHERE p.tenant_id = $1 AND p.vehicle_id = $2`, tenantID, id).
			Scan(&v.ID, &reg, &bayL, &bayW, &bayH, &payload)
		if errors.Is(err, sql.ErrNoRows) {
			return in, nil, fmt.Errorf("%w: vehicle %s", ErrNotFound, id)
		}
		if err != nil {
			return in, nil, err
		}
		v.BayCode = reg
		v.BayLengthMM = float64(bayL.Int64)
		v.BayWidthMM = float64(bayW.Int64)
		v.BayHeightMM = float64(bayH.Int64)
		v.MaxPayloadKG = payload.Float64
		vehicles[v.ID] = v
	}
	for _, v := range req.Vehicles {
		vehicles[strings.TrimSpace(v.ID)] = v
	}
	for _, v := range vehicles {
		in.Vehicles = append(in.Vehicles, v)
	}
	// Stable order regardless of map iteration.
	sortVehicleOptions(in.Vehicles)
	for _, c := range req.Candidates {
		if refs[c.Reference] {
			continue
		}
		refs[c.Reference] = true
		in.Candidates = append(in.Candidates, c)
	}
	return in, srcPlan, nil
}

func sortVehicleOptions(vs []VehicleOption) {
	sort.SliceStable(vs, func(i, j int) bool { return vs[i].ID < vs[j].ID })
}

// Optimize loads the referenced consignments/vehicles and returns the packing
// suggestion. It never writes.
func (s *Service) Optimize(ctx context.Context, tenantID string, req OptimizeRequest) (*OptimizeResult, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	in, _, err := s.optimizeInput(ctx, tenantID, req)
	if err != nil {
		return nil, err
	}
	res := Optimize(in)
	return &res, nil
}

// ApplyOptimization runs the optimizer and writes the chosen vehicle's
// suggestion as a normal DRAFT plan through the existing service paths. A new
// plan is always created; the source plan is never mutated.
func (s *Service) ApplyOptimization(ctx context.Context, tenantID string, req OptimizeRequest, vehicleID string) (*Plan, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, ErrTenantRequired
	}
	in, srcPlan, err := s.optimizeInput(ctx, tenantID, req)
	if err != nil {
		return nil, err
	}
	res := Optimize(in)

	var (
		sug  *VehicleSuggestion
		veh  VehicleOption
		have bool
	)
	for i := range res.Vehicles {
		if vehicleID == "" || res.Vehicles[i].VehicleID == vehicleID {
			sug = &res.Vehicles[i]
			break
		}
	}
	if sug == nil || len(sug.Items) == 0 {
		return nil, fmt.Errorf("%w: optimizer has no placement for the selected vehicle", ErrInvalidItem)
	}
	for _, v := range in.Vehicles {
		if v.ID == sug.VehicleID {
			veh, have = v, true
			break
		}
	}
	if !have {
		return nil, fmt.Errorf("%w: unknown vehicle %s", ErrInvalidItem, sug.VehicleID)
	}

	notes := "Optimized load"
	if srcPlan != nil {
		notes = "Optimized from " + srcPlan.PlanNumber
	}
	createdBy := ""
	if srcPlan != nil {
		createdBy = srcPlan.CreatedBy
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	bayLen, bayW, bayH := veh.BayLengthMM, veh.BayWidthMM, veh.BayHeightMM
	var payload *float64
	if veh.MaxPayloadKG > 0 {
		v := veh.MaxPayloadKG
		payload = &v
	}
	plan, err := s.createPlanTx(ctx, tx, tenantID, CreatePlanInput{
		VehicleID:    veh.ID,
		BayCode:      veh.BayCode,
		BayLengthMM:  &bayLen,
		BayWidthMM:   &bayW,
		BayHeightMM:  &bayH,
		MaxPayloadKG: payload,
		Notes:        notes,
		CreatedBy:    createdBy,
	})
	if err != nil {
		return nil, err
	}
	for _, it := range sug.Items {
		if _, err := s.addItemTx(ctx, tx, tenantID, plan.ID, it.ItemInput()); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetPlan(ctx, tenantID, plan.ID)
}
