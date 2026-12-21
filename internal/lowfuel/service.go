package lowfuel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	alertpipeline "transport-app/internal/alerts/pipeline"
	"transport-app/internal/shared"
)

// Ingester is the canonical alerts pipeline entry point.
type Ingester interface {
	Ingest(ctx context.Context, ev alertpipeline.IngestEvent) error
}

// Options tunes a Service.
type Options struct {
	// Now overrides the clock in tests.
	Now func() time.Time
	// MedianWindow is the smoothing window (default 5 samples).
	MedianWindow int
	// Logger defaults to slog.Default.
	Logger *slog.Logger
}

// DefaultMedianWindow bounds slosh without lagging a real drain too long.
const DefaultMedianWindow = 5

// faultThrottle keeps a dead sensor from writing one ledger row per frame.
const faultThrottle = 5 * time.Minute

// Service evaluates samples into the latched state and drives the canonical
// alert pipeline.
type Service struct {
	repo     *Repository
	ingester Ingester
	opt      Options
	log      *slog.Logger

	// mu serializes evaluation; the median window is per-vehicle in memory
	// (same single-instance model as the fuel engine) and rebuilt empty on
	// restart, so the first reading after boot smooths on itself.
	mu      sync.Mutex
	windows map[string][]float64
}

// NewService builds a Service over the shared database.
func NewService(db *sql.DB, ingester Ingester, opts ...Options) *Service {
	return newService(NewRepository(db), ingester, opts...)
}

func newService(repo *Repository, ingester Ingester, opts ...Options) *Service {
	s := &Service{repo: repo, ingester: ingester, windows: map[string][]float64{}}
	if len(opts) > 0 {
		s.opt = opts[0]
	}
	if s.opt.MedianWindow <= 0 {
		s.opt.MedianWindow = DefaultMedianWindow
	}
	if s.opt.Now == nil {
		s.opt.Now = func() time.Time { return time.Now().UTC() }
	}
	s.log = s.opt.Logger
	if s.log == nil {
		s.log = slog.Default()
	}
	return s
}

func (s *Service) now() time.Time { return s.opt.Now().UTC() }

func tenantFor(ctx context.Context, explicit string) string {
	if id := string(shared.TenantIDFromContext(ctx)); id != "" {
		return id
	}
	return strings.TrimSpace(explicit)
}

func requireTenant(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", ErrTenantRequired
	}
	return id, nil
}

func ptr(v float64) *float64 { return &v }

// Evaluate folds one fuel reading into the vehicle's latch and, on a state
// transition, raises/clears through the alerts pipeline or appends a
// suppressed/sensor_fault ledger row.
func (s *Service) Evaluate(ctx context.Context, in Sample) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	tenantID, err := requireTenant(tenantFor(ctx, in.TenantID))
	if err != nil {
		return Result{}, err
	}
	vehicleID := strings.TrimSpace(in.VehicleID)
	if vehicleID == "" {
		return Result{}, fmt.Errorf("%w: vehicle_id required", ErrValidation)
	}
	capacity, fitted, err := s.repo.Vehicle(ctx, tenantID, vehicleID)
	if err != nil {
		return Result{}, err
	}
	if in.TankCapacityLitres > 0 {
		capacity = in.TankCapacityLitres
	}
	cfg, err := s.repo.RuleConfig(ctx, tenantID, vehicleID)
	if err != nil {
		return Result{}, err
	}
	now := s.now()
	occurred := in.OccurredAt
	if occurred.IsZero() {
		occurred = now
	}
	source := in.Source
	switch source {
	case SourceManual, SourceBackfill:
	default:
		source = SourceTelemetry
	}

	st, err := s.repo.GetState(ctx, tenantID, vehicleID)
	if errors.Is(err, ErrNotFound) {
		st = &State{VehicleID: vehicleID, TenantID: tenantID, State: StateNormal}
	} else if err != nil {
		return Result{}, err
	}

	unit := strings.ToLower(strings.TrimSpace(in.Unit))
	if unit == "" {
		unit = s.repo.LevelUnit(ctx, tenantID)
	}
	pct, normErr := NormalizeLevel(in.Level, unit, capacity)
	if !fitted || normErr != nil {
		s.recordFault(ctx, tenantID, vehicleID, in, cfg, capacity, now)
		return Result{State: st, Action: EventSensorFault}, nil
	}

	window := append(s.windows[vehicleID], pct)
	if len(window) > s.opt.MedianWindow {
		window = window[len(window)-s.opt.MedianWindow:]
	}
	s.windows[vehicleID] = window
	smoothed := Median(window)
	st.SmoothedLevelPct = ptr(smoothed)
	st.LastLevelPct = ptr(pct)
	st.LastLevelRaw = ptr(in.Level)
	st.LevelUnit = unit

	res := Result{State: st, Action: "none", SmoothedPct: ptr(smoothed)}

	switch st.State {
	case StateWarning:
		if smoothed > cfg.RearmPct {
			st.ConsecutiveAbove++
			st.ConsecutiveBelow = 0
			if st.ConsecutiveAbove >= cfg.DebounceSamples {
				res = s.clear(ctx, tenantID, st, cfg, capacity, smoothed, in, occurred, now)
			}
		} else {
			st.ConsecutiveAbove = 0
			if smoothed < cfg.ThresholdPct {
				st.ConsecutiveBelow++
				if st.ConsecutiveBelow == 1 {
					s.recordEvent(ctx, tenantID, st, EventSuppressed, cfg, capacity, smoothed, in, occurred,
						map[string]any{"reason": "latched", "rearm_pct": cfg.RearmPct})
				}
			} else {
				st.ConsecutiveBelow = 0
			}
		}
	default:
		if smoothed < cfg.ThresholdPct {
			st.ConsecutiveBelow++
			if st.BelowSince == nil {
				st.BelowSince = &occurred
			}
			if st.ConsecutiveBelow >= cfg.DebounceSamples {
				res = s.raise(ctx, tenantID, st, cfg, capacity, smoothed, in, occurred, now)
			}
		} else {
			st.ConsecutiveBelow = 0
			st.ConsecutiveAbove = 0
			st.BelowSince = nil
		}
	}

	st.LastEvaluatedAt = now
	st.UpdatedAt = now
	if err := s.repo.UpsertState(ctx, st); err != nil {
		return res, err
	}
	return res, nil
}

func (s *Service) raise(ctx context.Context, tenantID string, st *State, cfg RuleConfig,
	capacity, smoothed float64, in Sample, occurred, now time.Time) Result {
	dedupKey := LowFuelDedupKey(st.VehicleID)
	meta := map[string]interface{}{
		"vehicle_id":       st.VehicleID,
		"fuel_level_pct":   smoothed,
		"threshold_pct":    cfg.ThresholdPct,
		"rearm_pct":        cfg.RearmPct,
		"debounce_samples": cfg.DebounceSamples,
	}
	if capacity > 0 {
		meta["tank_capacity_litres"] = capacity
		meta["estimated_litres"] = math.Round(smoothed/100*capacity*10) / 10
	}
	alertID := ""
	if s.ingester != nil {
		ev := alertpipeline.IngestEvent{
			Source:     "fuel",
			AlertType:  AlertTypeLowFuel,
			Severity:   "warning",
			Title:      fmt.Sprintf("Low fuel: %.1f%%", smoothed),
			Message:    fmt.Sprintf("Vehicle %s fuel at %.1f%% (threshold %.1f%%)", st.VehicleID, smoothed, cfg.ThresholdPct),
			EntityType: "vehicle",
			EntityID:   st.VehicleID,
			TenantID:   tenantID,
			Value:      ptr(smoothed),
			Latitude:   in.Latitude,
			Longitude:  in.Longitude,
			Metadata:   meta,
		}
		if err := s.ingester.Ingest(shared.ContextWithTenantID(ctx, shared.TenantID(tenantID)), ev); err != nil {
			s.log.Error("low fuel: alert ingest failed", "vehicle_id", st.VehicleID, "error", err)
			return Result{State: st, Action: "none", SmoothedPct: ptr(smoothed)}
		}
		id, err := s.repo.FindOpenAlert(ctx, tenantID, dedupKey)
		if err == nil {
			alertID = id
		}
	}
	st.State = StateWarning
	st.ActiveAlertID = alertID
	st.ConsecutiveAbove = 0
	st.ConsecutiveBelow = 0
	s.recordEvent(ctx, tenantID, st, EventRaised, cfg, capacity, smoothed, in, occurred,
		map[string]any{"dedup_key": dedupKey})
	return Result{State: st, Action: EventRaised, AlertID: alertID, SmoothedPct: ptr(smoothed)}
}

func (s *Service) clear(ctx context.Context, tenantID string, st *State, cfg RuleConfig,
	capacity, smoothed float64, in Sample, occurred, now time.Time) Result {
	alertID := st.ActiveAlertID
	if alertID != "" {
		if _, err := s.repo.ResolveAlert(ctx, tenantID, alertID, now); err != nil {
			s.log.Warn("low fuel: resolve alert failed", "alert_id", alertID, "error", err)
		}
	} else if _, err := s.repo.ResolveOpenByDedup(ctx, tenantID, LowFuelDedupKey(st.VehicleID), now); err != nil {
		s.log.Warn("low fuel: resolve alert by dedup failed", "vehicle_id", st.VehicleID, "error", err)
	}
	st.State = StateNormal
	st.ActiveAlertID = ""
	st.ConsecutiveBelow = 0
	st.ConsecutiveAbove = 0
	st.BelowSince = nil
	s.recordEvent(ctx, tenantID, st, EventCleared, cfg, capacity, smoothed, in, occurred,
		map[string]any{"alert_id": alertID})
	return Result{State: st, Action: EventCleared, AlertID: alertID, SmoothedPct: ptr(smoothed)}
}

func (s *Service) recordFault(ctx context.Context, tenantID, vehicleID string, in Sample,
	cfg RuleConfig, capacity float64, now time.Time) {
	if s.repo.RecentFault(ctx, tenantID, vehicleID, now.Add(-faultThrottle)) {
		return
	}
	st := &State{VehicleID: vehicleID, TenantID: tenantID}
	// The raw reading is out of range and would violate the ledger CHECK, so
	// it lives in details only; fuel_level_pct stays NULL for a fault.
	faultSample := in
	faultSample.Level = math.NaN()
	s.recordEvent(ctx, tenantID, st, EventSensorFault, cfg, capacity, math.NaN(), faultSample, now,
		map[string]any{"reason": "reading outside sensor range", "raw": in.Level, "unit": in.Unit})
}

func (s *Service) recordEvent(ctx context.Context, tenantID string, st *State, eventType string,
	cfg RuleConfig, capacity, smoothed float64, in Sample, occurred time.Time, details map[string]any) {
	raw := in.Level
	detailsJSON, _ := json.Marshal(details)
	ev := &Event{
		ID:           "lfe_" + uuid.NewString(),
		TenantID:     tenantID,
		VehicleID:    st.VehicleID,
		AlertID:      st.ActiveAlertID,
		DriverID:     in.DriverID,
		TripID:       in.TripID,
		EventType:    eventType,
		ThresholdPct: cfg.ThresholdPct,
		RearmPct:     ptr(cfg.RearmPct),
		Source:       in.Source,
		Latitude:     in.Latitude,
		Longitude:    in.Longitude,
		Details:      string(detailsJSON),
		OccurredAt:   occurred,
	}
	if !math.IsNaN(raw) {
		ev.FuelLevelPct = ptr(raw)
	}
	if !math.IsNaN(smoothed) {
		ev.SmoothedLevelPct = ptr(smoothed)
	}
	if capacity > 0 {
		ev.TankCapacityLitres = ptr(capacity)
		if !math.IsNaN(smoothed) {
			ev.EstimatedLitres = ptr(math.Round(smoothed/100*capacity*10) / 10)
		}
	}
	if err := s.repo.InsertEvent(ctx, ev); err != nil {
		s.log.Warn("low fuel: ledger insert failed", "vehicle_id", st.VehicleID, "error", err)
	}
}

// SweepStale clears warning latches that stopped receiving samples, resolving
// their alert so a dead sensor cannot leave the inbox warning forever. An
// empty tenantID sweeps every tenant.
func (s *Service) SweepStale(ctx context.Context, tenantID string, olderThan time.Duration) (int, error) {
	if olderThan <= 0 {
		return 0, fmt.Errorf("%w: stale window must be positive", ErrValidation)
	}
	now := s.now()
	states, err := s.repo.StaleWarningStates(ctx, tenantID, now.Add(-olderThan), 500)
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range states {
		st := &states[i]
		if st.ActiveAlertID != "" {
			if _, err := s.repo.ResolveAlert(ctx, st.TenantID, st.ActiveAlertID, now); err != nil {
				return n, err
			}
		} else if _, err := s.repo.ResolveOpenByDedup(ctx, st.TenantID, LowFuelDedupKey(st.VehicleID), now); err != nil {
			return n, err
		}
		smoothed := math.NaN()
		if st.SmoothedLevelPct != nil {
			smoothed = *st.SmoothedLevelPct
		}
		cfg, _ := s.repo.RuleConfig(ctx, st.TenantID, st.VehicleID)
		s.recordEvent(ctx, st.TenantID, st, EventCleared, cfg, 0, smoothed, Sample{Source: SourceBackfill}, now,
			map[string]any{"reason": "stale_state", "last_evaluated_at": DBTime(st.LastEvaluatedAt)})
		st.State = StateNormal
		st.ActiveAlertID = ""
		st.ConsecutiveBelow = 0
		st.ConsecutiveAbove = 0
		st.BelowSince = nil
		st.LastEvaluatedAt = now
		st.UpdatedAt = now
		if err := s.repo.UpsertState(ctx, st); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Detail returns a vehicle's latch (a normal default when it has none yet)
// and its ledger. Foreign vehicles read as ErrNotFound.
func (s *Service) Detail(ctx context.Context, tenantID, vehicleID string) (*State, []Event, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return nil, nil, err
	}
	if _, _, err := s.repo.Vehicle(ctx, tenantID, vehicleID); err != nil {
		return nil, nil, err
	}
	st, err := s.repo.GetState(ctx, tenantID, vehicleID)
	if errors.Is(err, ErrNotFound) {
		st = &State{VehicleID: vehicleID, TenantID: tenantID, State: StateNormal}
	} else if err != nil {
		return nil, nil, err
	}
	events, err := s.repo.ListEvents(ctx, tenantID, vehicleID, 100)
	if err != nil {
		return nil, nil, err
	}
	return st, events, nil
}

// ListStates returns the tenant's latches.
func (s *Service) ListStates(ctx context.Context, tenantID string, limit int) ([]State, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	return s.repo.ListStates(ctx, tenantID, limit)
}

// ListEvents returns the tenant's ledger, optionally for one vehicle.
func (s *Service) ListEvents(ctx context.Context, tenantID, vehicleID string, limit int) ([]Event, error) {
	tenantID, err := requireTenant(tenantFor(ctx, tenantID))
	if err != nil {
		return nil, err
	}
	return s.repo.ListEvents(ctx, tenantID, vehicleID, limit)
}
