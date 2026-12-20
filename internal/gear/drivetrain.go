package gear

import "math"

// Drivetrain holds the physical constants used to predict the expected gear
// from road speed and engine RPM. 00220 stores only gear count and RPM bands,
// so these are compiled defaults; WithDrivetrain overrides them per process.
type Drivetrain struct {
	FinalDrive         float64 // differential ratio
	TyreCircumferenceM float64 // rolling circumference, metres
	FirstGearRatio     float64
	TopGearRatio       float64
}

// DefaultDrivetrain approximates a 6-speed Indian haulage truck on 295/80R22.5
// rubber (≈3.2 m rolling circumference). Ratios are generated geometrically
// between FirstGearRatio and TopGearRatio for whatever gear count a profile has.
func DefaultDrivetrain() Drivetrain {
	return Drivetrain{
		FinalDrive:         4.10,
		TyreCircumferenceM: 3.2,
		FirstGearRatio:     6.5,
		TopGearRatio:       0.78,
	}
}

func (d Drivetrain) normalized() Drivetrain {
	def := DefaultDrivetrain()
	if d.FinalDrive <= 0 {
		d.FinalDrive = def.FinalDrive
	}
	if d.TyreCircumferenceM <= 0 {
		d.TyreCircumferenceM = def.TyreCircumferenceM
	}
	if d.FirstGearRatio <= 1 {
		d.FirstGearRatio = def.FirstGearRatio
	}
	if d.TopGearRatio <= 0 || d.TopGearRatio >= d.FirstGearRatio {
		d.TopGearRatio = def.TopGearRatio
	}
	return d
}

// Ratio returns the gearbox ratio for gear (1-based) of gearCount. Ratios are
// a geometric ladder: predictable, monotonic, and good enough to pick a gear
// with a confidence margin.
func (d Drivetrain) Ratio(gear, gearCount int) float64 {
	d = d.normalized()
	if gearCount <= 1 {
		return d.FirstGearRatio
	}
	if gear < 1 {
		gear = 1
	}
	if gear > gearCount {
		gear = gearCount
	}
	step := float64(gear-1) / float64(gearCount-1)
	return d.FirstGearRatio * math.Pow(d.TopGearRatio/d.FirstGearRatio, step)
}

// RPMForGear predicts engine RPM for a speed in a given gear. Exposed for
// tests and for the UI's "expected at this speed" hint.
func (d Drivetrain) RPMForGear(speedKMH float64, gear, gearCount int) float64 {
	d = d.normalized()
	if speedKMH <= 0 || gear <= 0 {
		return 0
	}
	wheelRPM := (speedKMH / 3.6) / d.TyreCircumferenceM * 60
	return wheelRPM * d.FinalDrive * d.Ratio(gear, gearCount)
}

// ExpectedGear predicts the gear that best explains speed+RPM and returns a
// confidence in (0, 1]. Gear 0 means neutral/idle (stationary or no RPM).
//
// Confidence is the log-space margin between the best and runner-up gear:
// a reading exactly between two gears scores low, an unambiguous one high.
func (d Drivetrain) ExpectedGear(speedKMH, rpm float64, profile *VehicleProfile) (int, float64) {
	d = d.normalized()
	top := profile.EffectiveTopGear()
	if speedKMH < 2 || rpm <= 0 {
		return 0, 0.9
	}
	wheelRPM := (speedKMH / 3.6) / d.TyreCircumferenceM * 60
	if wheelRPM <= 0 {
		return 0, 0.1
	}
	estimated := rpm / (wheelRPM * d.FinalDrive)

	bestGear := 0
	bestErr, secondErr := math.Inf(1), math.Inf(1)
	for g := 1; g <= top; g++ {
		err := math.Abs(math.Log(estimated / d.Ratio(g, top)))
		switch {
		case err < bestErr:
			secondErr = bestErr
			bestErr = err
			bestGear = g
		case err < secondErr:
			secondErr = err
		}
	}
	if bestGear == 0 {
		return 0, 0.1
	}

	confidence := 0.75
	switch {
	case math.IsInf(secondErr, 1):
		confidence = 0.75
	case secondErr > bestErr:
		confidence = 1 - bestErr/secondErr
	}
	// A very poor fit or an implausible ratio means the gear/RPM sample is
	// noisy (clutch slip, missing gear) - predict but do not trust it.
	if bestErr > 0.35 {
		confidence *= 0.5
	}
	if estimated > d.Ratio(1, top)*1.25 || estimated < d.Ratio(top, top)*0.6 {
		confidence *= 0.4
	}
	return bestGear, clamp(confidence, 0.05, 0.95)
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
