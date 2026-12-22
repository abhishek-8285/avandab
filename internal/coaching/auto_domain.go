package coaching

import (
	"strings"
	"time"
)

// Auto-coaching throttle defaults. The worker scans a rolling lookback window,
// so the cooldown does not need a cursor table: an event can only be acted on
// while it is in the window, and trigger_event_id makes repeats a no-op.
const (
	DefaultAutoCooldown  = 7 * 24 * time.Hour
	DefaultAutoWeeklyMax = 3
	DefaultAutoLookback  = 7 * 24 * time.Hour
)

// RiskEvent is one video-safety or driver-behaviour event the auto-coaching
// loop can act on. Behaviour events carry lowercase types in their own table;
// the coaching mapping is canonical uppercase.
type RiskEvent struct {
	ID         string
	TenantID   string
	DriverID   string
	Source     string
	EventType  string
	OccurredAt time.Time
}

// NormalizedEventType maps the stored type onto coaching_module_risk_events.
func (e RiskEvent) NormalizedEventType() string {
	return strings.ToUpper(strings.TrimSpace(e.EventType))
}

// AutoCoachingResult counts one worker pass.
type AutoCoachingResult struct {
	Assignments int
	Invitations int
}
