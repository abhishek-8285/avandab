package tyre

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// TPMS alert types raised through the existing alerts pipeline.
const (
	TPMSAlertLowPressure = "tpms_low_pressure"
	TPMSAlertRapidLeak   = "tpms_rapid_leak"
	TPMSAlertHighTemp    = "tpms_high_temp"
	TPMSAlertOffline     = "tpms_sensor_offline"
	TPMSAlertMissing     = "tpms_sensor_missing"
)

// Pressure defaults (kPa). 690 kPa ~ 100 psi is a common truck tyre target.
const (
	DefaultRecommendedKPA    = 690.0
	DefaultLowPressureRatio  = 0.80
	DefaultCriticalRatio     = 0.60
	DefaultMaxTempC          = 80.0
	DefaultOfflineAfter      = 24 * time.Hour
	DefaultRapidLeakKPA      = 100.0
	DefaultRapidLeakWindow   = 10 * time.Minute
	maxPlausiblePressureKPA  = 2000.0
	minPlausibleTemperatureC = -60.0
	maxPlausibleTemperatureC = 150.0
)

var (
	ErrTPMSInvalidFrame   = errors.New("invalid tpms frame")
	ErrTPMSTenantRequired = errors.New("tpms: tenant id required")
)

// TPMSFrame is one decoded tyre sensor frame.
type TPMSFrame struct {
	SensorID     string
	TyreID       string
	VehicleID    string
	AxlePosition string
	PressureKPA  float64
	TempC        float64
	BatteryPct   *int
	ObservedAt   time.Time
}

// TPMSProvider decodes TPMS gateway frames. The documented JSON shape is:
//
//	{"sensor_id":"TPMS-01","tyre_id":"tyre-...","vehicle_id":"veh-...",
//	 "axle_position":"FL","pressure_kpa":690,"temp_c":42.5,
//	 "battery_pct":87,"observed_at":"2026-12-21T10:00:00Z"}
//
// tyre_id is optional when vehicle_id + axle_position identify the wheel.
// Unknown fields and out-of-range values are rejected (fail closed).
type TPMSProvider struct{}

func (TPMSProvider) Name() string { return "tpms" }

type tpmsWireFrame struct {
	SensorID     *string    `json:"sensor_id"`
	TyreID       string     `json:"tyre_id"`
	VehicleID    string     `json:"vehicle_id"`
	AxlePosition string     `json:"axle_position"`
	PressureKPA  *float64   `json:"pressure_kpa"`
	TempC        *float64   `json:"temp_c"`
	BatteryPct   *int       `json:"battery_pct"`
	ObservedAt   *time.Time `json:"observed_at"`
}

// Decode parses one documented JSON frame and validates its ranges.
func (TPMSProvider) Decode(raw []byte) (TPMSFrame, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var wire tpmsWireFrame
	if err := dec.Decode(&wire); err != nil {
		return TPMSFrame{}, fmt.Errorf("%w: %v", ErrTPMSInvalidFrame, err)
	}
	if dec.More() {
		return TPMSFrame{}, fmt.Errorf("%w: trailing data", ErrTPMSInvalidFrame)
	}
	if wire.SensorID == nil || strings.TrimSpace(*wire.SensorID) == "" {
		return TPMSFrame{}, fmt.Errorf("%w: sensor_id required", ErrTPMSInvalidFrame)
	}
	if wire.PressureKPA == nil || wire.TempC == nil {
		return TPMSFrame{}, fmt.Errorf("%w: pressure_kpa and temp_c required", ErrTPMSInvalidFrame)
	}
	if wire.ObservedAt == nil || wire.ObservedAt.IsZero() {
		return TPMSFrame{}, fmt.Errorf("%w: observed_at required", ErrTPMSInvalidFrame)
	}
	p, tc := *wire.PressureKPA, *wire.TempC
	if p < 0 || p > maxPlausiblePressureKPA {
		return TPMSFrame{}, fmt.Errorf("%w: pressure_kpa out of range", ErrTPMSInvalidFrame)
	}
	if tc < minPlausibleTemperatureC || tc > maxPlausibleTemperatureC {
		return TPMSFrame{}, fmt.Errorf("%w: temp_c out of range", ErrTPMSInvalidFrame)
	}
	if wire.BatteryPct != nil && (*wire.BatteryPct < 0 || *wire.BatteryPct > 100) {
		return TPMSFrame{}, fmt.Errorf("%w: battery_pct out of range", ErrTPMSInvalidFrame)
	}
	return TPMSFrame{
		SensorID:     strings.TrimSpace(*wire.SensorID),
		TyreID:       strings.TrimSpace(wire.TyreID),
		VehicleID:    strings.TrimSpace(wire.VehicleID),
		AxlePosition: strings.ToUpper(strings.TrimSpace(wire.AxlePosition)),
		PressureKPA:  p,
		TempC:        tc,
		BatteryPct:   wire.BatteryPct,
		ObservedAt:   wire.ObservedAt.UTC(),
	}, nil
}

// TPMSReading is one persisted per-wheel sensor reading.
type TPMSReading struct {
	ID           string    `json:"id"`
	TenantID     string    `json:"tenant_id"`
	SensorID     string    `json:"sensor_id"`
	TyreID       string    `json:"tyre_id,omitempty"`
	VehicleID    string    `json:"vehicle_id,omitempty"`
	AxlePosition string    `json:"axle_position,omitempty"`
	PressureKPA  float64   `json:"pressure_kpa"`
	TempC        float64   `json:"temp_c"`
	BatteryPct   *int      `json:"battery_pct,omitempty"`
	ObservedAt   time.Time `json:"observed_at"`
	ReceivedAt   time.Time `json:"received_at"`
	Status       string    `json:"status,omitempty"` // derived for the cockpit
}

// TyrePressureSpec is the per-tyre pressure envelope. Zero values fall back
// to the package defaults.
type TyrePressureSpec struct {
	TyreID              string    `json:"tyre_id"`
	TenantID            string    `json:"tenant_id"`
	SensorID            string    `json:"sensor_id,omitempty"`
	RecommendedKPA      float64   `json:"recommended_kpa"`
	MinKPA              *float64  `json:"min_kpa,omitempty"`
	MaxTempC            float64   `json:"max_temp_c"`
	OfflineAfterSeconds int       `json:"offline_after_seconds"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// EffectiveMinKPA is the explicit floor, else 80% of the recommendation.
func (s TyrePressureSpec) EffectiveMinKPA() float64 {
	if s.MinKPA != nil && *s.MinKPA > 0 {
		return *s.MinKPA
	}
	rec := s.RecommendedKPA
	if rec <= 0 {
		rec = DefaultRecommendedKPA
	}
	return rec * DefaultLowPressureRatio
}

func (s TyrePressureSpec) CriticalKPA() float64 {
	rec := s.RecommendedKPA
	if rec <= 0 {
		rec = DefaultRecommendedKPA
	}
	return rec * DefaultCriticalRatio
}

func (s TyrePressureSpec) EffectiveMaxTempC() float64 {
	if s.MaxTempC > 0 {
		return s.MaxTempC
	}
	return DefaultMaxTempC
}

func (s TyrePressureSpec) OfflineAfter() time.Duration {
	if s.OfflineAfterSeconds > 0 {
		return time.Duration(s.OfflineAfterSeconds) * time.Second
	}
	return DefaultOfflineAfter
}

// TPMSAlert is a normalized alert handed to the existing pipeline.
type TPMSAlert struct {
	TenantID   string         `json:"tenant_id"`
	AlertType  string         `json:"alert_type"`
	Severity   string         `json:"severity"`
	Title      string         `json:"title"`
	Message    string         `json:"message"`
	EntityType string         `json:"entity_type"`
	EntityID   string         `json:"entity_id"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

// TPMSAlertSink raises a TPMS alert. The handler adapts it onto the alert
// pipeline; nil means alerts are not wired (readings still persist).
type TPMSAlertSink func(ctx context.Context, a TPMSAlert) error

// TPMSIngestResult reports what one frame changed.
type TPMSIngestResult struct {
	Reading  TPMSReading `json:"reading"`
	Inserted bool        `json:"inserted"`
	Alerts   []TPMSAlert `json:"alerts,omitempty"`
}

// TPMSService ingests sensor frames, projects the latest reading and
// evaluates the pressure/temperature/leak/offline rules.
type TPMSService struct {
	store  TPMSStore
	alerts TPMSAlertSink
	now    func() time.Time
}

func NewTPMSService(store TPMSStore) *TPMSService {
	return &TPMSService{store: store, now: func() time.Time { return time.Now().UTC() }}
}

func (s *TPMSService) WithAlerter(sink TPMSAlertSink) *TPMSService {
	s.alerts = sink
	return s
}

func (s *TPMSService) SetClock(now func() time.Time) *TPMSService {
	if now != nil {
		s.now = now
	}
	return s
}

// Ingest validates and persists one frame exactly once per sensor+observed_at,
// refreshes the latest projection and raises the derived alerts. A replay is a
// no-op: no second row, no second alert evaluation.
func (s *TPMSService) Ingest(ctx context.Context, tenantID string, frame TPMSFrame) (*TPMSIngestResult, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, ErrTPMSTenantRequired
	}
	if strings.TrimSpace(frame.SensorID) == "" || frame.ObservedAt.IsZero() {
		return nil, fmt.Errorf("%w: sensor_id and observed_at required", ErrTPMSInvalidFrame)
	}

	tyreID := strings.TrimSpace(frame.TyreID)
	vehicleID := strings.TrimSpace(frame.VehicleID)
	axle := strings.ToUpper(strings.TrimSpace(frame.AxlePosition))
	if tyreID != "" {
		t, err := s.store.GetByID(ctx, tenantID, tyreID)
		if err != nil {
			return nil, ErrTyreNotFound
		}
		if vehicleID == "" && t.VehicleID != nil {
			vehicleID = *t.VehicleID
		}
		if axle == "" && t.AxlePosition != nil {
			axle = *t.AxlePosition
		}
	} else if vehicleID != "" && axle != "" {
		if id, err := s.store.FindMountedTyreID(ctx, tenantID, vehicleID, axle); err == nil {
			tyreID = id
		}
	}

	spec, err := s.store.GetPressureSpec(ctx, tenantID, tyreID, frame.SensorID)
	if err != nil {
		return nil, err
	}
	if spec == nil {
		spec = &TyrePressureSpec{TenantID: tenantID, TyreID: tyreID, SensorID: frame.SensorID}
	}
	prev, err := s.store.LatestBefore(ctx, tenantID, frame.SensorID, frame.ObservedAt)
	if err != nil {
		return nil, err
	}

	reading := TPMSReading{
		ID:           "tpms_" + uuid.NewString(),
		TenantID:     tenantID,
		SensorID:     frame.SensorID,
		TyreID:       tyreID,
		VehicleID:    vehicleID,
		AxlePosition: axle,
		PressureKPA:  frame.PressureKPA,
		TempC:        frame.TempC,
		BatteryPct:   frame.BatteryPct,
		ObservedAt:   frame.ObservedAt.UTC(),
		ReceivedAt:   s.now().UTC(),
	}
	inserted, err := s.store.InsertReading(ctx, &reading)
	if err != nil {
		return nil, err
	}
	result := &TPMSIngestResult{Reading: reading, Inserted: inserted}
	if !inserted {
		return result, nil
	}
	if err := s.store.UpsertLatest(ctx, &reading); err != nil {
		return result, err
	}

	for _, alert := range evaluateTPMS(reading, prev, *spec) {
		result.Alerts = append(result.Alerts, alert)
		if s.alerts != nil {
			if err := s.alerts(ctx, alert); err != nil {
				return result, fmt.Errorf("raise %s: %w", alert.AlertType, err)
			}
		}
	}
	return result, nil
}

// evaluateTPMS applies the pressure, leak and temperature rules to one fresh
// reading. Every rule yields at most one alert per reading.
func evaluateTPMS(r TPMSReading, prev *TPMSReading, spec TyrePressureSpec) []TPMSAlert {
	entityType, entityID := "tyre", r.TyreID
	if entityID == "" {
		entityType, entityID = "tpms_sensor", r.SensorID
	}
	meta := map[string]any{
		"sensor_id":     r.SensorID,
		"tyre_id":       r.TyreID,
		"vehicle_id":    r.VehicleID,
		"axle_position": r.AxlePosition,
		"pressure_kpa":  r.PressureKPA,
		"temp_c":        r.TempC,
		"observed_at":   r.ObservedAt.Format(time.RFC3339),
	}
	var out []TPMSAlert

	minKPA := spec.EffectiveMinKPA()
	if r.PressureKPA < minKPA {
		severity := "warning"
		if r.PressureKPA <= spec.CriticalKPA() {
			severity = "critical"
		}
		out = append(out, TPMSAlert{
			TenantID: r.TenantID, AlertType: TPMSAlertLowPressure, Severity: severity,
			Title:      "TPMS low tyre pressure",
			Message:    fmt.Sprintf("Sensor %s reads %.0f kPa (floor %.0f kPa)", r.SensorID, r.PressureKPA, minKPA),
			EntityType: entityType, EntityID: entityID, Metadata: meta,
		})
	}

	if prev != nil {
		gap := r.ObservedAt.Sub(prev.ObservedAt)
		drop := prev.PressureKPA - r.PressureKPA
		if gap > 0 && gap <= DefaultRapidLeakWindow && drop >= DefaultRapidLeakKPA {
			out = append(out, TPMSAlert{
				TenantID: r.TenantID, AlertType: TPMSAlertRapidLeak, Severity: "critical",
				Title:      "TPMS rapid pressure loss",
				Message:    fmt.Sprintf("Sensor %s dropped %.0f kPa in %s", r.SensorID, drop, gap.Round(time.Second)),
				EntityType: entityType, EntityID: entityID, Metadata: meta,
			})
		}
	}

	if maxTemp := spec.EffectiveMaxTempC(); r.TempC >= maxTemp {
		out = append(out, TPMSAlert{
			TenantID: r.TenantID, AlertType: TPMSAlertHighTemp, Severity: "critical",
			Title:      "TPMS high tyre temperature",
			Message:    fmt.Sprintf("Sensor %s reads %.1f C (limit %.0f C)", r.SensorID, r.TempC, maxTemp),
			EntityType: entityType, EntityID: entityID, Metadata: meta,
		})
	}
	return out
}

// CheckOffline raises offline alerts for stale sensors and missing alerts for
// a tyre spec whose bound sensor never reported. Dedupe/cooldown stay in the
// alerts pipeline, so repeated sweeps re-notify at most once per cooldown.
func (s *TPMSService) CheckOffline(ctx context.Context, tenantID string, now time.Time) ([]TPMSAlert, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, ErrTPMSTenantRequired
	}
	latest, err := s.store.ListLatestReadings(ctx, tenantID, "")
	if err != nil {
		return nil, err
	}
	specs, err := s.store.ListPressureSpecs(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	specFor := func(r TPMSReading) TyrePressureSpec {
		for _, spec := range specs {
			if (spec.TyreID != "" && spec.TyreID == r.TyreID) ||
				(spec.SensorID != "" && spec.SensorID == r.SensorID) {
				return spec
			}
		}
		return TyrePressureSpec{}
	}

	seen := map[string]bool{}
	var out []TPMSAlert
	raise := func(a TPMSAlert) error {
		out = append(out, a)
		if s.alerts != nil {
			return s.alerts(ctx, a)
		}
		return nil
	}

	for _, r := range latest {
		seen[r.SensorID] = true
		spec := specFor(r)
		if now.Sub(r.ObservedAt) <= spec.OfflineAfter() {
			continue
		}
		entityType, entityID := "tyre", r.TyreID
		if entityID == "" {
			entityType, entityID = "tpms_sensor", r.SensorID
		}
		if err := raise(TPMSAlert{
			TenantID: tenantID, AlertType: TPMSAlertOffline, Severity: "warning",
			Title:      "TPMS sensor offline",
			Message:    fmt.Sprintf("Sensor %s last reported %s ago", r.SensorID, now.Sub(r.ObservedAt).Round(time.Minute)),
			EntityType: entityType, EntityID: entityID,
			Metadata: map[string]any{"sensor_id": r.SensorID, "tyre_id": r.TyreID,
				"last_seen_at": r.ObservedAt.Format(time.RFC3339)},
		}); err != nil {
			return out, err
		}
	}
	for _, spec := range specs {
		if spec.SensorID == "" || seen[spec.SensorID] {
			continue
		}
		if err := raise(TPMSAlert{
			TenantID: tenantID, AlertType: TPMSAlertMissing, Severity: "warning",
			Title:      "TPMS sensor missing",
			Message:    fmt.Sprintf("Tyre %s has sensor %s bound but no reading", spec.TyreID, spec.SensorID),
			EntityType: "tyre", EntityID: spec.TyreID,
			Metadata: map[string]any{"sensor_id": spec.SensorID, "tyre_id": spec.TyreID},
		}); err != nil {
			return out, err
		}
	}
	return out, nil
}

// PressureSpecInput is the cockpit's editable envelope.
type PressureSpecInput struct {
	SensorID            string   `json:"sensor_id"`
	RecommendedKPA      float64  `json:"recommended_kpa"`
	MinKPA              *float64 `json:"min_kpa"`
	MaxTempC            float64  `json:"max_temp_c"`
	OfflineAfterSeconds int      `json:"offline_after_seconds"`
}

// SetPressureSpec stores the tyre's envelope; the tyre must belong to tenant.
func (s *TPMSService) SetPressureSpec(ctx context.Context, tenantID, tyreID string, in PressureSpecInput) (*TyrePressureSpec, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, ErrTPMSTenantRequired
	}
	if _, err := s.store.GetByID(ctx, tenantID, tyreID); err != nil {
		return nil, ErrTyreNotFound
	}
	if in.RecommendedKPA <= 0 {
		in.RecommendedKPA = DefaultRecommendedKPA
	}
	if in.RecommendedKPA > maxPlausiblePressureKPA {
		return nil, fmt.Errorf("%w: recommended_kpa out of range", ErrTPMSInvalidFrame)
	}
	if in.MinKPA != nil && (*in.MinKPA < 0 || *in.MinKPA > in.RecommendedKPA) {
		return nil, fmt.Errorf("%w: min_kpa must be between 0 and recommended_kpa", ErrTPMSInvalidFrame)
	}
	if in.MaxTempC <= 0 {
		in.MaxTempC = DefaultMaxTempC
	}
	if in.OfflineAfterSeconds <= 0 {
		in.OfflineAfterSeconds = int(DefaultOfflineAfter / time.Second)
	}
	now := s.now().UTC()
	spec := &TyrePressureSpec{
		TyreID: tyreID, TenantID: tenantID, SensorID: strings.TrimSpace(in.SensorID),
		RecommendedKPA: in.RecommendedKPA, MinKPA: in.MinKPA, MaxTempC: in.MaxTempC,
		OfflineAfterSeconds: in.OfflineAfterSeconds, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertPressureSpec(ctx, spec); err != nil {
		return nil, err
	}
	stored, err := s.store.GetPressureSpec(ctx, tenantID, tyreID, spec.SensorID)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return spec, nil
	}
	return stored, nil
}

// Latest returns the tenant's latest readings (optionally one vehicle),
// annotated with a cockpit status.
func (s *TPMSService) Latest(ctx context.Context, tenantID, vehicleID string) ([]TPMSReading, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, ErrTPMSTenantRequired
	}
	readings, err := s.store.ListLatestReadings(ctx, tenantID, vehicleID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	for i := range readings {
		spec, _ := s.store.GetPressureSpec(ctx, tenantID, readings[i].TyreID, readings[i].SensorID)
		if spec == nil {
			spec = &TyrePressureSpec{}
		}
		readings[i].Status = readingStatus(readings[i], *spec, now)
	}
	return readings, nil
}

// TyreLatest returns the reading history of one tyre, newest first.
func (s *TPMSService) TyreLatest(ctx context.Context, tenantID, tyreID string) ([]TPMSReading, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, ErrTPMSTenantRequired
	}
	if _, err := s.store.GetByID(ctx, tenantID, tyreID); err != nil {
		return nil, ErrTyreNotFound
	}
	return s.store.ListTyreReadings(ctx, tenantID, tyreID, 50)
}

func readingStatus(r TPMSReading, spec TyrePressureSpec, now time.Time) string {
	switch {
	case now.Sub(r.ObservedAt) > spec.OfflineAfter():
		return "OFFLINE"
	case r.TempC >= spec.EffectiveMaxTempC():
		return "HOT"
	case r.PressureKPA <= spec.CriticalKPA():
		return "CRITICAL"
	case r.PressureKPA < spec.EffectiveMinKPA():
		return "LOW"
	default:
		return "OK"
	}
}
