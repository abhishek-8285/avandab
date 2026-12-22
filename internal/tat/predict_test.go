package tat

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func yardSample(facility, stopType, vehicleType string, hour int, minutes float64) Sample {
	return Sample{
		Source:      SourceYard,
		FacilityID:  facility,
		StopType:    NormalizeStopType(stopType),
		HourBucket:  hour,
		VehicleType: vehicleType,
		Minutes:     minutes,
	}
}

func stopSample(facility, stopType, vehicleType string, hour int, minutes float64) Sample {
	return Sample{
		Source:         SourceStop,
		FacilityID:     facility,
		StopType:       NormalizeStopType(stopType),
		HourBucket:     hour,
		VehicleType:    vehicleType,
		Minutes:        minutes,
		ServiceMinutes: minutes,
		HasService:     true,
	}
}

func TestPredict_BucketSelectionAndFallback(t *testing.T) {
	key := Bucket{FacilityID: "fac-a", StopType: "pickup", HourBucket: 2, VehicleType: "truck"}

	h := History{Samples: []Sample{
		yardSample("fac-a", "LOADING", "truck", 2, 60),
		yardSample("fac-a", "LOADING", "truck", 2, 70),
		yardSample("fac-a", "LOADING", "truck", 2, 80),
	}}
	p := h.Predict(key, 3)
	assert.Equal(t, BasisBucket, p.Basis)
	assert.Equal(t, 70, p.ExpectedMinutes)
	assert.Equal(t, 3, p.SampleCount)

	// Two exact samples are not enough: fall back to the facility average.
	h = History{Samples: []Sample{
		yardSample("fac-a", "LOADING", "truck", 2, 60),
		yardSample("fac-a", "LOADING", "truck", 2, 80),
		yardSample("fac-a", "UNLOADING", "van", 5, 100),
		yardSample("fac-a", "UNLOADING", "van", 5, 120),
		yardSample("fac-a", "UNLOADING", "van", 5, 140),
	}}
	p = h.Predict(key, 3)
	assert.Equal(t, BasisFacility, p.Basis)
	assert.Equal(t, 100, p.ExpectedMinutes, "(60+80+100+120+140)/5")

	// Facility has too few samples: global average.
	h = History{Samples: []Sample{
		yardSample("fac-b", "LOADING", "truck", 0, 40),
		yardSample("fac-b", "LOADING", "truck", 0, 60),
	}}
	p = h.Predict(key, 3)
	assert.Equal(t, BasisGlobal, p.Basis)
	assert.Equal(t, 50, p.ExpectedMinutes)
	assert.Equal(t, 2, p.SampleCount)

	// Nothing at all: cold start.
	p = History{}.Predict(key, 3)
	assert.Equal(t, BasisNone, p.Basis)
	assert.Equal(t, 0, p.ExpectedMinutes)
	assert.Equal(t, 0, p.SampleCount)
	assert.Zero(t, p.Confidence)
}

func TestPredict_ConfidenceRanksAndCaps(t *testing.T) {
	bucketSamples := []Sample{}
	for i := 0; i < 10; i++ {
		bucketSamples = append(bucketSamples, yardSample("fac-a", "LOADING", "truck", 2, 60))
	}
	facilitySamples := []Sample{
		yardSample("fac-a", "LOADING", "truck", 2, 60),
		yardSample("fac-a", "LOADING", "truck", 2, 60),
		yardSample("fac-a", "LOADING", "truck", 2, 60),
	}
	h := History{Samples: append(append([]Sample{}, bucketSamples...), facilitySamples...)}
	p := h.Predict(Bucket{FacilityID: "fac-a", StopType: "pickup", HourBucket: 2, VehicleType: "truck"}, 3)
	assert.Equal(t, BasisBucket, p.Basis)
	assert.Equal(t, 0.95, p.Confidence, "bucket confidence caps at 0.95")

	h = History{Samples: []Sample{
		yardSample("fac-b", "LOADING", "truck", 2, 60),
		yardSample("fac-b", "LOADING", "truck", 2, 60),
		yardSample("fac-b", "LOADING", "truck", 2, 60),
	}}
	p = h.Predict(Bucket{FacilityID: "fac-b", StopType: "pickup", HourBucket: 2, VehicleType: "truck"}, 3)
	assert.Equal(t, BasisBucket, p.Basis)
	assert.InDelta(t, 0.7, p.Confidence, 0.001, "0.4 + 0.1*3")

	h = History{Samples: []Sample{
		yardSample("fac-a", "LOADING", "truck", 0, 60),
		yardSample("fac-a", "LOADING", "truck", 0, 60),
		yardSample("fac-a", "LOADING", "truck", 0, 60),
	}}
	p = h.Predict(Bucket{FacilityID: "fac-a", StopType: "pickup", HourBucket: 2, VehicleType: "truck"}, 3)
	assert.Equal(t, BasisFacility, p.Basis)
	assert.InDelta(t, 0.3, p.Confidence, 0.001, "0.15 + 0.05*3")

	h = History{Samples: []Sample{
		yardSample("fac-b", "LOADING", "truck", 2, 60),
		yardSample("fac-b", "LOADING", "truck", 2, 60),
	}}
	p = h.Predict(Bucket{FacilityID: "fac-a", StopType: "pickup", HourBucket: 2, VehicleType: "truck"}, 3)
	assert.Equal(t, BasisGlobal, p.Basis)
	assert.InDelta(t, 0.09, p.Confidence, 0.001, "0.05 + 0.02*2")
	assert.Less(t, p.Confidence, 0.3)
}

func TestPredict_ColdStartNeverFabricates(t *testing.T) {
	key := Bucket{FacilityID: "fac-a", StopType: "drop", HourBucket: 1, VehicleType: "van"}
	h := History{Samples: []Sample{
		stopSample("fac-a", "drop", "van", 1, 45),
		stopSample("fac-a", "drop", "van", 1, 55),
	}}
	p := h.Predict(key, 3)
	assert.Equal(t, BasisGlobal, p.Basis, "two samples < min 3 falls through, never zero-filled")
	assert.Equal(t, 2, p.SampleCount)
	assert.Positive(t, p.ExpectedMinutes)

	// Same input at minSamples=2 selects the exact bucket.
	p = h.Predict(key, 2)
	assert.Equal(t, BasisBucket, p.Basis)
}

func TestPredict_MathAndComponents(t *testing.T) {
	s := func(mins, wait, svc, gate float64) Sample {
		return Sample{
			Source: SourceYard, FacilityID: "fac-a", StopType: "pickup", HourBucket: 2, VehicleType: "truck",
			Minutes: mins, WaitingMinutes: wait, ServiceMinutes: svc, GateMinutes: gate,
			HasWaiting: true, HasService: true, HasGate: true,
		}
	}
	h := History{Samples: []Sample{s(60, 10, 40, 10), s(60, 10, 40, 10), s(60, 10, 40, 10)}}
	p := h.Predict(Bucket{FacilityID: "fac-a", StopType: "pickup", HourBucket: 2, VehicleType: "truck"}, 3)
	assert.Equal(t, 60, p.ExpectedMinutes)
	assert.Equal(t, 40, p.ServiceMinutes)
	assert.Equal(t, 10, p.WaitingMinutes)
	assert.Equal(t, 10, p.GateMinutes)
	assert.LessOrEqual(t, p.ServiceMinutes+p.WaitingMinutes+p.GateMinutes, p.ExpectedMinutes)
	assert.Less(t, p.LowMinutes, p.ExpectedMinutes)
	assert.Greater(t, p.HighMinutes, p.ExpectedMinutes)

	// Stop-only history: overhead is folded into the total, service stays exact.
	h = History{Samples: []Sample{
		stopSample("fac-a", "pickup", "truck", 2, 50),
		stopSample("fac-a", "pickup", "truck", 2, 50),
		stopSample("fac-a", "pickup", "truck", 2, 50),
	}}
	p = h.Predict(Bucket{FacilityID: "fac-a", StopType: "pickup", HourBucket: 2, VehicleType: "truck"}, 3)
	assert.Equal(t, 70, p.ExpectedMinutes, "50 min service + 20 min default overhead")
	assert.Equal(t, 50, p.ServiceMinutes)
	assert.Equal(t, 5, p.WaitingMinutes)
	assert.Equal(t, 15, p.GateMinutes)
}

func TestHourBucketAndStopTypeNormalization(t *testing.T) {
	assert.Equal(t, 0, HourOf(time.Date(2026, 1, 1, 3, 59, 0, 0, time.UTC)))
	assert.Equal(t, 1, HourOf(time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC)))
	assert.Equal(t, 2, HourOf(time.Date(2026, 1, 1, 9, 30, 0, 0, time.UTC)))
	assert.Equal(t, -1, HourOf(time.Time{}))
	assert.Equal(t, HourBuckets, 6)

	assert.Equal(t, "pickup", NormalizeStopType("LOADING"))
	assert.Equal(t, "pickup", NormalizeStopType("pickup"))
	assert.Equal(t, "drop", NormalizeStopType("UNLOADING"))
	assert.Equal(t, "drop", NormalizeStopType("drop"))
	assert.Equal(t, "weighing", NormalizeStopType("WEIGHING"))
}
