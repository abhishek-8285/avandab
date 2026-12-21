package gear

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Service is the gear-usage application layer: it owns the drivetrain model,
// detector, rollup math and coaching lifecycle. Handlers only parse input.
type Service struct {
	repo  Repository
	model Drivetrain
	now   func() time.Time
	loc   *time.Location
}

func NewService(repo Repository) *Service {
	return &Service{
		repo:  repo,
		model: DefaultDrivetrain(),
		now:   time.Now,
		loc:   indiaLocation(),
	}
}

// WithClock overrides the time source (deterministic tests).
func (s *Service) WithClock(now func() time.Time) *Service {
	if now != nil {
		s.now = now
	}
	return s
}

// WithDrivetrain overrides the compiled drivetrain defaults.
func (s *Service) WithDrivetrain(d Drivetrain) *Service {
	s.model = d.normalized()
	return s
}

// WithLocation overrides the day-boundary timezone (default IST).
func (s *Service) WithLocation(loc *time.Location) *Service {
	if loc != nil {
		s.loc = loc
	}
	return s
}

func indiaLocation() *time.Location {
	if loc, err := time.LoadLocation("Asia/Kolkata"); err == nil {
		return loc
	}
	return time.FixedZone("IST", 5*60*60+30*60)
}

// ---- vehicle profiles ----

func (s *Service) GetVehicleProfile(ctx context.Context, tenantID, vehicleID string) (*VehicleProfile, error) {
	if tenantID == "" || vehicleID == "" {
		return nil, ErrInvalidInput
	}
	ok, err := s.repo.VehicleInTenant(ctx, tenantID, vehicleID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	p, err := s.repo.GetVehicleProfile(ctx, tenantID, vehicleID)
	if err != nil {
		return nil, err
	}
	if p == nil {
		// No profile yet: return the compiled defaults so the admin form is
		// pre-filled instead of 404ing a vehicle that does exist.
		return &VehicleProfile{VehicleID: vehicleID, TenantID: tenantID, GearCount: defaultGearCount}, nil
	}
	return p, nil
}

func (s *Service) UpsertVehicleProfile(ctx context.Context, tenantID, vehicleID string, in ProfileInput) (*VehicleProfile, error) {
	if tenantID == "" || vehicleID == "" {
		return nil, ErrInvalidInput
	}
	ok, err := s.repo.VehicleInTenant(ctx, tenantID, vehicleID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	p := &VehicleProfile{
		VehicleID:     vehicleID,
		TenantID:      tenantID,
		GearCount:     in.GearCount,
		TopGear:       in.TopGear,
		OptimalRPMMin: in.OptimalRPMMin,
		OptimalRPMMax: in.OptimalRPMMax,
		OverRevRPM:    in.OverRevRPM,
	}
	if p.GearCount == 0 {
		p.GearCount = defaultGearCount
	}
	if p.GearCount < 1 || p.GearCount > 24 {
		return nil, fmt.Errorf("%w: gear_count must be 1..24", ErrInvalidInput)
	}
	if p.TopGear != nil && (*p.TopGear < 1 || *p.TopGear > p.GearCount) {
		return nil, fmt.Errorf("%w: top_gear must be within 1..gear_count", ErrInvalidInput)
	}
	if (p.OptimalRPMMin != nil && *p.OptimalRPMMin < 0) || (p.OptimalRPMMax != nil && *p.OptimalRPMMax < 0) {
		return nil, fmt.Errorf("%w: rpm bands must be non-negative", ErrInvalidInput)
	}
	if p.OptimalRPMMin != nil && p.OptimalRPMMax != nil && *p.OptimalRPMMax < *p.OptimalRPMMin {
		return nil, fmt.Errorf("%w: optimal_rpm_max below optimal_rpm_min", ErrInvalidInput)
	}
	if p.OverRevRPM != nil && *p.OverRevRPM < 0 {
		return nil, fmt.Errorf("%w: over_rev_rpm must be non-negative", ErrInvalidInput)
	}
	if p.OverRevRPM != nil && p.OptimalRPMMax != nil && *p.OverRevRPM < *p.OptimalRPMMax {
		return nil, fmt.Errorf("%w: over_rev_rpm below optimal_rpm_max", ErrInvalidInput)
	}
	if err := s.repo.UpsertVehicleProfile(ctx, p); err != nil {
		return nil, err
	}
	return s.repo.GetVehicleProfile(ctx, tenantID, vehicleID)
}

func (s *Service) ListVehicleProfiles(ctx context.Context, tenantID string, limit int) ([]VehicleProfile, error) {
	if tenantID == "" {
		return nil, ErrInvalidInput
	}
	return s.repo.ListVehicleProfiles(ctx, tenantID, limit)
}

// ---- ingest ----

// IngestShifts stores shift samples idempotently (provider_msg_id per
// vehicle), flags the new ones and refreshes the affected driver-day rollups.
func (s *Service) IngestShifts(ctx context.Context, tenantID string, inputs []ShiftInput) (IngestResult, error) {
	var result IngestResult
	if tenantID == "" {
		return result, ErrInvalidInput
	}
	classifier := NewClassifier(s.model)
	affected := map[string]struct{}{}

	for _, in := range inputs {
		ev, err := s.shiftFromInput(tenantID, in)
		if err != nil {
			return result, err
		}
		ok, err := s.repo.VehicleInTenant(ctx, tenantID, ev.VehicleID)
		if err != nil {
			return result, err
		}
		if !ok {
			return result, fmt.Errorf("%w: vehicle %s", ErrNotFound, ev.VehicleID)
		}
		if ev.DriverID != "" {
			ok, err := s.repo.DriverInTenant(ctx, tenantID, ev.DriverID)
			if err != nil {
				return result, err
			}
			if !ok {
				return result, fmt.Errorf("%w: driver %s", ErrNotFound, ev.DriverID)
			}
		}

		profile, err := s.repo.GetVehicleProfile(ctx, tenantID, ev.VehicleID)
		if err != nil {
			return result, err
		}
		recent, err := s.repo.ListRecentShifts(ctx, tenantID, ev.VehicleID, ev.OccurredAt.Add(-15*time.Minute), 20)
		if err != nil {
			return result, err
		}
		prior := make([]ShiftEvent, 0, len(recent))
		for _, r := range recent {
			if !r.OccurredAt.After(ev.OccurredAt) {
				prior = append(prior, r)
			}
		}
		var flags []*Flag
		for _, cand := range classifier.Classify(*ev, profile, prior) {
			flags = append(flags, &Flag{
				ID:            uuid.NewString(),
				TenantID:      tenantID,
				VehicleID:     ev.VehicleID,
				DriverID:      ev.DriverID,
				TripID:        ev.TripID,
				Type:          cand.Type,
				Severity:      cand.Severity,
				PredictedGear: cand.PredictedGear,
				ActualGear:    cand.ActualGear,
				Confidence:    cand.Confidence,
				Status:        StatusOpen,
				Notes:         cand.Reason,
				DetectedAt:    ev.OccurredAt,
			})
		}

		inserted, err := s.repo.InsertShiftWithFlags(ctx, ev, flags)
		if err != nil {
			return result, err
		}
		if !inserted {
			result.Duplicates++
			continue
		}
		result.Inserted++
		result.Flags += len(flags)
		if ev.DriverID != "" {
			affected[ev.DriverID+"|"+s.dateOf(ev.OccurredAt)] = struct{}{}
		}
	}

	for key := range affected {
		parts := strings.SplitN(key, "|", 2)
		if err := s.RecomputeDaily(ctx, tenantID, parts[0], parts[1]); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (s *Service) shiftFromInput(tenantID string, in ShiftInput) (*ShiftEvent, error) {
	if in.VehicleID == "" || in.FromGear < 0 || in.ToGear < 0 {
		return nil, fmt.Errorf("%w: vehicle_id, from_gear and to_gear are required", ErrInvalidInput)
	}
	if in.OccurredAt.IsZero() {
		return nil, fmt.Errorf("%w: occurred_at is required", ErrInvalidInput)
	}
	if (in.RPM != nil && *in.RPM < 0) || (in.SpeedKMH != nil && *in.SpeedKMH < 0) {
		return nil, fmt.Errorf("%w: rpm and speed must be non-negative", ErrInvalidInput)
	}
	if in.EngineLoadPct != nil && (*in.EngineLoadPct < 0 || *in.EngineLoadPct > 100) {
		return nil, fmt.Errorf("%w: engine_load_pct must be 0..100", ErrInvalidInput)
	}
	src := in.Source
	if src == "" {
		src = SourceTelemetry
	}
	if !src.Valid() {
		return nil, fmt.Errorf("%w: unknown source %q", ErrInvalidInput, src)
	}
	now := s.now().UTC()
	return &ShiftEvent{
		ID:            uuid.NewString(),
		TenantID:      tenantID,
		VehicleID:     in.VehicleID,
		DriverID:      in.DriverID,
		TripID:        in.TripID,
		FromGear:      in.FromGear,
		ToGear:        in.ToGear,
		RPM:           in.RPM,
		SpeedKMH:      in.SpeedKMH,
		EngineLoadPct: in.EngineLoadPct,
		Source:        src,
		ProviderMsgID: in.ProviderMsgID,
		OccurredAt:    in.OccurredAt.UTC(),
		ReceivedAt:    now,
	}, nil
}

// ---- rollup ----

// RecomputeDaily rebuilds driver_gear_usage_daily for one driver-day from the
// stored shift events and flags. It is idempotent: rerunning yields the same
// row.
func (s *Service) RecomputeDaily(ctx context.Context, tenantID, driverID, date string) error {
	if tenantID == "" || driverID == "" {
		return fmt.Errorf("%w: tenant and driver are required", ErrInvalidInput)
	}
	if date == "" {
		date = s.dateOf(s.now())
	}
	start, end, err := s.dayBounds(date)
	if err != nil {
		return err
	}
	shifts, err := s.repo.ListShiftsForDriverDay(ctx, tenantID, driverID, start, end)
	if err != nil {
		return err
	}
	flags, _, err := s.repo.ListFlags(ctx, tenantID, FlagFilter{
		DriverID: driverID, FromTime: &start, ToTime: &end, Limit: 500,
	})
	if err != nil {
		return err
	}
	// The flag list is paged: a driver-day can exceed the 500-row window and
	// the score must count every flag, not just the first page.
	for offset := 500; len(flags) == offset; offset += 500 {
		page, _, err := s.repo.ListFlags(ctx, tenantID, FlagFilter{
			DriverID: driverID, FromTime: &start, ToTime: &end, Limit: 500, Offset: offset,
		})
		if err != nil {
			return err
		}
		flags = append(flags, page...)
	}

	a, err := s.analyzeDay(ctx, shifts, end)
	if err != nil {
		return err
	}
	u := &DailyUsage{
		ID:                uuid.NewString(),
		TenantID:          tenantID,
		DriverID:          driverID,
		UsageDate:         date,
		ShiftCount:        a.shiftCount,
		UpshiftCount:      a.upshiftCount,
		DownshiftCount:    a.downshiftCount,
		OverRevSeconds:    a.overRevSeconds,
		IdleInGearSeconds: a.idleInGearSeconds,
	}
	for _, f := range flags {
		if f.Type == FlagGearHunting {
			u.GearHuntingCount++
		}
		if f.Status == StatusDismissed {
			// A dismissed flag was a false positive; it must not keep
			// penalising the driver's daily inefficiency score.
			continue
		}
		u.InefficiencyScore += f.Type.Weight()
	}
	if u.InefficiencyScore > 100 {
		u.InefficiencyScore = 100
	}
	if a.rpmSamples > 0 {
		pct := float64(a.optimalSamples) / float64(a.rpmSamples) * 100
		u.OptimalBandPct = &pct
	}
	trips, distance, err := s.repo.TripStats(ctx, tenantID, a.tripIDs)
	if err != nil {
		return err
	}
	u.TripsCount = trips
	u.DistanceKM = distance
	return s.repo.UpsertDailyUsage(ctx, u)
}

type dayAnalysis struct {
	shiftCount        int
	upshiftCount      int
	downshiftCount    int
	overRevSeconds    float64
	idleInGearSeconds float64
	optimalSamples    int
	rpmSamples        int
	tripIDs           []string
	gearSeconds       map[string]float64
}

// analyzeDay derives durations from consecutive shift timestamps. A gap is
// capped at five minutes so a parked truck does not accumulate a whole day in
// top gear, and the final event gets at most one minute.
func (s *Service) analyzeDay(ctx context.Context, shifts []ShiftEvent, dayEnd time.Time) (dayAnalysis, error) {
	a := dayAnalysis{shiftCount: len(shifts), gearSeconds: map[string]float64{}}
	if len(shifts) == 0 {
		return a, nil
	}
	vehicleIDs := make([]string, 0, len(shifts))
	for _, ev := range shifts {
		vehicleIDs = append(vehicleIDs, ev.VehicleID)
		if ev.Upshift() {
			a.upshiftCount++
		}
		if ev.Downshift() && ev.ToGear > 0 {
			a.downshiftCount++
		}
		if ev.TripID != "" {
			a.tripIDs = append(a.tripIDs, ev.TripID)
		}
	}
	// One tenant-scoped profile read for all vehicles in the day.
	profiles, err := s.repo.ProfilesForVehicles(ctx, shifts[0].TenantID, vehicleIDs)
	if err != nil {
		return a, err
	}
	for i, ev := range shifts {
		end := dayEnd
		if i+1 < len(shifts) {
			end = shifts[i+1].OccurredAt
		} else if ev.OccurredAt.Add(time.Minute).Before(end) {
			end = ev.OccurredAt.Add(time.Minute)
		}
		dur := end.Sub(ev.OccurredAt).Seconds()
		if dur < 0 || dur > 300 {
			dur = 60
		}
		a.gearSeconds[fmt.Sprint(ev.ToGear)] += dur
		profile := profiles[ev.VehicleID]
		lo, hi := profile.OptimalBand()
		if ev.RPM != nil {
			a.rpmSamples++
			if *ev.RPM >= lo && *ev.RPM <= hi {
				a.optimalSamples++
			}
			if *ev.RPM >= profile.OverRevThreshold() {
				a.overRevSeconds += dur
			}
		}
		if ev.SpeedKMH != nil && *ev.SpeedKMH < 2 && ev.ToGear > 0 {
			a.idleInGearSeconds += dur
		}
	}
	sort.Strings(a.tripIDs)
	return a, nil
}

// GearSeconds exposes the per-gear seconds-in-gear JSON for one driver-day.
func (s *Service) GearSeconds(ctx context.Context, tenantID, driverID, date string) (map[string]float64, error) {
	if date == "" {
		date = s.dateOf(s.now())
	}
	start, end, err := s.dayBounds(date)
	if err != nil {
		return nil, err
	}
	shifts, err := s.repo.ListShiftsForDriverDay(ctx, tenantID, driverID, start, end)
	if err != nil {
		return nil, err
	}
	a, err := s.analyzeDay(ctx, shifts, end)
	if err != nil {
		return nil, err
	}
	return a.gearSeconds, nil
}

func (s *Service) DriverSummaries(ctx context.Context, tenantID, fromDate, toDate string, limit int) ([]DriverGearSummary, error) {
	if tenantID == "" {
		return nil, ErrInvalidInput
	}
	fromDate, toDate, err := s.normalizeRange(fromDate, toDate)
	if err != nil {
		return nil, err
	}
	return s.repo.DriverSummaries(ctx, tenantID, fromDate, toDate, limit)
}

func (s *Service) DailyUsage(ctx context.Context, tenantID, driverID, fromDate, toDate string, limit, offset int) ([]DailyUsageView, error) {
	if tenantID == "" || driverID == "" {
		return nil, ErrInvalidInput
	}
	ok, err := s.repo.DriverInTenant(ctx, tenantID, driverID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	fromDate, toDate, err = s.normalizeRange(fromDate, toDate)
	if err != nil {
		return nil, err
	}
	rows, err := s.repo.ListDailyUsage(ctx, tenantID, driverID, fromDate, toDate, limit, offset)
	if err != nil {
		return nil, err
	}
	code, name, tier, err := s.repo.DriverIdentity(ctx, tenantID, driverID)
	if err != nil {
		return nil, err
	}
	out := make([]DailyUsageView, 0, len(rows))
	for _, row := range rows {
		secs, err := s.GearSeconds(ctx, tenantID, driverID, row.UsageDate)
		if err != nil {
			return nil, err
		}
		out = append(out, DailyUsageView{
			DailyUsage: row, DriverCode: code, DriverName: name, DriverTier: tier, GearSeconds: secs,
		})
	}
	return out, nil
}

// ---- flags / coaching ----

func (s *Service) ListFlags(ctx context.Context, tenantID string, filter FlagFilter) ([]FlagView, int, error) {
	if tenantID == "" {
		return nil, 0, ErrInvalidInput
	}
	return s.repo.ListFlags(ctx, tenantID, filter)
}

// CoachFlag applies one lifecycle action. Escalation is stored as
// acknowledged + severity bump because 00220's coaching_status CHECK has no
// "escalated" value; the "[escalated]" note keeps it visible in the queue.
func (s *Service) CoachFlag(ctx context.Context, tenantID, flagID string, in CoachingInput) (*Flag, error) {
	if tenantID == "" || flagID == "" || !in.Action.Valid() {
		return nil, ErrInvalidInput
	}
	f, err := s.repo.GetFlag(ctx, tenantID, flagID)
	if err != nil {
		return nil, err
	}
	next, escalate, err := ApplyCoachingAction(f.Status, in.Action, strings.TrimSpace(in.Notes))
	if err != nil {
		return nil, err
	}
	note := strings.TrimSpace(in.Notes)
	if escalate && note != "" {
		note = "[escalated] " + note
	} else if escalate {
		note = "[escalated]"
	}
	combined := strings.TrimSpace(f.Notes)
	if note != "" {
		if combined != "" {
			combined += " | "
		}
		combined += note
	}
	if in.Action == ActionDismiss && combined == "" {
		combined = "dismissed"
	}
	f.Status = next
	if escalate {
		f.Severity = f.Severity.Next()
	}
	f.Notes = combined
	f.CoachedBy = in.UserID
	at := s.now().UTC()
	f.CoachedAt = &at
	if err := s.repo.UpdateFlagStatus(ctx, f); err != nil {
		return nil, err
	}
	// Dismissing (or coaching) a flag changes its weight in the day's
	// inefficiency score, so refresh the rollup that feeds the dashboard.
	if f.DriverID != "" {
		if err := s.RecomputeDaily(ctx, tenantID, f.DriverID, s.dateOf(f.DetectedAt)); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// ---- helpers ----

func (s *Service) dateOf(t time.Time) string { return t.In(s.loc).Format("2006-01-02") }

func (s *Service) dayBounds(date string) (time.Time, time.Time, error) {
	t, err := time.ParseInLocation("2006-01-02", date, s.loc)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: date must be YYYY-MM-DD", ErrInvalidInput)
	}
	return t.UTC(), t.AddDate(0, 0, 1).UTC(), nil
}

func (s *Service) normalizeRange(fromDate, toDate string) (string, string, error) {
	today := s.dateOf(s.now())
	if toDate == "" {
		toDate = today
	}
	if fromDate == "" {
		t, err := time.ParseInLocation("2006-01-02", toDate, s.loc)
		if err != nil {
			return "", "", fmt.Errorf("%w: date must be YYYY-MM-DD", ErrInvalidInput)
		}
		fromDate = t.AddDate(0, 0, -6).Format("2006-01-02")
	}
	if fromDate > toDate {
		return "", "", fmt.Errorf("%w: from date after to date", ErrInvalidInput)
	}
	return fromDate, toDate, nil
}
