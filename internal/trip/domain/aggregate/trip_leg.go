package aggregate

import (
	"errors"
	"fmt"
	"strings"
)

// LegType classifies a trip row as the primary job or a sub-leg executed
// under it (secondary job). Stored as text; the database column defaults to
// "primary" so pre-existing rows stay primary jobs.
type LegType string

const (
	LegTypePrimary       LegType = "primary"
	LegTypeFeeder        LegType = "feeder"
	LegTypeOnward        LegType = "onward"
	LegTypeShuttle       LegType = "shuttle"
	LegTypeTransshipment LegType = "transshipment"
	LegTypeReturn        LegType = "return"
)

// AllLegTypes is the rollup dimension order (primary first).
var AllLegTypes = []LegType{
	LegTypePrimary, LegTypeFeeder, LegTypeOnward,
	LegTypeShuttle, LegTypeTransshipment, LegTypeReturn,
}

// IsSecondary reports whether lt is one of the sub-leg types.
func (lt LegType) IsSecondary() bool {
	switch lt {
	case LegTypeFeeder, LegTypeOnward, LegTypeShuttle, LegTypeTransshipment, LegTypeReturn:
		return true
	default:
		return false
	}
}

// Valid reports whether lt is a known leg type.
func (lt LegType) Valid() bool {
	return lt == LegTypePrimary || lt.IsSecondary()
}

// ParseLegType normalises and validates a leg type. Empty means primary, the
// database default.
func ParseLegType(raw string) (LegType, error) {
	lt := LegType(strings.ToLower(strings.TrimSpace(raw)))
	if lt == "" {
		return LegTypePrimary, nil
	}
	if !lt.Valid() {
		return "", fmt.Errorf("invalid leg type %q", raw)
	}
	return lt, nil
}

// ParseSecondaryLegType is ParseLegType for a leg creation: primary is not a
// leg type, a leg always hangs under a primary trip.
func ParseSecondaryLegType(raw string) (LegType, error) {
	lt, err := ParseLegType(raw)
	if err != nil {
		return "", err
	}
	if !lt.IsSecondary() {
		return "", errors.New("leg type must be one of feeder, onward, shuttle, transshipment, return")
	}
	return lt, nil
}

// IsPrimary reports whether the trip is a primary job (not a sub-leg).
func (t *TripAggregate) IsPrimary() bool {
	return (t.LegType == "" || t.LegType == LegTypePrimary) && t.ParentTripID == nil
}

// AttachToParent turns this trip into a secondary leg of parent. It rejects
// self-parenting, cross-tenant parents, nested legs (parent must be primary)
// and re-attaching an already attached leg. Cycle detection across an
// existing corrupt chain needs the repository and lives in the use case.
func (t *TripAggregate) AttachToParent(parent *TripAggregate, legType LegType, sequence int) error {
	if parent == nil {
		return errors.New("parent trip is required")
	}
	if string(parent.ID) == string(t.ID) {
		return errors.New("a trip cannot be its own parent")
	}
	if parent.TenantID != t.TenantID {
		return errors.New("parent trip belongs to a different tenant")
	}
	if !parent.IsPrimary() {
		return errors.New("parent trip must be a primary trip")
	}
	if t.ParentTripID != nil {
		return errors.New("trip is already a secondary leg")
	}
	if !legType.IsSecondary() {
		return errors.New("leg type must be a secondary leg type")
	}
	if sequence < 1 {
		return errors.New("leg sequence must be >= 1")
	}
	parentID := string(parent.ID)
	t.ParentTripID = &parentID
	t.LegType = legType
	t.LegSequence = sequence
	return nil
}
