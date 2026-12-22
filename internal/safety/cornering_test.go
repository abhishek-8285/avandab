package safety

import (
	"testing"
	"time"
)

func snapHeading(ts time.Time, speed, heading float64) snapshot {
	return snapshot{
		id: "s", vehicleID: "v1", driverID: "d1", ts: ts,
		speed: speed, heading: heading, hasHeading: true,
	}
}

func TestDetectCorneringRightTurn(t *testing.T) {
	p := testPolicy()
	st := newState()
	t0 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)

	var evs []detectedEvent
	for i, h := range []float64{0, 10, 20, 30} {
		evs = append(evs, detect(p, st, snapHeading(t0.Add(time.Duration(i)*time.Second), 50, h), time.UTC)...)
	}
	if len(evs) != 1 || evs[0].eventType != EventHarshCornering {
		t.Fatalf("30 deg right turn must emit one harsh_cornering event, got %v", evs)
	}
	if evs[0].metadata == "" || !contains(evs[0].metadata, `"direction":"right"`) {
		t.Fatalf("expected right direction metadata, got %s", evs[0].metadata)
	}
}

func TestDetectCorneringLeftTurn(t *testing.T) {
	p := testPolicy()
	st := newState()
	t0 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)

	var evs []detectedEvent
	for i, h := range []float64{90, 80, 70, 60} {
		evs = append(evs, detect(p, st, snapHeading(t0.Add(time.Duration(i)*time.Second), 45, h), time.UTC)...)
	}
	if len(evs) != 1 || evs[0].eventType != EventHarshCornering {
		t.Fatalf("30 deg left turn must emit one harsh_cornering event, got %v", evs)
	}
	if !contains(evs[0].metadata, `"direction":"left"`) {
		t.Fatalf("expected left direction metadata, got %s", evs[0].metadata)
	}
}

func TestDetectCorneringStraightRoadAndJitter(t *testing.T) {
	p := testPolicy()
	st := newState()
	t0 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)

	headings := []float64{90, 90, 91, 89, 90, 92, 88}
	for i, h := range headings {
		if evs := detect(p, st, snapHeading(t0.Add(time.Duration(i)*time.Second), 60, h), time.UTC); len(evs) != 0 {
			t.Fatalf("straight road with GPS jitter must not emit, frame %d got %v", i, evs)
		}
	}
}

func TestDetectCorneringBelowSpeedThreshold(t *testing.T) {
	p := testPolicy()
	st := newState()
	t0 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)

	for i, h := range []float64{0, 20, 40, 60} {
		if evs := detect(p, st, snapHeading(t0.Add(time.Duration(i)*time.Second), p.CorneringMinSpeedKmh-1, h), time.UTC); len(evs) != 0 {
			t.Fatalf("turns below min speed must not emit, frame %d got %v", i, evs)
		}
	}
}

func TestDetectCorneringCooldownDedupes(t *testing.T) {
	p := testPolicy()
	st := newState()
	t0 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)

	count := 0
	run := func(start time.Time, base float64) {
		for i := 0; i < 4; i++ {
			count += len(detect(p, st, snapHeading(start.Add(time.Duration(i)*time.Second), 50, base+float64(i)*10), time.UTC))
		}
	}
	run(t0, 0)
	run(t0.Add(10*time.Second), 100) // second sharp turn inside the cooldown
	if count != 1 {
		t.Fatalf("cooldown must suppress the second cornering event, got %d", count)
	}
}

func TestDetectCorneringHandlesNorthWrap(t *testing.T) {
	p := testPolicy()
	st := newState()
	t0 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)

	var evs []detectedEvent
	for i, h := range []float64{350, 0, 10, 20} {
		evs = append(evs, detect(p, st, snapHeading(t0.Add(time.Duration(i)*time.Second), 50, h), time.UTC)...)
	}
	if len(evs) != 1 {
		t.Fatalf("heading wrap across north must be +30 deg, not -330, got %v", evs)
	}
}

func TestDetectCorneringWindowExpires(t *testing.T) {
	p := testPolicy()
	st := newState()
	t0 := time.Date(2026, 8, 20, 10, 0, 0, 0, time.UTC)

	// 20 deg over 10 s is a normal curve, not a harsh corner: the first
	// sample leaves the 3 s window before the threshold is reached.
	var evs []detectedEvent
	for i := 0; i < 5; i++ {
		evs = append(evs, detect(p, st, snapHeading(t0.Add(time.Duration(i*3)*time.Second), 60, float64(i)*5), time.UTC)...)
	}
	if len(evs) != 0 {
		t.Fatalf("slow 20 deg curve over 12 s must not emit, got %v", evs)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
