// Package assetops holds the trailer / machinery asset-class rules that sit
// on top of the vehicle master: classification guards, coupling invariants,
// odometer accumulation and engine-hour math.
package assetops

import (
	"errors"
	"fmt"
)

// AssetClass classifies a vehicle master row. Stored in vehicle_ops_profiles.
type AssetClass string

const (
	AssetClassPrimeMover AssetClass = "prime_mover"
	AssetClassTrailer    AssetClass = "trailer"
	AssetClassMachinery  AssetClass = "machinery"
)

// Machinery subtypes (asset_subtype).
const (
	SubtypeCrane     = "crane"
	SubtypeExcavator = "excavator"
	SubtypeDGSet     = "dg_set"
)

var (
	ErrNotTrailer       = errors.New("asset is not a trailer")
	ErrNotPrimeMover    = errors.New("asset is not a prime mover")
	ErrNotMachinery     = errors.New("asset is not machinery")
	ErrInvalidSubtype   = errors.New("invalid machinery subtype")
	ErrAlreadyCoupled   = errors.New("trailer or prime mover already has an active coupling")
	ErrNotCoupled       = errors.New("no active coupling")
	ErrSessionOpen      = errors.New("machine already has an open engine session")
	ErrNoOpenSession    = errors.New("machine has no open engine session")
	ErrSiteActive       = errors.New("machine already has an active site assignment")
	ErrAssetInUse       = errors.New("asset is referenced by coupling or runtime history")
	ErrOdometerReversed = errors.New("odometer reading moved backwards")
	ErrHoursReversed    = errors.New("engine-hour meter moved backwards")
	ErrIdleExceedsHours = errors.New("idle hours exceed engine hours")
	ErrNegativeReading  = errors.New("readings must be non-negative")
	ErrSameAsset        = errors.New("trailer and prime mover must differ")
)

// ValidAssetClass reports whether c is a known class.
func ValidAssetClass(c AssetClass) bool {
	switch c {
	case AssetClassPrimeMover, AssetClassTrailer, AssetClassMachinery:
		return true
	}
	return false
}

// ValidMachinerySubtype reports whether s is a supported machinery subtype.
func ValidMachinerySubtype(s string) bool {
	switch s {
	case SubtypeCrane, SubtypeExcavator, SubtypeDGSet:
		return true
	}
	return false
}

// GuardTrailer rejects any asset that is not classified as a trailer.
func GuardTrailer(c AssetClass) error {
	if c != AssetClassTrailer {
		return fmt.Errorf("%w: asset_class=%s", ErrNotTrailer, c)
	}
	return nil
}

// GuardPrimeMover rejects anything that cannot pull a trailer. Machinery is
// not a prime mover even though it is also a non-trailer vehicle.
func GuardPrimeMover(c AssetClass) error {
	if c != AssetClassPrimeMover {
		return fmt.Errorf("%w: asset_class=%s", ErrNotPrimeMover, c)
	}
	return nil
}

// GuardMachinery validates class and subtype before machinery operations.
func GuardMachinery(c AssetClass, subtype string) error {
	if c != AssetClassMachinery {
		return fmt.Errorf("%w: asset_class=%s", ErrNotMachinery, c)
	}
	if subtype != "" && !ValidMachinerySubtype(subtype) {
		return fmt.Errorf("%w: %q (want crane, excavator or dg_set)", ErrInvalidSubtype, subtype)
	}
	return nil
}

// OdometerOnUncouple accumulates the distance the prime mover travelled while
// coupled onto the trailer odometer. All values are kilometres.
func OdometerOnUncouple(trailerOdoAtCouple, tractorOdoAtCouple, tractorOdoNow float64) (float64, error) {
	if trailerOdoAtCouple < 0 || tractorOdoAtCouple < 0 || tractorOdoNow < 0 {
		return 0, ErrNegativeReading
	}
	if tractorOdoNow < tractorOdoAtCouple {
		return 0, fmt.Errorf("%w: tractor %.2f -> %.2f", ErrOdometerReversed, tractorOdoAtCouple, tractorOdoNow)
	}
	return trailerOdoAtCouple + (tractorOdoNow - tractorOdoAtCouple), nil
}

// EngineDelta is the elapsed engine hours between two cumulative meter
// readings. Regressions are rejected instead of silently clamped.
func EngineDelta(startReading, endReading float64) (float64, error) {
	if startReading < 0 || endReading < 0 {
		return 0, ErrNegativeReading
	}
	if endReading < startReading {
		return 0, fmt.Errorf("%w: %.2f -> %.2f", ErrHoursReversed, startReading, endReading)
	}
	return endReading - startReading, nil
}

// ValidateSessionMetrics checks the engine-session row invariants before the
// DB CHECKs see them: non-negative values and idle time within engine time.
func ValidateSessionMetrics(engineHours, idleHours, fuelLitres float64) error {
	if engineHours < 0 || idleHours < 0 || fuelLitres < 0 {
		return ErrNegativeReading
	}
	if idleHours > engineHours {
		return fmt.Errorf("%w: idle %.2f > engine %.2f", ErrIdleExceedsHours, idleHours, engineHours)
	}
	return nil
}

// NextHourDue projects the next hour-based maintenance due for one plan and
// reports whether the call horizon has been reached.
func NextHourDue(cycleInterval, lastDoneHours, currentHours, callHorizonPercent float64) (nextDue float64, due bool) {
	if cycleInterval <= 0 {
		return 0, false
	}
	nextDue = lastDoneHours + cycleInterval
	horizon := callHorizonPercent
	if horizon <= 0 || horizon > 100 {
		horizon = 100
	}
	callAt := nextDue - cycleInterval*(1-horizon/100)
	due = currentHours >= callAt
	// Project forward for the next cycle while keeping the overdue flag.
	for nextDue < currentHours {
		nextDue += cycleInterval
	}
	return nextDue, due
}
