package optimizer

import "errors"

var (
	ErrNoShipments      = errors.New("at least one shipment required")
	ErrTooManyShipments = errors.New("too many shipments: max 50 per job")
	ErrNoVehicles       = errors.New("at least one vehicle required")
	ErrProviderFailed   = errors.New("routing provider failed")
	// ErrInvalidTruckProfile: malformed truck profile or access restriction.
	ErrInvalidTruckProfile = errors.New("invalid truck profile")
	// ErrVehicleRestricted: a known height/weight/length/hazmat limit blocks
	// the vehicle from serving the stop.
	ErrVehicleRestricted = errors.New("vehicle cannot serve stop under known restrictions")
)
