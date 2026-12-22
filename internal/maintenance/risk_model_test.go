package maintenance

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"transport-app/internal/maintenance/domain"
)

func riskFactorByKey(t *testing.T, score domain.RiskScore, key string) domain.RiskFactor {
	t.Helper()
	for _, f := range score.Factors {
		if f.Key == key {
			return f
		}
	}
	t.Fatalf("factor %q missing", key)
	return domain.RiskFactor{}
}

func TestRiskScore_DTCPressure(t *testing.T) {
	now := time.Now().UTC()
	clean := ComputeRisk(domain.RiskSignals{}, now)
	assert.Zero(t, riskFactorByKey(t, clean, "dtc_pressure").Normalized)

	one := ComputeRisk(domain.RiskSignals{DTCs: []domain.DTCSignal{{Code: "P0420", Severity: "critical", AgeDays: 1}}}, now)
	assert.InDelta(t, 3.0/12.0, riskFactorByKey(t, one, "dtc_pressure").Normalized, 1e-4)

	// Storm of one family is capped at 6 weighted points (normalized 0.5).
	storm := domain.RiskSignals{}
	for i := 0; i < 10; i++ {
		storm.DTCs = append(storm.DTCs, domain.DTCSignal{Code: "P0420", Severity: "critical", AgeDays: 1})
	}
	assert.InDelta(t, 0.5, riskFactorByKey(t, ComputeRisk(storm, now), "dtc_pressure").Normalized, 1e-4)

	// Recency decay: 20-day-old critical counts 0.3x.
	old := ComputeRisk(domain.RiskSignals{DTCs: []domain.DTCSignal{{Code: "U0100", Severity: "critical", AgeDays: 20}}}, now)
	assert.InDelta(t, 0.9/12.0, riskFactorByKey(t, old, "dtc_pressure").Normalized, 1e-4)

	// Different families add up independently.
	two := domain.RiskSignals{DTCs: []domain.DTCSignal{
		{Code: "P0420", Severity: "critical", AgeDays: 1},
		{Code: "U0100", Severity: "warning", AgeDays: 2},
	}}
	assert.InDelta(t, 5.0/12.0, riskFactorByKey(t, ComputeRisk(two, now), "dtc_pressure").Normalized, 1e-4)
}

func TestRiskScore_ServiceStaleness(t *testing.T) {
	now := time.Now().UTC()
	unknown := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{}, now), "service_staleness")
	assert.InDelta(t, 0.5, unknown.Normalized, 1e-4, "unknown history is neutral, not zero")

	byDays := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{
		HasServiceHistory: true, DaysSinceService: 45, KMSinceService: 1000,
	}, now), "service_staleness")
	assert.InDelta(t, 0.5, byDays.Normalized, 1e-4)

	byKM := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{
		HasServiceHistory: true, DaysSinceService: 1, KMSinceService: 20000,
	}, now), "service_staleness")
	assert.InDelta(t, 1.0, byKM.Normalized, 1e-4, "worst of days/km wins")
}

func TestRiskScore_OverdueMaintenance(t *testing.T) {
	now := time.Now().UTC()
	two := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{OverdueSchedules: 2}, now), "overdue_maintenance")
	assert.InDelta(t, 2.0/3.0, two.Normalized, 1e-4)

	flag := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{OverdueSchedules: 2, MaintenanceDue: true}, now), "overdue_maintenance")
	assert.InDelta(t, 1.0, flag.Normalized, 1e-4, "due flag counts as a fourth overdue signal")

	cap := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{OverdueSchedules: 9}, now), "overdue_maintenance")
	assert.InDelta(t, 1.0, cap.Normalized, 1e-4)
}

func TestRiskScore_HarshDrivingIdleTyreFuelBreakdown(t *testing.T) {
	now := time.Now().UTC()

	harsh := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{HarshEvents30d: 10}, now), "harsh_driving")
	assert.InDelta(t, 0.5, harsh.Normalized, 1e-4)

	idleNoData := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{}, now), "idle_ratio")
	assert.Zero(t, idleNoData.Normalized)
	idle := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{HasIdleData: true, IdleRatio: 0.7}, now), "idle_ratio")
	assert.InDelta(t, 1.0, idle.Normalized, 1e-4)

	tyre := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{VehicleCPKM: 4, FleetCPKM: 2}, now), "tyre_cpkm")
	assert.InDelta(t, 1.0, tyre.Normalized, 1e-4, "2x fleet average is the outlier cap")
	tyreNoFleet := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{VehicleCPKM: 4}, now), "tyre_cpkm")
	assert.Zero(t, tyreNoFleet.Normalized)

	fuel := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{HasFuelData: true, RecentKMPL: 5, PriorKMPL: 10}, now), "fuel_efficiency_trend")
	assert.InDelta(t, 0.5, fuel.Normalized, 1e-4, "km/l halved = 50% decline")

	breakdown := riskFactorByKey(t, ComputeRisk(domain.RiskSignals{Breakdowns90d: 3}, now), "breakdown_history")
	assert.InDelta(t, 1.0, breakdown.Normalized, 1e-4)
}

func TestRiskScore_BandsThresholds(t *testing.T) {
	cases := []struct {
		score float64
		want  string
	}{
		{0, domain.RiskBandLow}, {34.9, domain.RiskBandLow},
		{35, domain.RiskBandMedium}, {59.9, domain.RiskBandMedium},
		{60, domain.RiskBandHigh}, {79.9, domain.RiskBandHigh},
		{80, domain.RiskBandCritical}, {100, domain.RiskBandCritical},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, BandForScore(c.score), "score %.1f", c.score)
		assert.NotEmpty(t, RecommendedActionForBand(c.want))
	}
}

func TestRiskScore_Explainability(t *testing.T) {
	now := time.Now().UTC()
	sig := domain.RiskSignals{
		DTCs: []domain.DTCSignal{
			{Code: "P0420", Severity: "critical", AgeDays: 1},
			{Code: "P0301", Severity: "warning", AgeDays: 9},
			{Code: "U0100", Severity: "info", AgeDays: 25},
		},
		HasServiceHistory: true, DaysSinceService: 120, KMSinceService: 4000,
		OverdueSchedules: 1, MaintenanceDue: true,
		HarshEvents30d: 7,
		IdleRatio:      0.4, HasIdleData: true,
		VehicleCPKM: 3, FleetCPKM: 2,
		RecentKMPL: 6, PriorKMPL: 8, HasFuelData: true,
		Breakdowns90d: 1,
	}
	score := ComputeRisk(sig, now)

	require.Len(t, score.Factors, 8)
	var sum, weights float64
	for _, f := range score.Factors {
		assert.GreaterOrEqual(t, f.Normalized, 0.0)
		assert.LessOrEqual(t, f.Normalized, 1.0)
		assert.InDelta(t, f.Weight*f.Normalized*100, f.Contribution, 0.01, "factor %s", f.Key)
		sum += f.Contribution
		weights += f.Weight
	}
	assert.InDelta(t, 1.0, weights, 1e-9, "weights must sum to 1")
	assert.InDelta(t, float64(score.Score), sum, 0.5, "contributions must explain the score")
	assert.Equal(t, int(math.Round(sum)), score.Score)
	assert.Equal(t, BandForScore(float64(score.Score)), score.Band)
	assert.NotEmpty(t, score.RecommendedAction)
	assert.Equal(t, now, score.ComputedAt)
}
