package maintenance

import (
	"fmt"
	"math"
	"strings"
	"time"

	"transport-app/internal/maintenance/domain"
)

// Heuristic predictive-maintenance risk model.
//
// NOT machine learning: a fixed, documented weighted sum of normalized
// signals already stored in the DB. Each factor's weight, normalized value
// and contribution are returned with the score so an operator can see why a
// vehicle ranked high. Weights sum to 1.0; contributions are score points.

const (
	riskWeightDTC        = 0.25
	riskWeightService    = 0.15
	riskWeightOverdue    = 0.20
	riskWeightHarsh      = 0.10
	riskWeightIdle       = 0.10
	riskWeightTyre       = 0.05
	riskWeightFuel       = 0.10
	riskWeightBreakdown  = 0.05
	riskBandCriticalFrom = 80.0
	riskBandHighFrom     = 60.0
	riskBandMediumFrom   = 35.0
	riskDTCRecentDays    = 7.0
	riskDTCOldDays       = 30.0
	riskServiceFullDays  = 90.0
	riskServiceFullKM    = 10000.0
	riskHarshFullEvents  = 20.0
	riskIdleBaseline     = 0.20
	riskIdleFullSpan     = 0.50
	riskBreakdownFull    = 3.0
	riskOverdueFull      = 3.0
)

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func riskFactor(key, label string, weight, normalized float64, detail string) domain.RiskFactor {
	return domain.RiskFactor{
		Key:          key,
		Label:        label,
		Weight:       weight,
		Normalized:   math.Round(normalized*10000) / 10000,
		Contribution: math.Round(weight*normalized*100*100) / 100,
		Detail:       detail,
	}
}

// BandForScore maps a 0-100 risk score to its action band.
func BandForScore(score float64) string {
	switch {
	case score >= riskBandCriticalFrom:
		return domain.RiskBandCritical
	case score >= riskBandHighFrom:
		return domain.RiskBandHigh
	case score >= riskBandMediumFrom:
		return domain.RiskBandMedium
	default:
		return domain.RiskBandLow
	}
}

// RecommendedActionForBand is the operator action attached to each band.
func RecommendedActionForBand(band string) string {
	switch band {
	case domain.RiskBandCritical:
		return "Ground the vehicle pending inspection and approve an urgent job card."
	case domain.RiskBandHigh:
		return "Inspect within 7 days and review the open job cards."
	case domain.RiskBandMedium:
		return "Monitor; inspect at the next planned service."
	default:
		return "No action - keep the routine service plan."
	}
}

func dtcFamily(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if len(code) >= 2 {
		return code[:2]
	}
	if code == "" {
		return "UNKNOWN"
	}
	return code
}

func dtcSeverityWeight(severity string) float64 {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return 3
	case "warning":
		return 2
	default:
		return 1
	}
}

func dtcRecencyWeight(ageDays float64) float64 {
	switch {
	case ageDays <= riskDTCRecentDays:
		return 1
	case ageDays <= 14:
		return 0.6
	case ageDays <= riskDTCOldDays:
		return 0.3
	default:
		return 0
	}
}

// ComputeRisk applies the weighted model to one vehicle's signals.
func ComputeRisk(sig domain.RiskSignals, now time.Time) domain.RiskScore {
	factors := make([]domain.RiskFactor, 0, 8)

	// 1. DTC pressure: severity x recency, grouped by code family so a storm
	// of one family cannot dominate the score.
	familyScores := map[string]float64{}
	for _, d := range sig.DTCs {
		familyScores[dtcFamily(d.Code)] += dtcSeverityWeight(d.Severity) * dtcRecencyWeight(d.AgeDays)
	}
	var dtcTotal float64
	for _, v := range familyScores {
		if v > 6 {
			v = 6
		}
		dtcTotal += v
	}
	dtcNorm := clamp01(dtcTotal / 12)
	factors = append(factors, riskFactor("dtc_pressure", "Diagnostic trouble codes", riskWeightDTC, dtcNorm,
		fmt.Sprintf("%d recent DTC(s) across %d code family(ies), weighted %.1f", len(sig.DTCs), len(familyScores), dtcTotal)))

	// 2. Service staleness: worst of days and km since the last service.
	serviceNorm := 0.5 // unknown history is neutral, never a silent zero
	serviceDetail := "no service history (neutral)"
	if sig.HasServiceHistory {
		serviceNorm = math.Max(clamp01(sig.DaysSinceService/riskServiceFullDays),
			clamp01(sig.KMSinceService/riskServiceFullKM))
		serviceDetail = fmt.Sprintf("last service %.0f day(s) / %.0f km ago", sig.DaysSinceService, sig.KMSinceService)
	}
	factors = append(factors, riskFactor("service_staleness", "Service staleness", riskWeightService, serviceNorm, serviceDetail))

	// 3. Overdue maintenance: overdue plans plus the vehicle due flag.
	overdue := sig.OverdueSchedules
	overdueDetail := fmt.Sprintf("%d overdue schedule(s)", sig.OverdueSchedules)
	if sig.MaintenanceDue {
		overdue++
		overdueDetail += ", maintenance-due flag set"
	}
	factors = append(factors, riskFactor("overdue_maintenance", "Overdue maintenance", riskWeightOverdue,
		clamp01(float64(overdue)/riskOverdueFull), overdueDetail))

	// 4. Harsh-driving event rate (safety events, 30 days).
	factors = append(factors, riskFactor("harsh_driving", "Harsh driving", riskWeightHarsh,
		clamp01(float64(sig.HarshEvents30d)/riskHarshFullEvents),
		fmt.Sprintf("%d harsh-driving event(s) in 30d", sig.HarshEvents30d)))

	// 5. Idle ratio over ignition-on telemetry samples.
	idleNorm := 0.0
	idleDetail := "no ignition-on telemetry"
	if sig.HasIdleData {
		idleNorm = clamp01((sig.IdleRatio - riskIdleBaseline) / riskIdleFullSpan)
		idleDetail = fmt.Sprintf("%.0f%% idle while ignition on", sig.IdleRatio*100)
	}
	factors = append(factors, riskFactor("idle_ratio", "Idle ratio", riskWeightIdle, idleNorm, idleDetail))

	// 6. Tyre CPKM outlier versus the tenant fleet average.
	tyreNorm := 0.0
	tyreDetail := "no tyre cost data"
	if sig.VehicleCPKM > 0 && sig.FleetCPKM > 0 {
		tyreNorm = clamp01(sig.VehicleCPKM/sig.FleetCPKM - 1)
		tyreDetail = fmt.Sprintf("vehicle CPKM %.2f vs fleet %.2f", sig.VehicleCPKM, sig.FleetCPKM)
	}
	factors = append(factors, riskFactor("tyre_cpkm", "Tyre cost per km", riskWeightTyre, tyreNorm, tyreDetail))

	// 7. Fuel-efficiency trend: recent km/l against the prior window.
	fuelNorm := 0.0
	fuelDetail := "no comparable trip fuel data"
	if sig.HasFuelData && sig.PriorKMPL > 0 {
		fuelNorm = clamp01((sig.PriorKMPL - sig.RecentKMPL) / sig.PriorKMPL)
		fuelDetail = fmt.Sprintf("recent %.2f km/l vs prior %.2f km/l", sig.RecentKMPL, sig.PriorKMPL)
	}
	factors = append(factors, riskFactor("fuel_efficiency_trend", "Fuel efficiency trend", riskWeightFuel, fuelNorm, fuelDetail))

	// 8. Breakdown history (ops alerts, 90 days).
	factors = append(factors, riskFactor("breakdown_history", "Breakdown history", riskWeightBreakdown,
		clamp01(float64(sig.Breakdowns90d)/riskBreakdownFull),
		fmt.Sprintf("%d breakdown(s) in 90d", sig.Breakdowns90d)))

	var total float64
	for _, f := range factors {
		total += f.Contribution
	}
	score := int(math.Round(total))
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	band := BandForScore(float64(score))

	return domain.RiskScore{
		Score:             score,
		Band:              band,
		Factors:           factors,
		RecommendedAction: RecommendedActionForBand(band),
		ComputedAt:        now,
	}
}
