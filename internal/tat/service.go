package tat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	alertpipeline "transport-app/internal/alerts/pipeline"
)

// Sentinel errors mapped by handlers.
var (
	ErrNotFound = errors.New("tat record not found")
	ErrInvalid  = errors.New("invalid tat input")
)

// AlertSink is the existing canonical alert pipeline.
type AlertSink interface {
	Ingest(ctx context.Context, ev alertpipeline.IngestEvent) error
}

// Service computes TAT forecasts and raises detention-style alerts.
type Service struct {
	repo             *Repository
	clock            func() time.Time
	minSamples       int
	deviationFactor  float64
	deviationMinutes int
	lookbackDays     int
	sink             AlertSink
}

// NewService wires the predictor against the database.
func NewService(db *sql.DB) *Service {
	return &Service{
		repo:             NewRepository(db),
		clock:            func() time.Time { return time.Now().UTC() },
		minSamples:       DefaultMinSamples,
		deviationFactor:  DefaultDeviationFactor,
		deviationMinutes: DefaultDeviationMinutes,
		lookbackDays:     DefaultLookbackDays,
	}
}

// WithClock injects a clock for deterministic tests.
func (s *Service) WithClock(now func() time.Time) *Service {
	if now != nil {
		s.clock = now
	}
	return s
}

// WithAlertSink attaches the canonical alert pipeline.
func (s *Service) WithAlertSink(sink AlertSink) *Service {
	s.sink = sink
	return s
}

// WithThresholds overrides the cold-start and deviation gates (tests).
func (s *Service) WithThresholds(minSamples int, factor float64, minutes int) *Service {
	if minSamples > 0 {
		s.minSamples = minSamples
	}
	if factor > 0 {
		s.deviationFactor = factor
	}
	if minutes >= 0 {
		s.deviationMinutes = minutes
	}
	return s
}

// WithLookbackDays narrows or widens the history window.
func (s *Service) WithLookbackDays(days int) *Service {
	if days > 0 {
		s.lookbackDays = days
	}
	return s
}

func (s *Service) now() time.Time {
	if s.clock == nil {
		return time.Now().UTC()
	}
	return s.clock().UTC()
}

func (s *Service) since(at time.Time) time.Time {
	return at.AddDate(0, 0, -s.lookbackDays)
}

func (s *Service) loadHistory(ctx context.Context, tenantID string, at time.Time, excludeVisitID string) (History, error) {
	return s.repo.LoadHistory(ctx, tenantID, s.since(at), excludeVisitID)
}

func (s *Service) predictVisit(h History, in VisitContext) Prediction {
	at := in.At
	if at.IsZero() {
		at = s.now()
	}
	return h.Predict(Bucket{
		FacilityID:  strings.TrimSpace(in.FacilityID),
		StopType:    NormalizeStopType(in.Purpose),
		HourBucket:  HourOf(at),
		VehicleType: strings.TrimSpace(in.VehicleType),
	}, s.minSamples)
}

// PredictVisit forecasts one yard visit from tenant history.
func (s *Service) PredictVisit(ctx context.Context, tenantID string, in VisitContext) (Prediction, error) {
	if strings.TrimSpace(tenantID) == "" {
		return Prediction{}, fmt.Errorf("%w: tenant is required", ErrInvalid)
	}
	at := in.At
	if at.IsZero() {
		at = s.now()
	}
	h, err := s.loadHistory(ctx, tenantID, at, "")
	if err != nil {
		return Prediction{}, err
	}
	return s.predictVisit(h, in), nil
}

// PredictVisits forecasts a batch of visits with one history read. The map is
// keyed by visit id; contexts without an id are skipped.
func (s *Service) PredictVisits(ctx context.Context, tenantID string, in []VisitContext) (map[string]*Prediction, error) {
	if strings.TrimSpace(tenantID) == "" {
		return nil, fmt.Errorf("%w: tenant is required", ErrInvalid)
	}
	if len(in) == 0 {
		return map[string]*Prediction{}, nil
	}
	at := s.now()
	for _, v := range in {
		if !v.At.IsZero() {
			at = v.At
			break
		}
	}
	h, err := s.loadHistory(ctx, tenantID, at, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]*Prediction, len(in))
	for _, v := range in {
		if v.VisitID == "" {
			continue
		}
		p := s.predictVisit(h, v)
		out[v.VisitID] = &p
	}
	return out, nil
}

// activeStop reports whether a stop still contributes to the forecast.
func activeStop(status string) bool {
	switch status {
	case "completed", "skipped", "failed":
		return false
	default:
		return true
	}
}

// PredictTrip forecasts every pending stop of a trip. Another tenant's trip
// is ErrNotFound.
func (s *Service) PredictTrip(ctx context.Context, tenantID, tripID string) (*TripPrediction, error) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(tripID) == "" {
		return nil, fmt.Errorf("%w: tenant and trip are required", ErrInvalid)
	}
	tc, err := s.repo.LoadTripContext(ctx, tenantID, tripID)
	if err != nil {
		return nil, err
	}
	at := s.now()
	h, err := s.loadHistory(ctx, tenantID, at, "")
	if err != nil {
		return nil, err
	}
	tp := &TripPrediction{TripID: tripID, FacilityID: tc.FacilityID, VehicleType: tc.VehicleType}
	for _, st := range tc.Stops {
		if !activeStop(st.Status) {
			continue
		}
		when := at
		if st.ActualArrival != nil {
			when = *st.ActualArrival
		} else if st.PlannedArrival != nil {
			when = *st.PlannedArrival
		}
		p := h.Predict(Bucket{
			FacilityID:  tc.FacilityID,
			StopType:    NormalizeStopType(st.StopType),
			HourBucket:  HourOf(when),
			VehicleType: tc.VehicleType,
		}, s.minSamples)
		tp.Stops = append(tp.Stops, StopPrediction{
			StopID:       st.ID,
			StopSequence: st.Sequence,
			StopType:     st.StopType,
			Status:       st.Status,
			At:           when,
			Prediction:   p,
		})
		tp.TotalMinutes += p.ExpectedMinutes
	}
	if len(tp.Stops) > 0 {
		next := tp.Stops[0]
		tp.NextStop = &next
	}
	return tp, nil
}

// CheckDeviation compares a just-closed visit against its prediction and, when
// actual exceeds both the ratio and the absolute margin, raises one canonical
// alert through the existing pipeline. The alert is deduped per visit: the
// pipeline key is yard:yard_tat_exceeded:<visit id> and a prior alert of any
// status suppresses a second one.
func (s *Service) CheckDeviation(ctx context.Context, tenantID string, in ClosedVisit) (*Deviation, error) {
	if strings.TrimSpace(tenantID) == "" || in.VisitID == "" ||
		in.EnteredAt.IsZero() || in.ExitedAt.IsZero() {
		return nil, fmt.Errorf("%w: tenant, visit and gate times are required", ErrInvalid)
	}
	actual := int(math.Round(in.ExitedAt.Sub(in.EnteredAt).Minutes()))
	if actual <= 0 {
		return nil, nil
	}
	h, err := s.loadHistory(ctx, tenantID, in.EnteredAt, in.VisitID)
	if err != nil {
		return nil, err
	}
	p := h.Predict(Bucket{
		FacilityID: strings.TrimSpace(in.FacilityID),
		StopType:   NormalizeStopType(in.Purpose),
		HourBucket: HourOf(in.EnteredAt),
	}, s.minSamples)
	if p.Basis == BasisNone || p.ExpectedMinutes <= 0 {
		return nil, nil
	}
	over := actual - p.ExpectedMinutes
	if over < s.deviationMinutes || float64(actual) < float64(p.ExpectedMinutes)*s.deviationFactor {
		return nil, nil
	}
	dev := &Deviation{
		VisitID:          in.VisitID,
		PredictedMinutes: p.ExpectedMinutes,
		ActualMinutes:    actual,
		OverMinutes:      over,
		Basis:            p.Basis,
		Confidence:       p.Confidence,
		SampleCount:      p.SampleCount,
	}
	if s.sink == nil {
		return dev, nil
	}
	exists, err := s.repo.AlertExists(ctx, tenantID, DedupKey(in.VisitID))
	if err != nil {
		return dev, err
	}
	if exists {
		return dev, nil
	}
	err = s.sink.Ingest(ctx, alertpipeline.IngestEvent{
		Source:    "yard",
		AlertType: "yard_tat_exceeded",
		Severity:  "warning",
		Title:     "Yard turnaround exceeded prediction",
		Message: fmt.Sprintf("Visit %s at facility %s took %d min vs %d min predicted (%d over, basis %s, n=%d)",
			in.VisitID, in.FacilityID, actual, p.ExpectedMinutes, over, p.Basis, p.SampleCount),
		EntityType: "yard_visit",
		EntityID:   in.VisitID,
		TenantID:   tenantID,
		Metadata: map[string]interface{}{
			"facility_id":       in.FacilityID,
			"vehicle_id":        in.VehicleID,
			"trip_id":           in.TripID,
			"predicted_minutes": p.ExpectedMinutes,
			"actual_minutes":    actual,
			"over_minutes":      over,
			"prediction_basis":  p.Basis,
			"confidence":        p.Confidence,
			"sample_count":      p.SampleCount,
		},
	})
	dev.AlertRaised = err == nil
	return dev, err
}
