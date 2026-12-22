package domain

import "time"

// Risk bands for the heuristic predictive-maintenance score (0-100).
const (
	RiskBandLow      = "low"
	RiskBandMedium   = "medium"
	RiskBandHigh     = "high"
	RiskBandCritical = "critical"
)

// RiskFactor is one explainable input to a vehicle risk score. Contribution
// is in score points (weight * normalized * 100) so the factors sum to the
// score; nothing is a black box.
type RiskFactor struct {
	Key          string  `json:"key"`
	Label        string  `json:"label"`
	Weight       float64 `json:"weight"`
	Normalized   float64 `json:"normalized"`
	Contribution float64 `json:"contribution"`
	Detail       string  `json:"detail"`
}

// RiskScore is the persisted heuristic risk assessment for one vehicle.
type RiskScore struct {
	ID                string       `json:"id"`
	TenantID          string       `json:"tenant_id"`
	VehicleID         string       `json:"vehicle_id"`
	Score             int          `json:"score"`
	Band              string       `json:"band"`
	Factors           []RiskFactor `json:"factors"`
	RecommendedAction string       `json:"recommended_action"`
	ComputedAt        time.Time    `json:"computed_at"`
}

// DTCSignal is one recent diagnostic trouble code fed into the risk model.
type DTCSignal struct {
	Code     string
	Severity string
	AgeDays  float64
}

// RiskSignals are the raw per-vehicle inputs gathered from the DB. The model
// normalizes each one in ComputeRisk; tests can build these directly.
type RiskSignals struct {
	DTCs []DTCSignal

	HasServiceHistory bool
	DaysSinceService  float64
	KMSinceService    float64

	OverdueSchedules int
	MaintenanceDue   bool

	HarshEvents30d int

	IdleRatio   float64
	HasIdleData bool

	VehicleCPKM float64
	FleetCPKM   float64

	RecentKMPL  float64
	PriorKMPL   float64
	HasFuelData bool

	Breakdowns90d int
}
