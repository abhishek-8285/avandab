// Package loadplan builds and sequences vehicle loads.
//
// A plan snapshots the bay envelope of a vehicle (vehicle_load_profiles),
// carries one row per placed handling unit and validates every placement in
// millimetres: bay bounds, AABB collisions, stacking support and rotation.
package loadplan

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Status is the persisted load plan lifecycle state. The DB CHECK is the
// authoritative vocabulary; PLANNING maps to "loading" and DISPATCHED to
// "loaded" in the operator workflow.
type Status string

const (
	StatusDraft      Status = "DRAFT"
	StatusPlanning   Status = "PLANNING"
	StatusPlanned    Status = "PLANNED"
	StatusDispatched Status = "DISPATCHED"
	StatusInTransit  Status = "IN_TRANSIT"
	StatusCompleted  Status = "COMPLETED"
	StatusCancelled  Status = "CANCELLED"
)

// SourceType is where a handling unit came from.
type SourceType string

const (
	SourceBooking SourceType = "BOOKING"
	SourceSTO     SourceType = "STO"
	SourceManual  SourceType = "MANUAL"
)

var (
	ErrTenantRequired    = errors.New("tenant is required")
	ErrNotFound          = errors.New("load plan not found")
	ErrLivePlanExists    = errors.New("trip already has a live load plan")
	ErrInvalidTransition = errors.New("invalid load plan status transition")
	ErrOutOfBounds       = errors.New("item outside the bay envelope")
	ErrCollision         = errors.New("item overlaps another placed item")
	ErrUnsupportedStack  = errors.New("item stack level has no supporting item")
	ErrInvalidRotation   = errors.New("rotation must be 0, 90, 180 or 270")
	ErrInvalidItem       = errors.New("invalid load plan item")
)

// Terminal reports whether the plan is finished and no longer counts as live.
func (s Status) Terminal() bool {
	return s == StatusCompleted || s == StatusCancelled
}

var statusTransitions = map[Status][]Status{
	StatusDraft:      {StatusPlanning, StatusCancelled},
	StatusPlanning:   {StatusPlanned, StatusCancelled},
	StatusPlanned:    {StatusDispatched, StatusCancelled},
	StatusDispatched: {StatusInTransit, StatusCancelled},
	StatusInTransit:  {StatusCompleted, StatusCancelled},
}

// CanTransition reports whether from -> to is an allowed lifecycle move.
func CanTransition(from, to Status) bool {
	for _, next := range statusTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// NextStatuses lists the legal follow-up states for the UI.
func NextStatuses(from Status) []Status {
	return statusTransitions[from]
}

// ParseStatus normalizes a user supplied status.
func ParseStatus(raw string) (Status, error) {
	s := Status(strings.ToUpper(strings.TrimSpace(raw)))
	switch s {
	case StatusDraft, StatusPlanning, StatusPlanned, StatusDispatched, StatusInTransit, StatusCompleted, StatusCancelled:
		return s, nil
	}
	return "", fmt.Errorf("%w: %q", ErrInvalidTransition, raw)
}

// Plan is one load_plans row plus its placed items.
type Plan struct {
	ID                string     `json:"id"`
	TenantID          string     `json:"tenant_id"`
	PlanNumber        string     `json:"plan_number"`
	Status            Status     `json:"status"`
	FacilityID        string     `json:"facility_id,omitempty"`
	BayCode           string     `json:"bay_code"`
	BayLengthMM       *float64   `json:"bay_length_mm,omitempty"`
	BayWidthMM        *float64   `json:"bay_width_mm,omitempty"`
	BayHeightMM       *float64   `json:"bay_height_mm,omitempty"`
	MaxPayloadKG      *float64   `json:"max_payload_kg,omitempty"`
	PayloadWeightKG   float64    `json:"payload_weight_kg"`
	PayloadVolumeM3   float64    `json:"payload_volume_m3"`
	UtilizationPct    float64    `json:"utilization_pct"`
	UtilizationRawPct float64    `json:"utilization_raw_pct"`
	Overload          bool       `json:"overload"`
	TripID            string     `json:"trip_id,omitempty"`
	VehicleID         string     `json:"vehicle_id,omitempty"`
	Notes             string     `json:"notes"`
	CreatedBy         string     `json:"created_by,omitempty"`
	PlannedAt         *time.Time `json:"planned_at,omitempty"`
	DispatchedAt      *time.Time `json:"dispatched_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	Items             []Item     `json:"items,omitempty"`
}

// Item is one handling unit placed in a plan.
type Item struct {
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	LoadPlanID       string     `json:"load_plan_id"`
	HandlingUnitCode string     `json:"handling_unit_code"`
	SourceType       SourceType `json:"source_type"`
	SourceBookingID  string     `json:"source_booking_id,omitempty"`
	SourceSTOID      string     `json:"source_sto_id,omitempty"`
	MaterialCode     string     `json:"material_code"`
	Description      string     `json:"description"`
	LengthMM         float64    `json:"length_mm"`
	WidthMM          float64    `json:"width_mm"`
	HeightMM         float64    `json:"height_mm"`
	WeightKG         float64    `json:"weight_kg"`
	PositionXMM      float64    `json:"position_x_mm"`
	PositionYMM      float64    `json:"position_y_mm"`
	PositionZMM      float64    `json:"position_z_mm"`
	RotationDeg      int        `json:"rotation_deg"`
	StackLevel       int        `json:"stack_level"`
	UnloadSequence   int        `json:"unload_sequence"`
	CreatedAt        time.Time  `json:"created_at"`
}

// Placement is the movable part of an item. Zero dimensions keep the current
// size, so a booking item with no known dimensions can be sized on re-place.
type Placement struct {
	PositionXMM float64 `json:"position_x_mm"`
	PositionYMM float64 `json:"position_y_mm"`
	PositionZMM float64 `json:"position_z_mm"`
	RotationDeg int     `json:"rotation_deg"`
	StackLevel  int     `json:"stack_level"`
	LengthMM    float64 `json:"length_mm,omitempty"`
	WidthMM     float64 `json:"width_mm,omitempty"`
	HeightMM    float64 `json:"height_mm,omitempty"`
}

// ItemInput is the add-item request.
type ItemInput struct {
	HandlingUnitCode string     `json:"handling_unit_code"`
	SourceType       SourceType `json:"source_type"`
	SourceBookingID  string     `json:"source_booking_id,omitempty"`
	SourceSTOID      string     `json:"source_sto_id,omitempty"`
	MaterialCode     string     `json:"material_code"`
	Description      string     `json:"description"`
	LengthMM         float64    `json:"length_mm"`
	WidthMM          float64    `json:"width_mm"`
	HeightMM         float64    `json:"height_mm"`
	WeightKG         float64    `json:"weight_kg"`
	Placement
}

// Stop is the subset of trip_stops needed for unload sequencing.
type Stop struct {
	ID       string `json:"id"`
	Sequence int    `json:"sequence"`
	Type     string `json:"type"`
	Name     string `json:"name"`
}

// TripOption feeds the "create from trip" picker.
type TripOption struct {
	ID         string `json:"id"`
	TripNumber string `json:"trip_number"`
	Status     string `json:"status"`
	VehicleID  string `json:"vehicle_id,omitempty"`
	BookingID  string `json:"booking_id,omitempty"`
}

// Utilization is the computed payload envelope. RawPct may exceed 100; the
// persisted column is capped by a DB CHECK, so StoredPct is the clamped value
// and Overload carries the uncapped truth.
type Utilization struct {
	VolumeM3  float64 `json:"volume_m3"`
	WeightKG  float64 `json:"weight_kg"`
	VolumePct float64 `json:"volume_pct"`
	WeightPct float64 `json:"weight_pct"`
	RawPct    float64 `json:"raw_pct"`
	StoredPct float64 `json:"stored_pct"`
	Overload  bool    `json:"overload"`
}

// SequenceGroup is one stop's unload bucket.
type SequenceGroup struct {
	StopSequence int    `json:"stop_sequence"`
	StopName     string `json:"stop_name"`
	StopType     string `json:"stop_type"`
	Items        []Item `json:"items"`
}

const geomEpsilon = 1e-6

// NormalizeRotation accepts any multiple of 90 degrees and folds it into
// [0, 360). Anything else is rejected.
func NormalizeRotation(deg int) (int, error) {
	d := ((deg % 360) + 360) % 360
	switch d {
	case 0, 90, 180, 270:
		return d, nil
	}
	return 0, ErrInvalidRotation
}

// Footprint returns the floor projection after rotation.
func Footprint(length, width float64, rotation int) (float64, float64) {
	if rotation == 90 || rotation == 270 {
		return width, length
	}
	return length, width
}

// Footprint returns the item's rotated floor projection.
func (it Item) Footprint() (float64, float64) {
	return Footprint(it.LengthMM, it.WidthMM, it.RotationDeg)
}

// TopMM is the top face height above the bay floor.
func (it Item) TopMM() float64 { return it.PositionZMM + it.HeightMM }

func overlaps1D(a0, a1, b0, b1 float64) bool {
	return a0 < b1-geomEpsilon && b0 < a1-geomEpsilon
}

// collides is a simple 3D AABB test in millimetres. Boxes sharing a face do
// not collide; boxes on the same stack level always collide on a 2D overlap.
func collides(a, b Item) bool {
	afl, afw := a.Footprint()
	bfl, bfw := b.Footprint()
	if !overlaps1D(a.PositionXMM, a.PositionXMM+afl, b.PositionXMM, b.PositionXMM+bfl) {
		return false
	}
	if !overlaps1D(a.PositionYMM, a.PositionYMM+afw, b.PositionYMM, b.PositionYMM+bfw) {
		return false
	}
	if a.StackLevel == b.StackLevel {
		return true
	}
	return overlaps1D(a.PositionZMM, a.TopMM(), b.PositionZMM, b.TopMM())
}

// ValidatePlacement checks rotation, bay bounds, stack support and collisions
// for candidate against every other item in the plan (by ID).
func (p *Plan) ValidatePlacement(candidate Item) error {
	rot, err := NormalizeRotation(candidate.RotationDeg)
	if err != nil {
		return err
	}
	candidate.RotationDeg = rot
	if candidate.StackLevel < 0 {
		return fmt.Errorf("%w: negative stack level", ErrInvalidItem)
	}
	if candidate.LengthMM < 0 || candidate.WidthMM < 0 || candidate.HeightMM < 0 || candidate.WeightKG < 0 {
		return fmt.Errorf("%w: negative dimension or weight", ErrInvalidItem)
	}
	for _, v := range []float64{candidate.LengthMM, candidate.WidthMM, candidate.HeightMM, candidate.WeightKG,
		candidate.PositionXMM, candidate.PositionYMM, candidate.PositionZMM} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("%w: non-finite measure", ErrInvalidItem)
		}
	}
	if candidate.PositionXMM < -geomEpsilon || candidate.PositionYMM < -geomEpsilon || candidate.PositionZMM < -geomEpsilon {
		return fmt.Errorf("%w: negative position", ErrOutOfBounds)
	}

	fl, fw := candidate.Footprint()
	if p.BayLengthMM != nil && candidate.PositionXMM+fl > *p.BayLengthMM+geomEpsilon {
		return fmt.Errorf("%w: x %.1f + %.1f > bay %.1f", ErrOutOfBounds, candidate.PositionXMM, fl, *p.BayLengthMM)
	}
	if p.BayWidthMM != nil && candidate.PositionYMM+fw > *p.BayWidthMM+geomEpsilon {
		return fmt.Errorf("%w: y %.1f + %.1f > bay %.1f", ErrOutOfBounds, candidate.PositionYMM, fw, *p.BayWidthMM)
	}
	if p.BayHeightMM != nil && candidate.TopMM() > *p.BayHeightMM+geomEpsilon {
		return fmt.Errorf("%w: z %.1f + %.1f > bay %.1f", ErrOutOfBounds, candidate.PositionZMM, candidate.HeightMM, *p.BayHeightMM)
	}

	if candidate.StackLevel == 0 {
		if math.Abs(candidate.PositionZMM) > geomEpsilon {
			return fmt.Errorf("%w: level 0 must sit on the floor", ErrUnsupportedStack)
		}
	} else {
		supported := false
		for _, other := range p.Items {
			if other.ID == candidate.ID || other.StackLevel != candidate.StackLevel-1 || other.HeightMM <= 0 {
				continue
			}
			ofl, ofw := other.Footprint()
			if math.Abs(other.TopMM()-candidate.PositionZMM) <= geomEpsilon &&
				other.PositionXMM <= candidate.PositionXMM+geomEpsilon &&
				other.PositionYMM <= candidate.PositionYMM+geomEpsilon &&
				other.PositionXMM+ofl >= candidate.PositionXMM+fl-geomEpsilon &&
				other.PositionYMM+ofw >= candidate.PositionYMM+fw-geomEpsilon {
				supported = true
				break
			}
		}
		if !supported {
			return fmt.Errorf("%w: level %d at z %.1f", ErrUnsupportedStack, candidate.StackLevel, candidate.PositionZMM)
		}
	}

	for _, other := range p.Items {
		if other.ID == candidate.ID {
			continue
		}
		if collides(candidate, other) {
			label := other.HandlingUnitCode
			if label == "" {
				label = other.ID
			}
			return fmt.Errorf("%w: %s", ErrCollision, label)
		}
	}
	return nil
}

// ValidateAll re-validates every item against the plan. Moves and removals
// use it so a base cannot slide out from under a stacked unit.
func (p *Plan) ValidateAll() error {
	for _, it := range p.Items {
		if err := p.ValidatePlacement(it); err != nil {
			return err
		}
	}
	return nil
}

// VolumeM3 is the sum of the placed item envelopes.
func (p *Plan) VolumeM3() float64 {
	var total float64
	for _, it := range p.Items {
		total += it.LengthMM * it.WidthMM * it.HeightMM / 1e9
	}
	return total
}

// WeightKG is the sum of the placed item weights.
func (p *Plan) WeightKG() float64 {
	var total float64
	for _, it := range p.Items {
		total += it.WeightKG
	}
	return total
}

// Utilization recomputes volume and weight fill. Overload is true when either
// exceeds capacity; the persisted percentage stays clamped at 100.
func (p *Plan) Utilization() Utilization {
	u := Utilization{VolumeM3: p.VolumeM3(), WeightKG: p.WeightKG()}
	if p.BayLengthMM != nil && p.BayWidthMM != nil && p.BayHeightMM != nil {
		capacity := *p.BayLengthMM * *p.BayWidthMM * *p.BayHeightMM / 1e9
		if capacity > 0 {
			u.VolumePct = u.VolumeM3 / capacity * 100
		}
	}
	if p.MaxPayloadKG != nil && *p.MaxPayloadKG > 0 {
		u.WeightPct = u.WeightKG / *p.MaxPayloadKG * 100
	}
	u.RawPct = math.Max(u.VolumePct, u.WeightPct)
	u.Overload = u.RawPct > 100+geomEpsilon
	u.StoredPct = math.Min(100, u.RawPct)
	return u
}

// ApplyUtilization writes the computed envelope back onto the plan.
func (p *Plan) ApplyUtilization() Utilization {
	u := p.Utilization()
	p.PayloadVolumeM3 = u.VolumeM3
	p.PayloadWeightKG = u.WeightKG
	p.UtilizationPct = u.StoredPct
	p.UtilizationRawPct = u.RawPct
	p.Overload = u.Overload
	return u
}

// BuildSequence orders items by trip stop order and LIFO within each stop.
//
// unload_sequence encodes the target stop as stopSeq*1000 + rank, so the
// target survives a recompute: an existing valid stop prefix is kept, while
// a fresh item is routed by source (booking -> first drop stop, STO/manual ->
// final stop). Ranks are LIFO: higher stack level, then newer, unloads first.
func BuildSequence(items []Item, stops []Stop) []SequenceGroup {
	ordered := append([]Stop(nil), stops...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Sequence < ordered[j].Sequence })
	bySeq := make(map[int]Stop, len(ordered))
	for _, s := range ordered {
		bySeq[s.Sequence] = s
	}

	type bucket struct {
		stop  Stop
		items []Item
	}
	buckets := map[int]*bucket{}
	for _, s := range ordered {
		buckets[s.Sequence] = &bucket{stop: s}
	}

	for _, it := range items {
		target := 0
		if hint := it.UnloadSequence / 1000; hint > 0 {
			if _, ok := bySeq[hint]; ok {
				target = hint
			}
		}
		if target == 0 {
			target = defaultStop(it, ordered)
		}
		if target == 0 {
			// No trip stops: one unassigned bucket.
			if buckets[0] == nil {
				buckets[0] = &bucket{stop: Stop{Sequence: 0, Name: "Unassigned"}}
			}
		}
		it.UnloadSequence = target // rank assigned below
		buckets[target].items = append(buckets[target].items, it)
	}

	groups := make([]SequenceGroup, 0, len(buckets))
	for _, b := range buckets {
		if len(b.items) == 0 {
			continue
		}
		sort.SliceStable(b.items, func(i, j int) bool {
			if b.items[i].StackLevel != b.items[j].StackLevel {
				return b.items[i].StackLevel > b.items[j].StackLevel
			}
			if !b.items[i].CreatedAt.Equal(b.items[j].CreatedAt) {
				return b.items[i].CreatedAt.After(b.items[j].CreatedAt)
			}
			return b.items[i].ID > b.items[j].ID
		})
		for rank := range b.items {
			b.items[rank].UnloadSequence = b.stop.Sequence*1000 + rank + 1
		}
		groups = append(groups, SequenceGroup{
			StopSequence: b.stop.Sequence,
			StopName:     b.stop.Name,
			StopType:     b.stop.Type,
			Items:        b.items,
		})
	}
	sort.SliceStable(groups, func(i, j int) bool {
		// Unassigned (0) last, otherwise stop order.
		a, b := groups[i].StopSequence, groups[j].StopSequence
		if a == 0 {
			return false
		}
		if b == 0 {
			return true
		}
		return a < b
	})
	return groups
}

func defaultStop(it Item, stops []Stop) int {
	if len(stops) == 0 {
		return 0
	}
	if it.SourceType == SourceBooking {
		for _, s := range stops {
			if s.Type == "drop" {
				return s.Sequence
			}
		}
		for _, s := range stops {
			if s.Type != "pickup" {
				return s.Sequence
			}
		}
	}
	return stops[len(stops)-1].Sequence
}
