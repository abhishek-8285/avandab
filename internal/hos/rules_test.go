package hos

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rec(t time.Time, status DutyStatus) DutyRecord {
	return DutyRecord{TenantID: "1", DriverID: "d1", Status: status, Source: SourceManual, StartedAt: t}
}

func TestHOSEvaluateBreakClearsDrivingClock(t *testing.T) {
	rs := DefaultRuleSet()
	t0 := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	records := []DutyRecord{
		rec(t0, StatusDriving),                  // 4h drive
		rec(t0.Add(4*time.Hour), StatusOffDuty), // 45m break
		rec(t0.Add(4*time.Hour+45*time.Minute), StatusDriving),
	}
	p := Evaluate(rs, records, t0.Add(5*time.Hour+15*time.Minute)) // +30m drive
	assert.Equal(t, 30*time.Minute, p.DriveSinceBreak)
	assert.Equal(t, rs.BreakAfterDrive-30*time.Minute, p.RemainingUntilBreak)
	assert.Empty(t, p.Violations, "break reset must clear the breach")
}

func TestHOSEvaluateBreakViolation(t *testing.T) {
	rs := DefaultRuleSet()
	t0 := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	p := Evaluate(rs, []DutyRecord{rec(t0, StatusDriving)}, t0.Add(5*time.Hour))
	require.Len(t, p.Violations, 1)
	assert.Equal(t, RuleDriveBreak, p.Violations[0].Rule)
	assert.Equal(t, "high", p.Violations[0].Severity)
	assert.Zero(t, p.RemainingUntilBreak)
}

func TestHOSEvaluateDailyRestResetsDailyDrive(t *testing.T) {
	rs := DefaultRuleSet()
	t0 := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	records := []DutyRecord{
		rec(t0, StatusDriving),                  // 8h
		rec(t0.Add(8*time.Hour), StatusSleeper), // 10h rest
		rec(t0.Add(18*time.Hour), StatusDriving),
	}
	p := Evaluate(rs, records, t0.Add(19*time.Hour))
	assert.Equal(t, time.Hour, p.DailyDrive, "daily drive restarts after the rest")
	assert.Equal(t, time.Hour, p.SinceDailyRest)
	assert.Empty(t, p.Violations)
}

func TestHOSEvaluateDailyDriveViolation(t *testing.T) {
	rs := DefaultRuleSet()
	t0 := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	records := []DutyRecord{
		rec(t0, StatusDriving),
		rec(t0.Add(4*time.Hour), StatusOffDuty), // 45m break clears only the break clock
		rec(t0.Add(4*time.Hour+45*time.Minute), StatusDriving),
	}
	p := Evaluate(rs, records, t0.Add(11*time.Hour)) // 10h15m driving
	assert.Greater(t, p.DailyDrive, rs.DailyDriveLimit)
	found := false
	for _, v := range p.Violations {
		if v.Rule == RuleDailyDrive {
			found = true
		}
	}
	assert.True(t, found, "daily drive breach must be reported: %+v", p.Violations)
}

func TestHOSEvaluateDailyRestOverdue(t *testing.T) {
	rs := DefaultRuleSet()
	t0 := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	records := []DutyRecord{
		rec(t0, StatusSleeper), // 10h rest, window starts at t0+10h
		rec(t0.Add(10*time.Hour), StatusOnDutyNotDriving),
		rec(t0.Add(30*time.Hour), StatusDriving), // no rest for 30h
	}
	p := Evaluate(rs, records, t0.Add(35*time.Hour)) // 25h since the rest ended
	assert.Greater(t, p.SinceDailyRest, rs.DailyWindow)
	found := false
	for _, v := range p.Violations {
		if v.Rule == RuleDailyRest {
			found = true
		}
	}
	assert.True(t, found, "overdue daily rest must be reported: %+v", p.Violations)
}

func TestHOSEvaluateWeeklyLimitIsConfigurable(t *testing.T) {
	rs := DefaultRuleSet()
	rs.WeeklyDriveLimit = 90 * time.Minute
	t0 := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	records := []DutyRecord{
		rec(t0, StatusDriving),
		rec(t0.Add(time.Hour), StatusOffDuty),
		rec(t0.Add(2*time.Hour), StatusDriving),
	}
	p := Evaluate(rs, records, t0.Add(3*time.Hour))
	assert.Equal(t, 2*time.Hour, p.WeeklyDrive)
	found := false
	for _, v := range p.Violations {
		if v.Rule == RuleWeekly {
			found = true
		}
	}
	assert.True(t, found, "weekly breach must be reported: %+v", p.Violations)
}

func TestHOSEvaluateEmptyRecordsDefaults(t *testing.T) {
	rs := DefaultRuleSet()
	p := Evaluate(rs, nil, time.Now())
	assert.Equal(t, StatusOffDuty, p.Current)
	assert.Equal(t, rs.BreakAfterDrive, p.RemainingUntilBreak)
	assert.Empty(t, p.Violations)
}

func TestHOSLoadRuleSetOverrides(t *testing.T) {
	// nil reader => defaults; override math is covered by the config reader's
	// own tests, this asserts the defaults are the documented ones.
	rs, err := LoadRuleSet(t.Context(), "1", nil)
	require.NoError(t, err)
	assert.Equal(t, 4*time.Hour+30*time.Minute, rs.BreakAfterDrive)
	assert.Equal(t, 45*time.Minute, rs.BreakDuration)
	assert.Equal(t, 10*time.Hour, rs.DailyRest)
	assert.Equal(t, 60*time.Hour, rs.WeeklyDriveLimit)
}
