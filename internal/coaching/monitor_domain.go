package coaching

import (
	"time"
)

// Monitoring outcomes mirror coaching_monitor_windows.outcome (00201).
const (
	MonitorPending      = "PENDING"
	MonitorImproved     = "IMPROVED"
	MonitorUnchanged    = "UNCHANGED"
	MonitorWorsened     = "WORSENED"
	MonitorInsufficient = "INSUFFICIENT_DATA"
)

// DefaultMonitorWindowDays is the symmetric pre/post monitoring window: the
// pre period is [completion-30d, completion), the post period is
// [completion, completion+30d]. The service can override it per deployment;
// equal lengths keep the delta comparable across assignments.
const DefaultMonitorWindowDays = 30

// MonitorOutcomes lists the valid outcome values.
func MonitorOutcomes() []string {
	return []string{MonitorPending, MonitorImproved, MonitorUnchanged, MonitorWorsened, MonitorInsufficient}
}

// MonitorWindow is a coaching_monitor_windows row.
type MonitorWindow struct {
	ID             string     `json:"id"`
	TenantID       string     `json:"tenant_id"`
	AssignmentID   string     `json:"assignment_id"`
	DriverID       string     `json:"driver_id"`
	ModuleID       string     `json:"module_id"`
	WindowStart    time.Time  `json:"window_start"`
	WindowEnd      time.Time  `json:"window_end"`
	PreEventCount  int        `json:"pre_event_count"`
	PostEventCount int        `json:"post_event_count"`
	Outcome        string     `json:"outcome"`
	EvaluatedAt    *time.Time `json:"evaluated_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// MonitorFilter narrows the monitoring console list.
type MonitorFilter struct {
	DriverID     string
	ModuleID     string
	Outcome      string
	AssignmentID string
	Limit        int
	Offset       int
}

// MonitorCompletion is the completion instant derived from the window bounds.
// Pre and post are the same length, so the midpoint is exact and old windows
// created with a different length still resolve correctly.
func (w MonitorWindow) MonitorCompletion() time.Time {
	span := w.WindowEnd.Sub(w.WindowStart)
	if span <= 0 {
		return w.WindowStart
	}
	return w.WindowStart.Add(span / 2)
}

// EvaluateMonitorOutcome applies the outcome rules to a measured delta:
//   - no mapped risk event types, or no baseline (pre == 0) → INSUFFICIENT_DATA
//   - post < pre → IMPROVED, equal → UNCHANGED, greater → WORSENED
func EvaluateMonitorOutcome(hasMappedTypes bool, pre, post int) string {
	if !hasMappedTypes || pre == 0 {
		return MonitorInsufficient
	}
	switch {
	case post < pre:
		return MonitorImproved
	case post == pre:
		return MonitorUnchanged
	default:
		return MonitorWorsened
	}
}
