// Package tat predicts turnaround time (TAT: gate-in to gate-out) for yard
// visits and trip stops from historical yard visits and trip stop service
// durations.
//
// Predictions are computed on read from the existing yard_visits,
// yard_slot_assignments and trip_stops tables; no cache table is kept.
// yard_visits is indexed by (tenant_id, facility_id, status, entered_at) and
// trip_stops by (trip_id, stop_sequence), and both scans are bounded by a
// 90-day lookback plus a row limit, so the aggregate stays a bounded read. A
// cached stats table can be added later if board latency becomes measurable.
package tat

import (
	"math"
	"strings"
	"time"
)

const (
	// HourBucketHours is the width of the hour-of-day bucket. Four-hour
	// buckets keep enough samples per bucket on small fleets while still
	// separating the morning/evening peaks.
	HourBucketHours = 4
	// HourBuckets is the number of buckets in a day.
	HourBuckets = 24 / HourBucketHours

	// DefaultMinSamples is the cold-start guard: a bucket needs at least
	// this many samples before it is trusted.
	DefaultMinSamples = 3
	// DefaultDeviationFactor and DefaultDeviationMinutes gate the detention
	// alert: actual must exceed predicted by both a ratio and an absolute
	// margin (a 10 min prediction must not alert at 13 min).
	DefaultDeviationFactor  = 1.25
	DefaultDeviationMinutes = 30
	// DefaultOverheadMinutes is the gate + dock-wait allowance added to a
	// stop service duration when no yard observation is available.
	DefaultOverheadMinutes = 20
	// DefaultLookbackDays bounds the history scan.
	DefaultLookbackDays = 90
)

// Prediction basis values, most specific first.
const (
	BasisBucket   = "bucket"
	BasisFacility = "facility"
	BasisGlobal   = "global"
	BasisNone     = "none"
)

// Sample sources.
const (
	SourceYard = "yard"
	SourceStop = "stop"
)

// Bucket is the grouping key: facility, stop type, hour-of-day bucket and
// vehicle type. Empty fields act as wildcards when matching.
type Bucket struct {
	FacilityID  string `json:"facility_id"`
	StopType    string `json:"stop_type"`
	HourBucket  int    `json:"hour_bucket"`
	VehicleType string `json:"vehicle_type"`
}

// HourOf returns the hour-of-day bucket for t, or -1 for the zero time.
func HourOf(t time.Time) int {
	if t.IsZero() {
		return -1
	}
	return t.Hour() / HourBucketHours
}

// NormalizeStopType folds the yard purposes and trip stop types into one
// vocabulary so a LOADING visit and a pickup stop land in the same bucket.
func NormalizeStopType(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "PICKUP", "LOADING", "LOAD":
		return "pickup"
	case "DROP", "DROP-OFF", "DROPOFF", "UNLOADING", "UNLOAD":
		return "drop"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// Sample is one historical observation. Yard samples carry the full gate-to-
// gate TAT plus whichever dock components the slot assignment timestamps
// prove; stop samples carry service time only.
type Sample struct {
	Source         string
	FacilityID     string
	StopType       string
	HourBucket     int
	VehicleType    string
	Minutes        float64
	WaitingMinutes float64
	ServiceMinutes float64
	GateMinutes    float64
	HasWaiting     bool
	HasService     bool
	HasGate        bool
}

// History is the loaded sample set for one tenant.
type History struct {
	Samples []Sample
}

// Prediction is the TAT forecast with its evidence, so a caller can show the
// bucket used, the sample count and the confidence instead of a bare number.
type Prediction struct {
	ExpectedMinutes int     `json:"expected_minutes"`
	LowMinutes      int     `json:"low_minutes"`
	HighMinutes     int     `json:"high_minutes"`
	WaitingMinutes  int     `json:"waiting_minutes"`
	ServiceMinutes  int     `json:"service_minutes"`
	GateMinutes     int     `json:"gate_minutes"`
	Confidence      float64 `json:"confidence"`
	Basis           string  `json:"basis"`
	SampleCount     int     `json:"sample_count"`
	Bucket          Bucket  `json:"bucket"`
}

// overhead is the gate + dock-wait allowance: observed yard TAT minus observed
// stop service time, clamped to a sane range. Without both sources it falls
// back to DefaultOverheadMinutes.
func (h History) overhead() float64 {
	var yardSum, stopSum float64
	var yardN, stopN int
	for _, s := range h.Samples {
		switch s.Source {
		case SourceYard:
			yardSum += s.Minutes
			yardN++
		case SourceStop:
			if s.HasService {
				stopSum += s.ServiceMinutes
				stopN++
			}
		}
	}
	if yardN == 0 || stopN == 0 {
		return DefaultOverheadMinutes
	}
	over := yardSum/float64(yardN) - stopSum/float64(stopN)
	if over < 0 {
		return 0
	}
	if over > 60 {
		return 60
	}
	return over
}

// serviceShare is the service fraction of a TAT when no service sample exists.
func (h History) serviceShare(overhead float64) float64 {
	var sum float64
	var n int
	for _, s := range h.Samples {
		if s.Source == SourceStop && s.HasService {
			sum += s.ServiceMinutes
			n++
		}
	}
	if n == 0 {
		return 0.6
	}
	avg := sum / float64(n)
	share := avg / (avg + overhead)
	if share < 0.1 {
		return 0.1
	}
	if share > 0.9 {
		return 0.9
	}
	return share
}

func (h History) totalOf(s Sample, overhead float64) float64 {
	if s.Source == SourceStop {
		svc := s.Minutes
		if s.HasService {
			svc = s.ServiceMinutes
		}
		return svc + overhead
	}
	return s.Minutes
}

func (h History) match(b Bucket, exact bool) []Sample {
	var out []Sample
	for _, s := range h.Samples {
		if b.FacilityID != "" && s.FacilityID != b.FacilityID {
			continue
		}
		if !exact {
			if b.FacilityID == "" {
				continue
			}
			out = append(out, s)
			continue
		}
		if b.StopType != "" && s.StopType != b.StopType {
			continue
		}
		if b.HourBucket >= 0 && s.HourBucket != b.HourBucket {
			continue
		}
		if b.VehicleType != "" && s.VehicleType != b.VehicleType {
			continue
		}
		out = append(out, s)
	}
	return out
}

// Predict selects the most specific tier with enough samples: exact bucket,
// then facility average, then global average. With no history at all it
// returns BasisNone and zero confidence (cold start, never a panic or a
// fabricated number).
func (h History) Predict(b Bucket, minSamples int) Prediction {
	if minSamples <= 0 {
		minSamples = DefaultMinSamples
	}
	b.StopType = NormalizeStopType(b.StopType)
	overhead := h.overhead()

	basis := BasisNone
	var selected []Sample
	if exact := h.match(b, true); len(exact) >= minSamples {
		basis, selected = BasisBucket, exact
	} else if facility := h.match(b, false); len(facility) >= minSamples {
		basis, selected = BasisFacility, facility
	} else if len(h.Samples) > 0 {
		basis, selected = BasisGlobal, h.Samples
	}

	p := Prediction{Basis: basis, Bucket: b}
	if basis == BasisNone {
		return p
	}

	totals := make([]float64, 0, len(selected))
	for _, s := range selected {
		totals = append(totals, h.totalOf(s, overhead))
	}
	p.SampleCount = len(totals)
	p.ExpectedMinutes = roundMinutes(mean(totals))
	spread := spreadMinutes(totals, p.ExpectedMinutes)
	p.LowMinutes = maxInt(0, p.ExpectedMinutes-spread)
	p.HighMinutes = p.ExpectedMinutes + spread

	share := h.serviceShare(overhead)
	p.ServiceMinutes, p.WaitingMinutes, p.GateMinutes = components(selected, p.ExpectedMinutes, share)
	p.Confidence = confidence(basis, p.SampleCount)
	return p
}

// components averages the dock components that were actually observed and
// derives the missing ones from the expected total, never letting the parts
// exceed the whole.
func components(samples []Sample, expected int, share float64) (service, waiting, gate int) {
	var svc, wait, gateVals []float64
	for _, s := range samples {
		if s.HasService {
			svc = append(svc, s.ServiceMinutes)
		}
		if s.HasWaiting {
			wait = append(wait, s.WaitingMinutes)
		}
		if s.HasGate {
			gateVals = append(gateVals, s.GateMinutes)
		}
	}
	if len(svc) > 0 {
		service = roundMinutes(mean(svc))
	} else {
		service = roundMinutes(float64(expected) * share)
	}
	if service > expected {
		service = expected
	}
	if len(wait) > 0 {
		waiting = roundMinutes(mean(wait))
	} else {
		waiting = roundMinutes(float64(expected-service) * 0.25)
	}
	if waiting > expected-service {
		waiting = expected - service
	}
	if len(gateVals) > 0 {
		gate = roundMinutes(mean(gateVals))
	} else {
		gate = expected - service - waiting
	}
	for gate+service+waiting > expected && gate > 0 {
		gate--
	}
	for gate+service+waiting > expected && waiting > 0 {
		waiting--
	}
	if gate < 0 {
		gate = 0
	}
	return service, waiting, gate
}

// confidence rewards specificity and sample count. Facility/global tiers are
// capped well below a full bucket so a caller can tell them apart.
func confidence(basis string, n int) float64 {
	var c float64
	switch basis {
	case BasisBucket:
		c = 0.4 + 0.1*float64(n)
		if c > 0.95 {
			c = 0.95
		}
	case BasisFacility:
		c = 0.15 + 0.05*float64(n)
		if c > 0.5 {
			c = 0.5
		}
	case BasisGlobal:
		c = 0.05 + 0.02*float64(n)
		if c > 0.3 {
			c = 0.3
		}
	}
	return math.Round(c*100) / 100
}

func spreadMinutes(totals []float64, expected int) int {
	if len(totals) < 2 {
		return maxInt(10, int(math.Round(float64(expected)*0.2)))
	}
	m := mean(totals)
	var sum float64
	for _, v := range totals {
		d := v - m
		sum += d * d
	}
	sd := math.Sqrt(sum / float64(len(totals)))
	return maxInt(10, int(math.Round(1.28*sd)))
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func roundMinutes(v float64) int {
	if v <= 0 {
		return 0
	}
	return int(math.Round(v))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// TripStop is one stop of a trip with its planned/actual clock.
type TripStop struct {
	ID             string
	Sequence       int
	StopType       string
	Status         string
	PlannedArrival *time.Time
	ActualArrival  *time.Time
}

// TripContext is the prediction input for a trip.
type TripContext struct {
	TripID      string
	FacilityID  string
	VehicleType string
	Stops       []TripStop
}

// StopPrediction is one stop's forecast.
type StopPrediction struct {
	StopID       string     `json:"stop_id"`
	StopSequence int        `json:"stop_sequence"`
	StopType     string     `json:"stop_type"`
	Status       string     `json:"status"`
	At           time.Time  `json:"at"`
	Prediction   Prediction `json:"prediction"`
}

// TripPrediction is the whole-trip forecast: per pending stop plus the total.
type TripPrediction struct {
	TripID       string           `json:"trip_id"`
	FacilityID   string           `json:"facility_id,omitempty"`
	VehicleType  string           `json:"vehicle_type,omitempty"`
	TotalMinutes int              `json:"total_minutes"`
	NextStop     *StopPrediction  `json:"next_stop,omitempty"`
	Stops        []StopPrediction `json:"stops"`
}

// VisitContext identifies one yard visit to predict.
type VisitContext struct {
	VisitID     string
	FacilityID  string
	Purpose     string
	VehicleType string
	At          time.Time
}

// ClosedVisit is a visit that just gated out, fed to the deviation check.
type ClosedVisit struct {
	VisitID    string
	FacilityID string
	VehicleID  string
	TripID     string
	Purpose    string
	EnteredAt  time.Time
	ExitedAt   time.Time
}

// Deviation is the predicted-vs-actual outcome for a closed visit. AlertRaised
// reports whether this call created the canonical alert (deduped per visit).
type Deviation struct {
	VisitID          string  `json:"visit_id"`
	PredictedMinutes int     `json:"predicted_minutes"`
	ActualMinutes    int     `json:"actual_minutes"`
	OverMinutes      int     `json:"over_minutes"`
	Basis            string  `json:"basis"`
	Confidence       float64 `json:"confidence"`
	SampleCount      int     `json:"sample_count"`
	AlertRaised      bool    `json:"alert_raised"`
}

// DedupKey is the canonical alert key for a visit: source:alert_type:entity.
func DedupKey(visitID string) string {
	return "yard:yard_tat_exceeded:" + visitID
}
