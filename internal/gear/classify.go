package gear

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Detector thresholds. They are deliberately conservative: a flag is a
// coaching prompt, not an accusation, so only clear patterns fire.
const (
	luggingRPMDefault    = 900.0
	overRevCriticalDelta = 400.0
	huntingWindow        = 12 * time.Second
)

// FlagCandidate is one detector finding before persistence.
type FlagCandidate struct {
	Class         FlagClass
	Type          FlagType
	Severity      Severity
	PredictedGear *int
	ActualGear    *int
	Confidence    float64
	Reason        string
}

// Classifier applies the gear-usage rules to one shift event.
type Classifier struct {
	Model Drivetrain
}

func NewClassifier(model Drivetrain) Classifier { return Classifier{Model: model} }

// Classify inspects a new shift event against its vehicle profile and the
// recent shift history (oldest first, excluding the event itself).
func (c Classifier) Classify(ev ShiftEvent, profile *VehicleProfile, recent []ShiftEvent) []FlagCandidate {
	if ev.FromGear < 0 || ev.ToGear < 0 {
		return nil
	}
	speed := derefFloat(ev.SpeedKMH)
	rpm := derefFloat(ev.RPM)
	actual := ev.ToGear
	predicted, confidence := c.Model.ExpectedGear(speed, rpm, profile)

	byType := map[FlagType]FlagCandidate{}
	add := func(cand FlagCandidate) {
		cand.Type = cand.Class.StoredType()
		if old, ok := byType[cand.Type]; ok {
			merged := old
			if cand.Severity.Rank() > merged.Severity.Rank() {
				merged.Severity = cand.Severity
			}
			if cand.Confidence > merged.Confidence {
				merged.Confidence = cand.Confidence
			}
			if cand.PredictedGear != nil {
				merged.PredictedGear = cand.PredictedGear
			}
			merged.Reason = old.Reason + "; " + cand.Reason
			byType[cand.Type] = merged
			return
		}
		byType[cand.Type] = cand
	}

	overRev := profile.OverRevThreshold()
	optimalMin, _ := profile.OptimalBand()

	if rpm > 0 {
		if rpm >= overRev {
			sev := SeverityHigh
			if rpm >= overRev+overRevCriticalDelta {
				sev = SeverityCritical
			}
			add(FlagCandidate{
				Class: ClassOverRev, Severity: sev,
				ActualGear: intPtr(actual), Confidence: 0.95,
				Reason: fmt.Sprintf("%.0f rpm at/above over-rev %.0f", rpm, overRev),
			})
		}

		luggingRPM := luggingRPMDefault
		if optimalMin > 0 {
			luggingRPM = math.Min(luggingRPMDefault, optimalMin*0.7)
		}
		if actual >= 2 && speed > 5 && rpm < luggingRPM {
			sev := SeverityMedium
			if derefFloat(ev.EngineLoadPct) >= 60 || rpm < luggingRPM*0.75 {
				sev = SeverityHigh
			}
			add(FlagCandidate{
				Class: ClassLugging, Severity: sev,
				ActualGear: intPtr(actual), Confidence: 0.8,
				Reason: fmt.Sprintf("%.0f rpm in gear %d at %.0f km/h (lugging below %.0f)", rpm, actual, speed, luggingRPM),
			})
		}
	}

	if actual > 0 && predicted > 0 && confidence >= 0.55 && absInt(actual-predicted) >= 2 {
		sev := SeverityMedium
		if absInt(actual-predicted) >= 3 {
			sev = SeverityHigh
		}
		add(FlagCandidate{
			Class: ClassWrongGearForSpeed, Severity: sev,
			PredictedGear: intPtr(predicted), ActualGear: intPtr(actual),
			Confidence: confidence,
			Reason:     fmt.Sprintf("actual gear %d vs expected %d at %.0f km/h / %.0f rpm", actual, predicted, speed, rpm),
		})
	}

	if actual == 0 && speed >= 25 {
		sev := SeverityMedium
		if speed >= 60 {
			sev = SeverityHigh
		}
		var pred *int
		if predicted > 0 {
			pred = intPtr(predicted)
		}
		add(FlagCandidate{
			Class: ClassNeutralCoast, Severity: sev,
			PredictedGear: pred, ActualGear: intPtr(0), Confidence: 0.85,
			Reason: fmt.Sprintf("neutral at %.0f km/h", speed),
		})
	}

	if actual > 0 && actual-ev.FromGear >= 2 {
		sev := SeverityLow
		if actual-ev.FromGear >= 3 {
			sev = SeverityMedium
		}
		add(FlagCandidate{
			Class: ClassSkipShift, Severity: sev,
			PredictedGear: intPtr(ev.FromGear + 1), ActualGear: intPtr(actual),
			Confidence: 0.9,
			Reason:     fmt.Sprintf("upshift %d->%d skipped %d", ev.FromGear, actual, actual-ev.FromGear-1),
		})
	}

	if ev.FromGear > actual && actual > 0 {
		drop := ev.FromGear - actual
		if drop >= 2 || (rpm >= overRev*0.9 && speed >= 30) {
			sev := SeverityHigh
			if drop >= 3 || rpm >= overRev {
				sev = SeverityCritical
			}
			add(FlagCandidate{
				Class: ClassHarshDownshift, Severity: sev,
				ActualGear: intPtr(actual), Confidence: 0.9,
				Reason: fmt.Sprintf("downshift %d->%d at %.0f km/h / %.0f rpm", ev.FromGear, actual, speed, rpm),
			})
		}
	}

	if isGearHunting(ev, recent) {
		add(FlagCandidate{
			Class: ClassGearHunting, Severity: SeverityMedium,
			ActualGear: intPtr(actual), Confidence: 0.8,
			Reason: "repeated up/down shifts within the hunting window",
		})
	}

	if actual > 0 && speed < 2 && rpm > 0 {
		add(FlagCandidate{
			Class: ClassIdleInGear, Severity: SeverityLow,
			ActualGear: intPtr(actual), Confidence: 0.9,
			Reason: fmt.Sprintf("idling in gear %d at %.0f rpm", actual, rpm),
		})
	}

	out := make([]FlagCandidate, 0, len(byType))
	for _, cand := range byType {
		out = append(out, cand)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out
}

// isGearHunting detects two direction reversals in the last four shifts
// within the hunting window (e.g. 3->4, 4->3, 3->4).
func isGearHunting(ev ShiftEvent, recent []ShiftEvent) bool {
	seq := make([]ShiftEvent, 0, len(recent)+1)
	seq = append(seq, recent...)
	seq = append(seq, ev)
	if len(seq) < 4 {
		return false
	}
	seq = seq[len(seq)-4:]

	var dirs []int
	for i := 1; i < len(seq); i++ {
		if ev.OccurredAt.Sub(seq[i].OccurredAt) > huntingWindow {
			return false
		}
		d := signInt(seq[i].ToGear - seq[i-1].ToGear)
		if d != 0 {
			dirs = append(dirs, d)
		}
	}
	changes := 0
	for i := 1; i < len(dirs); i++ {
		if dirs[i] != dirs[i-1] {
			changes++
		}
	}
	return changes >= 2
}

func intPtr(v int) *int { return &v }

func derefFloat(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func signInt(v int) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}
