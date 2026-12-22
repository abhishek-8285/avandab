package loadplan

import (
	"math"
	"sort"
	"strings"
)

// Fill-rate optimizer.
//
// Deterministic heuristic, no ML:
//  1. Candidates are ordered by volume desc, weight desc, reference asc.
//  2. Greedy phase: each candidate is best-fit placed in the vehicle where the
//     placement leaves the least free volume (ties: least free payload, then
//     vehicle id). Inside a bay the placement enumerator tries the floor and
//     up to optimizerMaxStack stack levels, rotations 0/90, at bottom-left
//     anchor points derived from already placed boxes.
//  3. Bounded backtracking: the unplaced tail is re-explored depth-first with
//     a fixed node budget, keeping the state with the largest loaded volume.
//     The budget makes the result deterministic and bounds the worst case.
//
// Every placement is validated by Plan.ValidatePlacement (bay envelope, AABB
// collision, stacking support, rotation) and by the payload ceiling, so the
// output is always a legal load plan. Zero-dimension candidates are treated as
// weight-only cargo (geometry unknown) and still count against payload.

const (
	optimizerMaxStack        = 3
	optimizerNodeBudget      = 512
	optimizerMaxAxisPosition = 16
)

// Candidate is one consignment offered to the optimizer.
type Candidate struct {
	Reference        string     `json:"reference"`
	HandlingUnitCode string     `json:"handling_unit_code,omitempty"`
	SourceType       SourceType `json:"source_type,omitempty"`
	SourceBookingID  string     `json:"source_booking_id,omitempty"`
	SourceSTOID      string     `json:"source_sto_id,omitempty"`
	MaterialCode     string     `json:"material_code,omitempty"`
	Description      string     `json:"description,omitempty"`
	LengthMM         float64    `json:"length_mm"`
	WidthMM          float64    `json:"width_mm"`
	HeightMM         float64    `json:"height_mm"`
	WeightKG         float64    `json:"weight_kg"`
}

// VolumeM3 is the candidate's box volume.
func (c Candidate) VolumeM3() float64 {
	return c.LengthMM * c.WidthMM * c.HeightMM / 1e9
}

// VehicleOption is one bay envelope offered to the optimizer.
type VehicleOption struct {
	ID           string  `json:"id"`
	BayCode      string  `json:"bay_code,omitempty"`
	BayLengthMM  float64 `json:"bay_length_mm"`
	BayWidthMM   float64 `json:"bay_width_mm"`
	BayHeightMM  float64 `json:"bay_height_mm"`
	MaxPayloadKG float64 `json:"max_payload_kg"`
}

func (v VehicleOption) capacityM3() float64 {
	return v.BayLengthMM * v.BayWidthMM * v.BayHeightMM / 1e9
}

// OptimizeInput is the pure optimizer request.
type OptimizeInput struct {
	Candidates []Candidate
	Vehicles   []VehicleOption
}

// SuggestedItem is one placed consignment in the suggestion.
type SuggestedItem struct {
	Reference        string     `json:"reference"`
	HandlingUnitCode string     `json:"handling_unit_code,omitempty"`
	SourceType       SourceType `json:"source_type,omitempty"`
	SourceBookingID  string     `json:"source_booking_id,omitempty"`
	SourceSTOID      string     `json:"source_sto_id,omitempty"`
	MaterialCode     string     `json:"material_code,omitempty"`
	Description      string     `json:"description,omitempty"`
	LengthMM         float64    `json:"length_mm"`
	WidthMM          float64    `json:"width_mm"`
	HeightMM         float64    `json:"height_mm"`
	WeightKG         float64    `json:"weight_kg"`
	PositionXMM      float64    `json:"position_x_mm"`
	PositionYMM      float64    `json:"position_y_mm"`
	PositionZMM      float64    `json:"position_z_mm"`
	RotationDeg      int        `json:"rotation_deg"`
	StackLevel       int        `json:"stack_level"`
}

// ItemInput converts a suggestion into the normal add-item request.
func (s SuggestedItem) ItemInput() ItemInput {
	return ItemInput{
		HandlingUnitCode: s.HandlingUnitCode,
		SourceType:       s.SourceType,
		SourceBookingID:  s.SourceBookingID,
		SourceSTOID:      s.SourceSTOID,
		MaterialCode:     s.MaterialCode,
		Description:      s.Description,
		LengthMM:         s.LengthMM,
		WidthMM:          s.WidthMM,
		HeightMM:         s.HeightMM,
		WeightKG:         s.WeightKG,
		Placement: Placement{
			PositionXMM: s.PositionXMM,
			PositionYMM: s.PositionYMM,
			PositionZMM: s.PositionZMM,
			RotationDeg: s.RotationDeg,
			StackLevel:  s.StackLevel,
		},
	}
}

// VehicleSuggestion is the packed result for one vehicle.
type VehicleSuggestion struct {
	VehicleID     string          `json:"vehicle_id"`
	BayCode       string          `json:"bay_code,omitempty"`
	Items         []SuggestedItem `json:"items"`
	WeightKG      float64         `json:"weight_kg"`
	VolumeM3      float64         `json:"volume_m3"`
	VolumePct     float64         `json:"volume_pct"`
	WeightPct     float64         `json:"weight_pct"`
	FillPct       float64         `json:"fill_pct"`
	EmptyVolumeM3 float64         `json:"empty_volume_m3"`
	Overload      bool            `json:"overload"`
}

// UnassignedCandidate explains why a consignment stayed off the plan.
type UnassignedCandidate struct {
	Reference string `json:"reference"`
	Reason    string `json:"reason"`
}

// OptimizeResult is the suggestion preview.
type OptimizeResult struct {
	Algorithm     string                `json:"algorithm"`
	Vehicles      []VehicleSuggestion   `json:"vehicles"`
	Unassigned    []UnassignedCandidate `json:"unassigned,omitempty"`
	TotalVolumeM3 float64               `json:"total_volume_m3"`
	TotalWeightKG float64               `json:"total_weight_kg"`
	VehiclesUsed  int                   `json:"vehicles_used"`
	VolumeFillPct float64               `json:"volume_fill_pct"`
	WeightFillPct float64               `json:"weight_fill_pct"`
	NodesExplored int                   `json:"nodes_explored"`
}

type optimizerVehicle struct {
	opt  VehicleOption
	plan Plan
}

type fillOptimizer struct {
	vehicles   []optimizerVehicle
	candidates []Candidate
	nodes      int
}

// Optimize packs candidates into the given vehicle bays.
func Optimize(in OptimizeInput) OptimizeResult {
	o := &fillOptimizer{}
	seenRef := map[string]bool{}
	for i, c := range in.Candidates {
		c.Reference = strings.TrimSpace(c.Reference)
		if c.Reference == "" {
			c.Reference = "candidate-" + itoa(i+1)
		}
		if seenRef[c.Reference] {
			continue
		}
		if !finiteNonNegative(c.LengthMM, c.WidthMM, c.HeightMM, c.WeightKG) {
			continue
		}
		if c.LengthMM == 0 && c.WidthMM == 0 && c.HeightMM == 0 && c.WeightKG == 0 {
			continue
		}
		if c.SourceType == "" {
			c.SourceType = SourceManual
		}
		seenRef[c.Reference] = true
		o.candidates = append(o.candidates, c)
	}
	for _, v := range in.Vehicles {
		v.ID = strings.TrimSpace(v.ID)
		if v.ID == "" || v.BayLengthMM <= 0 || v.BayWidthMM <= 0 || v.BayHeightMM <= 0 {
			continue
		}
		if v.MaxPayloadKG < 0 {
			continue
		}
		plan := Plan{
			TenantID:     "optimizer",
			BayCode:      v.BayCode,
			BayLengthMM:  float64Ptr(v.BayLengthMM),
			BayWidthMM:   float64Ptr(v.BayWidthMM),
			BayHeightMM:  float64Ptr(v.BayHeightMM),
			MaxPayloadKG: nil,
		}
		if v.MaxPayloadKG > 0 {
			plan.MaxPayloadKG = float64Ptr(v.MaxPayloadKG)
		}
		o.vehicles = append(o.vehicles, optimizerVehicle{opt: v, plan: plan})
	}

	res := OptimizeResult{Algorithm: "deterministic best-fit greedy + bounded backtracking"}
	if len(o.candidates) == 0 || len(o.vehicles) == 0 {
		for _, c := range o.candidates {
			res.Unassigned = append(res.Unassigned, UnassignedCandidate{Reference: c.Reference, Reason: "no vehicle bay available"})
		}
		return res
	}

	// Largest first: big boxes are the ones that fail to fit late.
	sort.SliceStable(o.candidates, func(i, j int) bool {
		vi, vj := o.candidates[i].VolumeM3(), o.candidates[j].VolumeM3()
		if math.Abs(vi-vj) > geomEpsilon {
			return vi > vj
		}
		if math.Abs(o.candidates[i].WeightKG-o.candidates[j].WeightKG) > geomEpsilon {
			return o.candidates[i].WeightKG > o.candidates[j].WeightKG
		}
		return o.candidates[i].Reference < o.candidates[j].Reference
	})

	var unplaced []Candidate
	for _, c := range o.candidates {
		bestVeh := -1
		var bestItem Item
		bestFreeVol := math.Inf(1)
		bestFreeWeight := math.Inf(1)
		bestID := ""
		for vi := range o.vehicles {
			it, ok := o.tryPlace(vi, c)
			if !ok {
				continue
			}
			freeVol, freeWeight := o.remainingAfter(vi, c, it)
			id := o.vehicles[vi].opt.ID
			if bestVeh == -1 || freeVol < bestFreeVol-geomEpsilon ||
				(math.Abs(freeVol-bestFreeVol) <= geomEpsilon && freeWeight < bestFreeWeight-geomEpsilon) ||
				(math.Abs(freeVol-bestFreeVol) <= geomEpsilon && math.Abs(freeWeight-bestFreeWeight) <= geomEpsilon && id < bestID) {
				bestVeh, bestItem, bestFreeVol, bestFreeWeight, bestID = vi, it, freeVol, freeWeight, id
			}
		}
		if bestVeh < 0 {
			unplaced = append(unplaced, c)
			continue
		}
		o.commit(bestVeh, bestItem)
	}

	o.backtrack(unplaced)

	placed := map[string]bool{}
	for vi := range o.vehicles {
		v := &o.vehicles[vi]
		if len(v.plan.Items) == 0 {
			continue
		}
		u := v.plan.Utilization()
		sug := VehicleSuggestion{
			VehicleID: v.opt.ID,
			BayCode:   v.opt.BayCode,
			WeightKG:  u.WeightKG,
			VolumeM3:  u.VolumeM3,
			VolumePct: u.VolumePct,
			WeightPct: u.WeightPct,
			FillPct:   u.RawPct,
			Overload:  u.Overload,
		}
		if cap := v.opt.capacityM3(); cap > 0 {
			sug.EmptyVolumeM3 = math.Max(0, cap-u.VolumeM3)
		}
		items := append([]Item(nil), v.plan.Items...)
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].StackLevel != items[j].StackLevel {
				return items[i].StackLevel < items[j].StackLevel
			}
			if math.Abs(items[i].PositionYMM-items[j].PositionYMM) > geomEpsilon {
				return items[i].PositionYMM < items[j].PositionYMM
			}
			if math.Abs(items[i].PositionXMM-items[j].PositionXMM) > geomEpsilon {
				return items[i].PositionXMM < items[j].PositionXMM
			}
			return items[i].ID < items[j].ID
		})
		for _, it := range items {
			placed[it.ID] = true
			sug.Items = append(sug.Items, suggestedFromItem(it))
		}
		res.Vehicles = append(res.Vehicles, sug)
		res.TotalVolumeM3 += sug.VolumeM3
		res.TotalWeightKG += sug.WeightKG
	}
	res.VehiclesUsed = len(res.Vehicles)
	res.NodesExplored = o.nodes

	var capVol, capWeight float64
	for _, sug := range res.Vehicles {
		for vi := range o.vehicles {
			if o.vehicles[vi].opt.ID != sug.VehicleID {
				continue
			}
			capVol += o.vehicles[vi].opt.capacityM3()
			capWeight += o.vehicles[vi].opt.MaxPayloadKG
		}
	}
	if capVol > 0 {
		res.VolumeFillPct = res.TotalVolumeM3 / capVol * 100
	}
	if capWeight > 0 {
		res.WeightFillPct = res.TotalWeightKG / capWeight * 100
	}

	for _, c := range o.candidates {
		if placed[c.Reference] {
			continue
		}
		res.Unassigned = append(res.Unassigned, UnassignedCandidate{
			Reference: c.Reference,
			Reason:    o.whyUnplaced(c),
		})
	}
	return res
}

func (o *fillOptimizer) whyUnplaced(c Candidate) string {
	rotationFits := false
	weightFits := false
	for _, v := range o.vehicles {
		for _, rot := range []int{0, 90} {
			fl, fw := Footprint(c.LengthMM, c.WidthMM, rot)
			if fl <= v.opt.BayLengthMM+geomEpsilon && fw <= v.opt.BayWidthMM+geomEpsilon &&
				c.HeightMM <= v.opt.BayHeightMM+geomEpsilon {
				rotationFits = true
			}
		}
		if v.opt.MaxPayloadKG <= 0 || c.WeightKG <= v.opt.MaxPayloadKG+geomEpsilon {
			weightFits = true
		}
	}
	switch {
	case !rotationFits:
		return "does not fit any bay"
	case !weightFits:
		return "exceeds every vehicle payload"
	default:
		return "no free space left"
	}
}

// tryPlace returns the best legal placement for c in vehicle vi, if any.
func (o *fillOptimizer) tryPlace(vi int, c Candidate) (Item, bool) {
	v := &o.vehicles[vi]
	if v.plan.MaxPayloadKG != nil && v.plan.WeightKG()+c.WeightKG > *v.plan.MaxPayloadKG+geomEpsilon {
		return Item{}, false
	}
	var best Item
	found := false
	consider := func(it Item) {
		if !found || betterPlacement(it, best) {
			best, found = it, true
		}
	}
	for _, rot := range []int{0, 90} {
		for _, pos := range floorPositions(&v.plan) {
			it := itemFromCandidate(c, pos[0], pos[1], 0, rot, 0)
			if err := v.plan.ValidatePlacement(it); err == nil {
				consider(it)
			}
		}
	}
	for level := 1; level <= optimizerMaxStack; level++ {
		for _, base := range v.plan.Items {
			if base.StackLevel != level-1 || base.HeightMM <= 0 {
				continue
			}
			for _, rot := range []int{0, 90} {
				it := itemFromCandidate(c, base.PositionXMM, base.PositionYMM, base.TopMM(), rot, level)
				if err := v.plan.ValidatePlacement(it); err == nil {
					consider(it)
				}
			}
		}
	}
	return best, found
}

func betterPlacement(a, b Item) bool {
	if a.StackLevel != b.StackLevel {
		return a.StackLevel < b.StackLevel
	}
	if math.Abs(a.PositionZMM-b.PositionZMM) > geomEpsilon {
		return a.PositionZMM < b.PositionZMM
	}
	if math.Abs(a.PositionYMM-b.PositionYMM) > geomEpsilon {
		return a.PositionYMM < b.PositionYMM
	}
	if math.Abs(a.PositionXMM-b.PositionXMM) > geomEpsilon {
		return a.PositionXMM < b.PositionXMM
	}
	return a.RotationDeg < b.RotationDeg
}

func itemFromCandidate(c Candidate, x, y, z float64, rot, level int) Item {
	return Item{
		ID:               c.Reference,
		HandlingUnitCode: c.HandlingUnitCode,
		SourceType:       c.SourceType,
		SourceBookingID:  c.SourceBookingID,
		SourceSTOID:      c.SourceSTOID,
		MaterialCode:     c.MaterialCode,
		Description:      c.Description,
		LengthMM:         c.LengthMM,
		WidthMM:          c.WidthMM,
		HeightMM:         c.HeightMM,
		WeightKG:         c.WeightKG,
		PositionXMM:      x,
		PositionYMM:      y,
		PositionZMM:      z,
		RotationDeg:      rot,
		StackLevel:       level,
	}
}

func suggestedFromItem(it Item) SuggestedItem {
	return SuggestedItem{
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
		PositionXMM:      it.PositionXMM,
		PositionYMM:      it.PositionYMM,
		PositionZMM:      it.PositionZMM,
		RotationDeg:      it.RotationDeg,
		StackLevel:       it.StackLevel,
	}
}

// floorPositions returns bottom-left anchor points: bay origin plus the edges
// of already placed boxes, capped so the enumeration stays bounded.
func floorPositions(plan *Plan) [][2]float64 {
	xs := []float64{0}
	ys := []float64{0}
	for _, it := range plan.Items {
		ifl, ifw := it.Footprint()
		xs = append(xs, it.PositionXMM, it.PositionXMM+ifl)
		ys = append(ys, it.PositionYMM, it.PositionYMM+ifw)
	}
	xs = uniqueSortedCapped(xs)
	ys = uniqueSortedCapped(ys)
	out := make([][2]float64, 0, len(xs)*len(ys))
	for _, y := range ys {
		for _, x := range xs {
			out = append(out, [2]float64{x, y})
		}
	}
	return out
}

func uniqueSortedCapped(vals []float64) []float64 {
	sort.Float64s(vals)
	out := vals[:0]
	for _, v := range vals {
		if len(out) == 0 || math.Abs(out[len(out)-1]-v) > geomEpsilon {
			out = append(out, v)
		}
	}
	if len(out) > optimizerMaxAxisPosition {
		out = out[:optimizerMaxAxisPosition]
	}
	return out
}

func (o *fillOptimizer) remainingAfter(vi int, c Candidate, it Item) (freeVol, freeWeight float64) {
	v := &o.vehicles[vi]
	freeVol = math.Inf(1)
	if cap := v.opt.capacityM3(); cap > 0 {
		freeVol = cap - (v.plan.VolumeM3() + it.LengthMM*it.WidthMM*it.HeightMM/1e9)
	}
	freeWeight = math.Inf(1)
	if v.opt.MaxPayloadKG > 0 {
		freeWeight = v.opt.MaxPayloadKG - (v.plan.WeightKG() + c.WeightKG)
	}
	return freeVol, freeWeight
}

func (o *fillOptimizer) commit(vi int, it Item) {
	o.vehicles[vi].plan.Items = append(o.vehicles[vi].plan.Items, it)
}

func (o *fillOptimizer) uncommit(vi int) {
	v := &o.vehicles[vi]
	v.plan.Items = v.plan.Items[:len(v.plan.Items)-1]
}

func (o *fillOptimizer) totalVolumeM3() float64 {
	var total float64
	for i := range o.vehicles {
		total += o.vehicles[i].plan.VolumeM3()
	}
	return total
}

// backtrack re-explores the unplaced tail with a fixed node budget and keeps
// the best loaded volume. Ties keep the earlier state, so output is stable.
func (o *fillOptimizer) backtrack(unplaced []Candidate) {
	if len(unplaced) == 0 {
		return
	}
	bestVolume := o.totalVolumeM3()
	best := o.snapshotItems()
	budget := optimizerNodeBudget
	var dfs func(i int)
	dfs = func(i int) {
		if budget <= 0 {
			return
		}
		if i == len(unplaced) {
			if v := o.totalVolumeM3(); v > bestVolume+geomEpsilon {
				bestVolume = v
				best = o.snapshotItems()
			}
			return
		}
		c := unplaced[i]
		for vi := range o.vehicles {
			it, ok := o.tryPlace(vi, c)
			if !ok {
				continue
			}
			o.commit(vi, it)
			o.nodes++
			budget--
			dfs(i + 1)
			o.uncommit(vi)
			if budget <= 0 {
				return
			}
		}
		budget--
		dfs(i + 1)
	}
	dfs(0)
	o.restoreItems(best)
}

func (o *fillOptimizer) snapshotItems() [][]Item {
	out := make([][]Item, len(o.vehicles))
	for i := range o.vehicles {
		out[i] = append([]Item(nil), o.vehicles[i].plan.Items...)
	}
	return out
}

func (o *fillOptimizer) restoreItems(snap [][]Item) {
	for i := range o.vehicles {
		o.vehicles[i].plan.Items = snap[i]
	}
}

func finiteNonNegative(vals ...float64) bool {
	for _, v := range vals {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return false
		}
	}
	return true
}

func float64Ptr(v float64) *float64 { return &v }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
