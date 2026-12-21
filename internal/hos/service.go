package hos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	founderalerts "transport-app/internal/founder/alerts"
	"transport-app/internal/fuel"
	"transport-app/internal/repository"
	"transport-app/internal/shared/id"
	"transport-app/internal/shared/outbox"
)

// AlertSaver queues alert events for the alerts pipeline.
type AlertSaver interface {
	SaveEvents(ctx context.Context, aggregateID, aggregateType string, events []any) error
}

// Service coordinates duty records, telemetry derivation, projections and
// violation persistence.
type Service struct {
	db     *sql.DB
	repo   *Repository
	config *fuel.ConfigReader
	alerts AlertSaver
	idGen  func() string
	now    func() time.Time
}

// NewService wires the HOS service over an opened database.
func NewService(db *sql.DB, config *fuel.ConfigReader) *Service {
	return &Service{
		db:     db,
		repo:   NewRepository(db),
		config: config,
		alerts: outbox.NewOutboxWriter(db),
		idGen:  id.NewUUIDGenerator().GenerateUUID,
		now:    time.Now,
	}
}

// WithAlertSaver replaces the outbox writer (tests).
func (s *Service) WithAlertSaver(a AlertSaver) *Service {
	if a != nil {
		s.alerts = a
	}
	return s
}

// WithClock replaces the wall clock (tests).
func (s *Service) WithClock(now func() time.Time) *Service {
	if now != nil {
		s.now = now
	}
	return s
}

// Rules loads the tenant rule set.
func (s *Service) Rules(ctx context.Context, tenantID string) (RuleSet, error) {
	return LoadRuleSet(ctx, tenantID, s.config)
}

// SetDutyStatus appends a status change. It is idempotent for the current
// status and rejects backdated rows so the latest record stays unambiguous.
func (s *Service) SetDutyStatus(ctx context.Context, tenantID, driverID string, status DutyStatus, source Source, at time.Time, actor, note string) (DutyRecord, bool, error) {
	if tenantID == "" {
		return DutyRecord{}, false, &ValidationError{Field: "tenant", Message: "required"}
	}
	if driverID == "" {
		return DutyRecord{}, false, &ValidationError{Field: "driver_id", Message: "required"}
	}
	if !status.Valid() {
		return DutyRecord{}, false, ErrInvalidStatus
	}
	if !source.Valid() {
		return DutyRecord{}, false, ErrInvalidSource
	}
	if at.IsZero() {
		at = s.now().UTC()
	} else {
		at = at.UTC()
	}
	ok, err := s.repo.DriverExists(ctx, tenantID, driverID)
	if err != nil {
		return DutyRecord{}, false, err
	}
	if !ok {
		return DutyRecord{}, false, ErrDriverNotFound
	}

	latest, err := s.repo.LatestDutyRecord(ctx, tenantID, driverID)
	switch {
	case err == nil:
		if at.Before(latest.StartedAt) || at.Equal(latest.StartedAt) {
			return DutyRecord{}, false, ErrBackdated
		}
		if latest.Status == status {
			return *latest, false, nil
		}
	case err != ErrNotFound:
		return DutyRecord{}, false, err
	}

	rec := DutyRecord{
		ID: s.idGen(), TenantID: tenantID, DriverID: driverID,
		Status: status, Source: source, StartedAt: at,
		Note: note, CreatedBy: actor, CreatedAt: s.now().UTC(),
	}
	if err := s.repo.InsertDutyRecord(ctx, rec); err != nil {
		return DutyRecord{}, false, err
	}
	if _, err := s.evaluateDriver(ctx, tenantID, driverID, at); err != nil {
		return rec, true, err
	}
	return rec, true, nil
}

// DeriveFromTelemetry promotes telemetry movement to driving and closes a
// driving interval after the vehicle has been stopped long enough. It only
// overrides manual/app rows when it must record movement (a moving vehicle is
// never "off duty"); the return from driving lands on the telematics row it
// created. Returns the number of new duty rows.
func (s *Service) DeriveFromTelemetry(ctx context.Context, tenantID string, now time.Time) (int, error) {
	now = now.UTC()
	movingSpeed := s.floatConfig(ctx, tenantID, ConfigMovingSpeedKmh, DefaultMovingSpeedKmh)
	stopMinutes := s.floatConfig(ctx, tenantID, ConfigStopMinutes, DefaultStopMinutes)
	stop := time.Duration(stopMinutes * float64(time.Minute))

	activity, err := s.repo.RecentDriverActivity(ctx, tenantID, now.Add(-2*time.Hour))
	if err != nil {
		return 0, err
	}
	latest, err := s.repo.LatestDutyRecords(ctx, tenantID)
	if err != nil {
		return 0, err
	}

	changed := 0
	apply := func(driverID string, moving bool, at time.Time, vehicleID string) error {
		cur, has := latest[driverID]
		if !moving {
			if !has || cur.Status != StatusDriving || cur.Source != SourceTelematics {
				return nil
			}
			stoppedAt := cur.StartedAt
			if at.After(stoppedAt) {
				stoppedAt = at
			}
			if now.Sub(stoppedAt) < stop {
				return nil
			}
			target := stoppedAt.Add(stop)
			if !target.After(cur.StartedAt) {
				target = cur.StartedAt.Add(time.Second)
			}
			rec, created, err := s.SetDutyStatus(ctx, tenantID, driverID, StatusOnDutyNotDriving, SourceTelematics,
				target, "hos-derive", "vehicle stopped "+vehicleID)
			if errors.Is(err, ErrDriverNotFound) || errors.Is(err, ErrBackdated) {
				return nil
			}
			if err != nil {
				return err
			}
			if created {
				changed++
				latest[driverID] = rec
			}
			return nil
		}
		if has && cur.Status == StatusDriving {
			return nil
		}
		if at.Before(now.Add(-2 * time.Hour)) {
			at = now
		}
		if has && !at.After(cur.StartedAt) {
			at = cur.StartedAt.Add(time.Second)
		}
		rec, created, err := s.SetDutyStatus(ctx, tenantID, driverID, StatusDriving, SourceTelematics,
			at, "hos-derive", "telemetry movement "+vehicleID)
		if errors.Is(err, ErrDriverNotFound) || errors.Is(err, ErrBackdated) {
			return nil
		}
		if err != nil {
			return err
		}
		if created {
			changed++
			latest[driverID] = rec
		}
		return nil
	}

	seen := map[string]bool{}
	for _, a := range activity {
		seen[a.DriverID] = true
		moving := a.TripActive || a.MaxSpeed > movingSpeed
		if err := apply(a.DriverID, moving, a.LastSeen, a.VehicleID); err != nil {
			return changed, err
		}
	}
	// A driving row with no recent telemetry means the feed stopped or the
	// trip ended: close it after the stop window instead of driving forever.
	for driverID, cur := range latest {
		if seen[driverID] || cur.Status != StatusDriving || cur.Source != SourceTelematics {
			continue
		}
		if err := apply(driverID, false, cur.StartedAt, "no-recent-telemetry"); err != nil {
			return changed, err
		}
	}

	_, err = s.EvaluateTenant(ctx, tenantID, now)
	return changed, err
}

// EvaluateTenant refreshes live violations for every driver with records.
func (s *Service) EvaluateTenant(ctx context.Context, tenantID string, now time.Time) (int, error) {
	rules, err := s.Rules(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	records, err := s.repo.DutyRecordsSince(ctx, tenantID, now.Add(-historyWindow(rules)))
	if err != nil {
		return 0, err
	}
	created := 0
	for driverID, recs := range records {
		proj := Evaluate(rules, recs, now)
		proj.DriverID = driverID
		n, err := s.persistViolations(ctx, tenantID, proj)
		if err != nil {
			return created, err
		}
		created += n
	}
	return created, nil
}

// evaluateDriver projects one driver from stored records and persists breaches.
func (s *Service) evaluateDriver(ctx context.Context, tenantID, driverID string, now time.Time) (Projection, error) {
	rules, err := s.Rules(ctx, tenantID)
	if err != nil {
		return Projection{}, err
	}
	all, err := s.repo.DutyRecordsSince(ctx, tenantID, now.Add(-historyWindow(rules)))
	if err != nil {
		return Projection{}, err
	}
	proj := Evaluate(rules, all[driverID], now)
	proj.DriverID = driverID
	if _, err := s.persistViolations(ctx, tenantID, proj); err != nil {
		return proj, err
	}
	return proj, nil
}

// historyWindow is the longest rule window plus a rest, with a 14 day floor
// so a weekly clock survives weekends.
//
// shortcut: older records are not replayed; an interval left open longer than
// the window reads as off duty until the next record arrives.
func historyWindow(rs RuleSet) time.Duration {
	w := rs.WeeklyWindow
	if rs.DailyWindow > w {
		w = rs.DailyWindow
	}
	w += rs.DailyRest
	if w < 14*24*time.Hour {
		w = 14 * 24 * time.Hour
	}
	return w
}

// BoardDriver is one row of the HOS board.
type BoardDriver struct {
	DriverID       string
	Code           string
	Name           string
	Status         DutyStatus
	StatusLabel    string
	Source         Source
	Since          time.Time
	RemainingBreak time.Duration
	RemainingDaily time.Duration
	RemainingWeek  time.Duration
	RestDueIn      time.Duration
	OpenViolations int
}

// Board is the dashboard payload.
type Board struct {
	Drivers    []BoardDriver
	Violations []Violation
	Rules      RuleSet
	Now        time.Time
}

// Board projects every active driver and lists open violations.
func (s *Service) Board(ctx context.Context, tenantID string, now time.Time) (Board, error) {
	rules, err := s.Rules(ctx, tenantID)
	if err != nil {
		return Board{}, err
	}
	drivers, err := s.repo.ListDrivers(ctx, tenantID)
	if err != nil {
		return Board{}, err
	}
	records, err := s.repo.DutyRecordsSince(ctx, tenantID, now.Add(-historyWindow(rules)))
	if err != nil {
		return Board{}, err
	}
	violations, err := s.repo.ListViolations(ctx, tenantID, ViolationOpen, 100)
	if err != nil {
		return Board{}, err
	}
	openByDriver := map[string]int{}
	for _, v := range violations {
		openByDriver[v.DriverID]++
	}
	board := Board{Violations: violations, Rules: rules, Now: now}
	for _, d := range drivers {
		proj := Evaluate(rules, records[d.ID], now)
		board.Drivers = append(board.Drivers, BoardDriver{
			DriverID: d.ID, Code: d.Code, Name: d.Name,
			Status: proj.Current, StatusLabel: proj.Current.Label(), Source: proj.CurrentSource,
			Since:          proj.StatusSince,
			RemainingBreak: proj.RemainingUntilBreak,
			RemainingDaily: proj.RemainingDailyDrive,
			RemainingWeek:  proj.RemainingWeekly,
			RestDueIn:      proj.RestDueIn,
			OpenViolations: openByDriver[d.ID],
		})
	}
	return board, nil
}

// DriverProjection returns one driver's live projection, tenant-scoped.
func (s *Service) DriverProjection(ctx context.Context, tenantID, driverID string, now time.Time) (Projection, error) {
	ok, err := s.repo.DriverExists(ctx, tenantID, driverID)
	if err != nil {
		return Projection{}, err
	}
	if !ok {
		return Projection{}, ErrDriverNotFound
	}
	return s.evaluateDriver(ctx, tenantID, driverID, now)
}

// ListViolations is the tenant-scoped violations feed.
func (s *Service) ListViolations(ctx context.Context, tenantID, status string, limit int) ([]Violation, error) {
	return s.repo.ListViolations(ctx, tenantID, status, limit)
}

// persistViolations writes new breaches and queues one alert per new row in
// the same transaction, so an alert can never reference a missing violation.
func (s *Service) persistViolations(ctx context.Context, tenantID string, proj Projection) (int, error) {
	if len(proj.Violations) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	txCtx := repository.WithTxInContext(ctx, tx)

	created := 0
	for _, rv := range proj.Violations {
		v := Violation{
			ID: s.idGen(), TenantID: tenantID, DriverID: proj.DriverID,
			Rule: rv.Rule, Severity: rv.Severity, Detail: rv.Detail,
			WindowStart: rv.WindowStart, WindowEnd: rv.WindowEnd,
			DetectedAt: s.now().UTC(), Status: ViolationOpen,
			DedupeKey: dedupeKey(proj.DriverID, rv.Rule, rv.WindowStart, rv.WindowEnd),
		}
		inserted, err := s.repo.InsertViolation(txCtx, v)
		if err != nil {
			return created, err
		}
		if !inserted {
			continue
		}
		created++
		if s.alerts != nil {
			if err := s.alerts.SaveEvents(txCtx, proj.DriverID, "Driver", []any{s.buildAlert(v)}); err != nil {
				return created, err
			}
		}
	}
	return created, tx.Commit()
}

// dedupeKey identifies one breach episode: the window start is stable while a
// drive/rest episode is open, so a sweep every few minutes stores one row per
// episode instead of one per evaluation. The weekly clock rolls, so it buckets
// by week instead.
func dedupeKey(driverID, rule string, windowStart, at time.Time) string {
	base := windowStart.UTC().Format("20060102T150405")
	if rule == RuleWeekly {
		base = at.UTC().Format("2006W02")
	}
	return fmt.Sprintf("%s|%s|%s", driverID, rule, base)
}

func (s *Service) buildAlert(v Violation) founderalerts.AlertEvent {
	priority := founderalerts.PriorityLow
	if v.Severity == "high" {
		priority = founderalerts.PriorityHigh
	} else if v.Severity == "medium" {
		priority = founderalerts.PriorityMedium
	}
	return founderalerts.AlertEvent{
		ID:        s.idGen(),
		Category:  founderalerts.CategorySafety,
		Priority:  priority,
		Title:     "HOS violation: " + RuleLabel(v.Rule),
		Summary:   fmt.Sprintf("%s (driver %s)", v.Detail, v.DriverID),
		CompanyID: v.TenantID,
		Metadata: map[string]interface{}{
			"driver_id":    v.DriverID,
			"rule":         v.Rule,
			"violation_id": v.ID,
			"hos":          true,
		},
		Timestamp: v.DetectedAt,
	}
}

func (s *Service) floatConfig(ctx context.Context, tenantID, key string, def float64) float64 {
	if s.config == nil {
		return def
	}
	v, err := s.config.GetFloat(ctx, tenantID, key, def)
	if err != nil || v <= 0 {
		return def
	}
	return v
}

// Run derives duty status and refreshes violations for every active tenant
// until the context ends. Interval is hos.derive_interval_minutes (5m default).
func (s *Service) Run(ctx context.Context) {
	interval := time.Duration(DefaultDeriveIntervalMinutes * float64(time.Minute))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	s.sweep(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sweep(ctx)
		}
	}
}

func (s *Service) sweep(ctx context.Context) {
	tenants, err := s.repo.ListTenantIDs(ctx)
	if err != nil {
		slog.Warn("hos derive: list tenants failed", "error", err)
		return
	}
	now := s.now().UTC()
	for _, tenantID := range tenants {
		if _, err := s.DeriveFromTelemetry(ctx, tenantID, now); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("hos derive failed", "tenant", tenantID, "error", err)
		}
	}
}
