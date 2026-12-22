package hos

import (
	"context"
	"fmt"
	"sort"
	"time"

	"transport-app/internal/fuel"
)

// RuleSet is a configurable hours-of-service policy. The defaults are common
// trucking limits (4.5h drive -> 45m break, 10h daily drive, 10h daily rest
// inside a 24h window, 60h weekly drive) but this package does NOT certify
// legal compliance: rules differ by jurisdiction and by vehicle class, and
// the engine only evaluates the records it is given. Every value is
// overridable per tenant through company_config, so an operator can encode
// its own policy.
type RuleSet struct {
	BreakAfterDrive  time.Duration // continuous driving before a break is due
	BreakDuration    time.Duration // rest that clears the driving clock
	DailyDriveLimit  time.Duration
	DailyRest        time.Duration // continuous rest that resets the daily window
	DailyWindow      time.Duration // rolling period a daily rest must fit in
	WeeklyDriveLimit time.Duration
	WeeklyWindow     time.Duration
}

// company_config keys for the HOS rule set.
const (
	ConfigBreakAfterDriveHours  = "hos.break_after_drive_hours"
	ConfigBreakMinutes          = "hos.break_minutes"
	ConfigDailyDriveHours       = "hos.daily_drive_hours"
	ConfigDailyRestHours        = "hos.daily_rest_hours"
	ConfigDailyWindowHours      = "hos.daily_window_hours"
	ConfigWeeklyDriveHours      = "hos.weekly_drive_hours"
	ConfigWeeklyWindowHours     = "hos.weekly_window_hours"
	ConfigMovingSpeedKmh        = "hos.moving_speed_kmh"
	ConfigStopMinutes           = "hos.stop_minutes"
	ConfigDeriveIntervalMinutes = "hos.derive_interval_minutes"
)

// Derivation defaults.
const (
	DefaultMovingSpeedKmh        = 5.0
	DefaultStopMinutes           = 15.0
	DefaultDeriveIntervalMinutes = 5.0
)

// DefaultRuleSet returns the baseline policy.
func DefaultRuleSet() RuleSet {
	return RuleSet{
		BreakAfterDrive:  4*time.Hour + 30*time.Minute,
		BreakDuration:    45 * time.Minute,
		DailyDriveLimit:  10 * time.Hour,
		DailyRest:        10 * time.Hour,
		DailyWindow:      24 * time.Hour,
		WeeklyDriveLimit: 60 * time.Hour,
		WeeklyWindow:     7 * 24 * time.Hour,
	}
}

// LoadRuleSet reads tenant overrides from company_config, falling back to the
// defaults for missing or non-positive values.
func LoadRuleSet(ctx context.Context, tenantID string, r *fuel.ConfigReader) (RuleSet, error) {
	rs := DefaultRuleSet()
	if r == nil {
		return rs, nil
	}
	hours := []struct {
		key  string
		def  time.Duration
		dest *time.Duration
	}{
		{ConfigBreakAfterDriveHours, rs.BreakAfterDrive, &rs.BreakAfterDrive},
		{ConfigDailyDriveHours, rs.DailyDriveLimit, &rs.DailyDriveLimit},
		{ConfigDailyRestHours, rs.DailyRest, &rs.DailyRest},
		{ConfigDailyWindowHours, rs.DailyWindow, &rs.DailyWindow},
		{ConfigWeeklyDriveHours, rs.WeeklyDriveLimit, &rs.WeeklyDriveLimit},
		{ConfigWeeklyWindowHours, rs.WeeklyWindow, &rs.WeeklyWindow},
	}
	for _, h := range hours {
		v, err := r.GetFloat(ctx, tenantID, h.key, h.def.Hours())
		if err != nil {
			return rs, err
		}
		if v > 0 {
			*h.dest = time.Duration(v * float64(time.Hour))
		}
	}
	if v, err := r.GetFloat(ctx, tenantID, ConfigBreakMinutes, rs.BreakDuration.Minutes()); err == nil && v > 0 {
		rs.BreakDuration = time.Duration(v * float64(time.Minute))
	}
	return rs, nil
}

// RuleViolation is a live (not yet persisted) breach found by Evaluate.
type RuleViolation struct {
	Rule        string
	Severity    string
	Detail      string
	WindowStart time.Time
	WindowEnd   time.Time
}

// Projection is the driver's HOS state at one instant plus remaining time.
type Projection struct {
	DriverID            string
	Current             DutyStatus
	CurrentSource       Source
	StatusSince         time.Time
	DriveSinceBreak     time.Duration
	SinceDailyRest      time.Duration
	DailyDrive          time.Duration
	WeeklyDrive         time.Duration
	RemainingUntilBreak time.Duration
	RemainingDailyDrive time.Duration
	RemainingWeekly     time.Duration
	RestDueIn           time.Duration
	Violations          []RuleViolation
}

// Evaluate replays duty records (append-only, ordered or not) up to now and
// returns the current state, remaining clocks and live violations.
//
// Model:
//   - driving time accumulates between non-driving statuses;
//   - BreakDuration of continuous rest clears the driving-since-break clock;
//   - DailyRest of continuous rest clears the daily driving clock and starts
//     a fresh 24h window at the moment that rest was completed;
//   - weekly driving sums driving intervals overlapping the trailing window.
func Evaluate(rs RuleSet, records []DutyRecord, now time.Time) Projection {
	p := Projection{
		Current:             StatusOffDuty,
		StatusSince:         now,
		RemainingUntilBreak: rs.BreakAfterDrive,
		RemainingDailyDrive: rs.DailyDriveLimit,
		RemainingWeekly:     rs.WeeklyDriveLimit,
		RestDueIn:           nonNegative(rs.DailyWindow - rs.DailyRest),
	}
	if len(records) == 0 {
		return p
	}

	recs := make([]DutyRecord, 0, len(records))
	for _, r := range records {
		if r.StartedAt.Before(now) {
			recs = append(recs, r)
		}
	}
	if len(recs) == 0 {
		return p
	}
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].StartedAt.Before(recs[j].StartedAt) })

	windowStart := recs[0].StartedAt
	breakAnchor := recs[0].StartedAt
	p.DriverID = recs[0].DriverID
	restRun := time.Duration(0)
	restRunStart := time.Time{}
	breakCleared := false
	dailyCleared := false
	var driveIntervals [][2]time.Time

	for i := range recs {
		start := recs[i].StartedAt
		end := now
		if i+1 < len(recs) {
			end = recs[i+1].StartedAt
		}
		if end.After(now) {
			end = now
		}
		if !end.After(start) {
			continue
		}
		dur := end.Sub(start)

		p.Current = recs[i].Status
		p.CurrentSource = recs[i].Source
		p.StatusSince = start

		if recs[i].Status.IsRest() {
			if restRun == 0 {
				restRunStart = start
				breakCleared = false
				dailyCleared = false
			}
			restRun += dur
			if !breakCleared && restRun >= rs.BreakDuration {
				p.DriveSinceBreak = 0
				breakAnchor = restRunStart.Add(rs.BreakDuration)
				breakCleared = true
			}
			if !dailyCleared && restRun >= rs.DailyRest {
				p.DailyDrive = 0
				windowStart = restRunStart.Add(rs.DailyRest)
				dailyCleared = true
			}
			continue
		}

		restRun = 0
		if recs[i].Status == StatusDriving {
			p.DriveSinceBreak += dur
			p.DailyDrive += dur
			driveIntervals = append(driveIntervals, [2]time.Time{start, end})
		}
	}

	// Weekly total: driving intervals clipped to the trailing window.
	weekStart := now.Add(-rs.WeeklyWindow)
	for _, iv := range driveIntervals {
		s, e := iv[0], iv[1]
		if s.Before(weekStart) {
			s = weekStart
		}
		if e.After(now) {
			e = now
		}
		if e.After(s) {
			p.WeeklyDrive += e.Sub(s)
		}
	}

	p.SinceDailyRest = now.Sub(windowStart)
	p.RemainingUntilBreak = nonNegative(rs.BreakAfterDrive - p.DriveSinceBreak)
	p.RemainingDailyDrive = nonNegative(rs.DailyDriveLimit - p.DailyDrive)
	p.RemainingWeekly = nonNegative(rs.WeeklyDriveLimit - p.WeeklyDrive)
	p.RestDueIn = nonNegative(rs.DailyWindow - rs.DailyRest - p.SinceDailyRest)

	if p.DriveSinceBreak > rs.BreakAfterDrive {
		p.Violations = append(p.Violations, RuleViolation{
			Rule:        RuleDriveBreak,
			Severity:    "high",
			Detail:      fmt.Sprintf("Driving %s since the last %s break (limit %s)", shortDur(p.DriveSinceBreak), shortDur(rs.BreakDuration), shortDur(rs.BreakAfterDrive)),
			WindowStart: breakAnchor,
			WindowEnd:   now,
		})
	}
	if p.DailyDrive > rs.DailyDriveLimit {
		p.Violations = append(p.Violations, RuleViolation{
			Rule:        RuleDailyDrive,
			Severity:    "high",
			Detail:      fmt.Sprintf("Driving %s in the current daily window (limit %s)", shortDur(p.DailyDrive), shortDur(rs.DailyDriveLimit)),
			WindowStart: windowStart,
			WindowEnd:   now,
		})
	}
	if p.SinceDailyRest > rs.DailyWindow && p.DailyDrive > 0 {
		p.Violations = append(p.Violations, RuleViolation{
			Rule:        RuleDailyRest,
			Severity:    "high",
			Detail:      fmt.Sprintf("%s since the last completed daily rest (window %s, rest %s)", shortDur(p.SinceDailyRest), shortDur(rs.DailyWindow), shortDur(rs.DailyRest)),
			WindowStart: windowStart,
			WindowEnd:   now,
		})
	}
	if p.WeeklyDrive > rs.WeeklyDriveLimit {
		p.Violations = append(p.Violations, RuleViolation{
			Rule:        RuleWeekly,
			Severity:    "medium",
			Detail:      fmt.Sprintf("Driving %s in the trailing %s (limit %s)", shortDur(p.WeeklyDrive), shortDur(rs.WeeklyWindow), shortDur(rs.WeeklyDriveLimit)),
			WindowStart: weekStart,
			WindowEnd:   now,
		})
	}
	return p
}

func nonNegative(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	return d
}

// shortDur renders a duration compactly ("4h 30m", "45m", "0m").
func shortDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	d = d.Truncate(time.Minute)
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}
